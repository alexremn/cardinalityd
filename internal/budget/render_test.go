package budget

import (
	"bytes"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/output"
	"github.com/alexremn/cardinalityd/internal/report"
)

// hostile are names a pull request can put into a report.
var hostile = []string{
	"a::b", "x%0Ay", "line\nbreak", "::stop-commands::tok", "##[error]boom", "cr\rlf",
	"`tick`", "pipe|cell", "@everyone", "<img src=x onerror=y>", "[a](http://x)", "![a](b)", "bidi\u202eevil",
	strings.Repeat("long", 100),
}

func hostileResult(t *testing.T) Result {
	t.Helper()
	metrics := make([]report.Metric, 0, len(hostile))
	findings := make([]report.Finding, 0, len(hostile))
	var waivers, owners strings.Builder
	for i, n := range hostile {
		metrics = append(metrics, metric(n, 5, label(n, 5)))
		findings = append(findings, finding(n, n, "uuid", 0.9))
		if i%2 == 0 {
			fmt.Fprintf(&waivers, "  - {metric: %q, label: %q, reason: %q}\n", n, n, "reason "+n)
		}
		fmt.Fprintf(&owners, "  - {owner: %q, max_series: 1}\n", n)
	}
	head := withFindings(reportOf(metrics...), findings...)
	head.Owners = []report.Owner{{Owner: hostile[0], Series: 10}}
	head.Warnings = []string{"warning with " + hostile[2]}
	head.Metrics[1].Complete = false
	src := "version: 1\ndefaults: {max_series: 1, max_label_values: 1, new_labels: allow}\nmetrics:\n  - {match: \"" +
		"never_*\"}\nwaivers:\n" + waivers.String() + "  - {metric: \"un::used\", reason: \"r\\nr\"}\nowners:\n" + owners.String()
	return evaluate(t, src, head, nil)
}

func render(t *testing.T, write func(*bytes.Buffer) error) string {
	t.Helper()
	var buf bytes.Buffer
	if err := write(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestWriteTable_NoLineBeginsWithADynamicString(t *testing.T) {
	r := hostileResult(t)

	out := render(t, func(b *bytes.Buffer) error { return WriteTable(b, r, 0) })

	fixed := []string{"FAIL: ", "Budget:   ", "Report:   ", "- ", "Pre-existing findings: ", "VIOLATIONS", "WAIVED", "INCOMPLETE",
		"WAIVERS NOT APPLIED", "RULES THAT MATCHED NO METRIC", "WARNINGS"}
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		if line != "" && !hasAnyPrefix(line, fixed) {
			t.Errorf("line begins with something else than fixed text: %q", line)
		}
		if strings.ContainsAny(line, "\r\u202e") {
			t.Errorf("raw control character in %q", line)
		}
	}
	if strings.Contains(out, strings.Repeat("long", 31)) {
		t.Error("a long name is not shortened")
	}
}

func TestWriteGitHub_EveryLineIsOneCommand(t *testing.T) {
	r := hostileResult(t)

	out := render(t, func(b *bytes.Buffer) error { return WriteGitHub(b, r, 0) })

	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if want := 1 + r.Summary.Denied + r.Summary.Warned; len(lines) != want {
		t.Fatalf("%d lines, want %d:\n%s", len(lines), want, out)
	}
	if !strings.HasPrefix(lines[0], "::error title=cardinalityd budget::FAIL: ") {
		t.Errorf("first line = %q, want the failing summary", lines[0])
	}
	for _, line := range lines[1:] {
		head, message, ok := strings.Cut(line, "::")
		if !ok || head != "" || !strings.HasPrefix(message, "error title=cardinalityd budget%3A ") {
			t.Fatalf("not one error command: %q", line)
		}
		_, message, _ = strings.Cut(message, "::")
		if strings.ContainsAny(message, "\r\n") || strings.Contains(message, "%0A") {
			t.Errorf("message can end the command: %q", message)
		}
	}
	if !strings.Contains(out, `x%250Ay`) || strings.Contains(out, "x%0Ay") {
		t.Error("% in a name is not escaped")
	}
}

func TestWriteGitHub_Summary(t *testing.T) {
	head := withFindings(reportOf(metric("m", 1, label("l", 1))), finding("m", "l", "uuid", 0.9))
	tests := []struct {
		name, src string
		report    report.Report
		want      string
	}{
		{"clean", quiet, reportOf(metric("m", 1)), "::notice title=cardinalityd budget::PASS: 0 denied, 0 warned, 0 waived, 0 incomplete\n"},
		{"warned", "version: 1\ndefaults: {findings: warn, new_labels: allow}", head, "::warning title=cardinalityd budget::PASS: 0 denied, 1 warned, 0 waived, 0 incomplete\n" +
			`::warning title=cardinalityd budget%3A finding::label "l" of metric "m" looks unbounded: the "uuid" heuristic flags it with 90%25 confidence` + "\n"},
		{"only warnings", "version: 1", withWarnings(reportOf(metric("m", 1))),
			"::warning title=cardinalityd budget::PASS: 0 denied, 0 warned, 0 waived, 0 incomplete; baseline rules skipped; 1 warning\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := evaluate(t, tt.src, tt.report, nil)

			if got := render(t, func(b *bytes.Buffer) error { return WriteGitHub(b, r, 0) }); got != tt.want {
				t.Errorf("got\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

func withWarnings(r report.Report) report.Report {
	r.Warnings = []string{"w"}
	return r
}

func TestWriteMarkdown_NothingDynamicIsMarkup(t *testing.T) {
	r := hostileResult(t)

	out := render(t, func(b *bytes.Buffer) error { return WriteMarkdown(b, r, 0) })

	if !strings.HasPrefix(out, "## cardinalityd budget: FAIL\n") {
		t.Errorf("first line is not the verdict: %q", strings.SplitN(out, "\n", 2)[0])
	}
	// Remove every code span the renderer may have written, the sentences
	// first since they contain names; what is left must be its own text.
	spans := make([]string, 0, len(r.Incomplete)+len(r.Warnings)+3*len(hostile)+7)
	for _, e := range r.Incomplete {
		spans = append(spans, output.MarkdownCode(e.Message))
	}
	for _, s := range r.Warnings {
		spans = append(spans, output.MarkdownCode(s))
	}
	for _, n := range hostile {
		short := output.Truncate(n, output.MaxNameRunes)
		spans = append(spans, output.MarkdownCell("reason "+n), output.MarkdownCell(short), output.MarkdownCode(short))
	}
	spans = append(spans, output.MarkdownCell("un::used"), output.MarkdownCell("r\nr"), output.MarkdownCode("never_*"), output.MarkdownCell("uuid"),
		output.MarkdownCode("budget.yaml"), output.MarkdownCode("scrape stdin"), output.MarkdownCode("2026-11-14T11:00:00Z"))
	rest := out
	for _, s := range spans {
		rest = strings.ReplaceAll(rest, s, "")
	}
	if strings.ContainsAny(rest, "`@<>\r\u202e") || strings.Contains(rest, "](") {
		t.Errorf("dynamic text outside a code span:\n%s", rest)
	}
	assertTableShape(t, out)
}

// assertTableShape checks that every row of a table has as many cells as
// its header: a name must not add a column.
func assertTableShape(t *testing.T, out string) {
	t.Helper()
	want := 0
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "|") {
			want = 0
			continue
		}
		cells := strings.Count(strings.ReplaceAll(line, `\|`, ""), "|")
		if want == 0 {
			want = cells
		}
		if cells != want {
			t.Errorf("row has %d separators, the header %d: %q", cells, want, line)
		}
	}
}

func TestRenderers_LimitCutsEveryList(t *testing.T) {
	r := hostileResult(t)
	writers := map[string]func(*bytes.Buffer, int) error{
		"table":    func(b *bytes.Buffer, rows int) error { return WriteTable(b, r, rows) },
		"markdown": func(b *bytes.Buffer, rows int) error { return WriteMarkdown(b, r, rows) },
		"github":   func(b *bytes.Buffer, rows int) error { return WriteGitHub(b, r, rows) },
	}
	for name, write := range writers {
		t.Run(name, func(t *testing.T) {
			cutOut := render(t, func(b *bytes.Buffer) error { return write(b, 1) })
			all := render(t, func(b *bytes.Buffer) error { return write(b, 0) })

			if !strings.Contains(cutOut, "more violations not shown; `--format json` has all of them") {
				t.Errorf("--limit 1 does not say what it left out:\n%s", cutOut)
			}
			if name != "github" && !strings.Contains(cutOut, "more warnings not shown") && len(r.Warnings) > 1 {
				t.Errorf("the warnings are not cut:\n%s", cutOut)
			}
			if strings.Contains(all, "not shown") {
				t.Errorf("--limit 0 cut something:\n%s", all)
			}
		})
	}
}

func TestWriteTable_LeavesOutEmptySections(t *testing.T) {
	r := evaluate(t, quiet, reportOf(metric("m", 1)), nil)

	out := render(t, func(b *bytes.Buffer) error { return WriteTable(b, r, 0) })

	want := "PASS: 0 denied, 0 warned, 0 waived, 0 incomplete\n\nBudget:   budget.yaml (version 1)\n" +
		"Report:   scrape stdin, generated 2026-11-14T11:00:00Z: 1 of 1 series analysed in 1 metric\n"
	if out != want {
		t.Errorf("got\n%s\nwant\n%s", out, want)
	}
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func TestRenderers_ShowEveryRuleInItsUnit(t *testing.T) {
	r := everyRuleResult(t)

	table := render(t, func(b *bytes.Buffer) error { return WriteTable(b, r, 0) })
	markdown := render(t, func(b *bytes.Buffer) error { return WriteMarkdown(b, r, 0) })

	for _, want := range []string{
		"Report:   scrape stdin (prometheus 3.5.0), generated 2026-11-14T11:00:00Z: 207 of 300 series analysed in 4 metrics",
		"Baseline: scrape stdin, generated 2026-11-14T11:00:00Z: 206 of 206 series analysed in 3 metrics",
		"- expired 2026-01-01: metric \"m\", label \"x\" (old)",
		"- unused: metric \"gone\" (unused)",
		"RULES THAT MATCHED NO METRIC\n- \"unused_*\"",
	} {
		if !strings.Contains(table, want) {
			t.Errorf("table lacks %q:\n%s", want, table)
		}
	}
	for _, want := range []string{
		"| total_max_monthly_cost_usd |  |  |  |  | $2.00 | $1.00 |",
		"| owner_max_monthly_cost_usd |  |  | `payments` |  | $1.00 | $0.50 |",
		"| growth_max_series_increase_percent |  |  |  |  | 45.6311% | 10% |",
		"| max_series | `m` |  |  |  | 200 | 100 |",
		"| expired | `m` | `x` | 2026-01-01 | `old` |",
		"- metric: `metric \"half\" was only partly analysed",
	} {
		if !strings.Contains(markdown, want) {
			t.Errorf("markdown lacks %q:\n%s", want, markdown)
		}
	}
	assertTableShape(t, markdown)
}

func TestRenderers_PreexistingFindingsAndSkippedRules(t *testing.T) {
	head := withFindings(reportOf(metric("m", 1, label("l", 1))), finding("m", "l", "uuid", 0.9))
	preexisting := evaluate(t, quiet, head, &head)
	skipped := evaluate(t, "version: 1\ndefaults: {findings: allow}", reportOf(metric("m", 1)), nil)

	for _, tt := range []struct {
		r    Result
		want []string
	}{
		{preexisting, []string{"Pre-existing findings: 1 finding on labels", "1 pre-existing finding on labels"}},
		{skipped, []string{"BASELINE RULES SKIPPED (--no-baseline)\n- new_label\n", "### Baseline rules skipped (--no-baseline)\n\n- `new_label`\n"}},
	} {
		table := render(t, func(b *bytes.Buffer) error { return WriteTable(b, tt.r, 0) })
		markdown := render(t, func(b *bytes.Buffer) error { return WriteMarkdown(b, tt.r, 0) })
		if !strings.Contains(table, tt.want[0]) || !strings.Contains(markdown, tt.want[1]) {
			t.Errorf("want %q and %q in\n%s\n%s", tt.want[0], tt.want[1], table, markdown)
		}
	}
}

func TestRenderers_ExtremeNumbersFromAReport(t *testing.T) {
	head := reportOf(metric("m", math.MaxUint64))
	head.Summary.AnalyzedMetrics = -1

	r := evaluate(t, "version: 1\ndefaults: {max_series: 1, new_labels: allow}", head, nil)

	table := render(t, func(b *bytes.Buffer) error { return WriteTable(b, r, 0) })
	markdown := render(t, func(b *bytes.Buffer) error { return WriteMarkdown(b, r, 0) })
	if !strings.Contains(table, "series analysed in 0 metrics") || !strings.Contains(markdown, "| 18446744073709551616 | 1 |") {
		t.Errorf("table:\n%s\nmarkdown:\n%s", table, markdown)
	}
	if output.NotShown(0, "violation") != "" {
		t.Error("a line about nothing left out")
	}
}
