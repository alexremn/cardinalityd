package diff

import (
	"bytes"
	"flag"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/output"
	"github.com/alexremn/cardinalityd/internal/report"
)

var update = flag.Bool("update", false, "rewrite golden files")

type renderer func(*bytes.Buffer, Result, int) error

var renderers = map[string]renderer{
	"table":    func(b *bytes.Buffer, r Result, rows int) error { return WriteTable(b, r, rows) },
	"markdown": func(b *bytes.Buffer, r Result, rows int) error { return WriteMarkdown(b, r, rows) },
}

func render(t *testing.T, write renderer, r Result, rows int) string {
	t.Helper()
	var buf bytes.Buffer
	if err := write(&buf, r, rows); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (run with -update to create it): %v", err)
	}
	if got != string(want) {
		t.Errorf("%s differs from the golden file; rerun with -update and review the diff.\n--- got ---\n%s", name, got)
	}
}

func TestRenderers_Golden(t *testing.T) {
	base, head := pair()
	r := Compare("v2", base, head)

	golden(t, "diff.golden.txt", render(t, renderers["table"], r, 0))
	golden(t, "diff.golden.md", render(t, renderers["markdown"], r, 0))
}

func TestRenderers_SayWhenNothingChanged(t *testing.T) {
	base, _ := pair()
	r := Compare("v2", base, base)

	for name, write := range renderers {
		out := render(t, write, r, 0)

		if !strings.Contains(out, "No metric, label or finding changed.") {
			t.Errorf("%s: no line saying nothing changed:\n%s", name, out)
		}
		if strings.Contains(strings.ToLower(out), "metric / label") || strings.Contains(strings.ToLower(out), "findings added") {
			t.Errorf("%s: empty sections are shown:\n%s", name, out)
		}
	}
}

func TestRenderers_RowsCutMetricsAndEachFindingList(t *testing.T) {
	base, head := pair()
	head.Findings = append(head.Findings, finding("kept", "a", "uuid", 0.3, 10), finding("kept", "b", "uuid", 0.3, 5))
	r := Compare("v2", base, head)

	for name, write := range renderers {
		out := render(t, write, r, 1)

		for _, want := range []string{
			"… 3 more metrics not shown; `--format json` has all of them",
			"… 2 more findings not shown; `--format json` has all of them",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: lacks %q:\n%s", name, want, out)
			}
		}
		for _, hidden := range []string{"relabelled", "kept"} {
			if strings.Contains(out, hidden) {
				t.Errorf("%s: shows %s beyond the first row:\n%s", name, hidden, out)
			}
		}
		if all := render(t, write, r, 0); strings.Contains(all, "not shown") {
			t.Errorf("%s: rows 0 cut something:\n%s", name, all)
		}
	}
}

func TestRenderers_ShortenLongNames(t *testing.T) {
	long := strings.Repeat("m", 2000)
	r := Compare("v2", reportOf(nil), reportOf([]report.Metric{metric(long, 1, label(long, 1))}, finding(long, long, "uuid", 0.9, 1)))

	for name, write := range renderers {
		out := render(t, write, r, 0)

		if strings.Contains(out, strings.Repeat("m", 120)) || !strings.Contains(out, strings.Repeat("m", 119)+"…") {
			t.Errorf("%s: a 2,000-rune name is not shortened to 120 runes", name)
		}
	}
}

// hostile is a name an attacker would put in a pull request.
const hostile = "evil`|@user <img src=x onerror=y> [a](http://x) ![b](c)\x1b[31m\r\nINJECTED\u202e|"

func hostileResult() Result {
	base := reportOf([]report.Metric{metric("gone", 1)}, finding(hostile, hostile, hostile, 0.5, 1))
	head := reportOf([]report.Metric{metric(hostile, 1, label(hostile, 1))})
	head.Source = report.Source{Type: hostile, Target: hostile, Backend: hostile, BackendVersion: hostile}
	head.GeneratedAt = hostile
	r := Compare("v2", base, head)
	r.Warnings = append(r.Warnings, hostile)
	return r
}

func TestWriteMarkdown_KeepsHostileTextInCodeSpans(t *testing.T) {
	r := hostileResult()
	out := render(t, renderers["markdown"], r, 0)

	// Take out every place the renderer may show hostile text: what remains
	// must hold none of it.
	rest := out
	for _, s := range []string{hostile, r.Head.Source.Describe()} {
		short := output.Truncate(s, output.MaxNameRunes)
		rest = strings.ReplaceAll(rest, output.MarkdownCell(short), "")
		rest = strings.ReplaceAll(rest, output.MarkdownCode(short), "")
	}
	for _, bad := range []string{"evil", "@user", "<img", "](", "INJECTED", "\x1b", "\r", "\u202e"} {
		if strings.Contains(rest, bad) {
			t.Errorf("%q is outside a code span:\n%s", bad, out)
		}
	}
	for line := range strings.SplitSeq(out, "\n") {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		if cells := strings.Count(strings.ReplaceAll(line, `\|`, ""), "|") - 1; cells != 5 {
			t.Errorf("table row with %d cells: %q", cells, line)
		}
	}
}

func TestWriteTable_NeutralisesHostileText(t *testing.T) {
	out := render(t, renderers["table"], hostileResult(), 0)

	for _, bad := range []string{"\x1b", "\r", "\u202e"} {
		if strings.Contains(out, bad) {
			t.Errorf("output contains raw %q", bad)
		}
	}
	for line := range strings.SplitSeq(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "INJECTED") {
			t.Errorf("hostile text started a line of its own: %q", line)
		}
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, os.ErrClosed }

func TestRenderers_ReturnWriteErrors(t *testing.T) {
	// Arrange: a small result, and two whose metrics or findings fill the
	// output buffer, so that the failure shows in the middle of a section.
	base, head := pair()
	many := make([]report.Metric, 0, 200)
	findings := make([]report.Finding, 0, 200)
	for i := range 200 {
		name := strings.Repeat("m", 50) + strconv.Itoa(i)
		many = append(many, metric(name, 1))
		findings = append(findings, finding(name, "l", "uuid", 0.9, 1))
	}
	results := map[string]Result{
		"small":    Compare("v2", base, head),
		"metrics":  Compare("v2", reportOf(nil), reportOf(many)),
		"findings": Compare("v2", reportOf(nil), reportOf(nil, findings...)),
	}
	for name, r := range results {
		// Act + Assert
		if err := WriteTable(failingWriter{}, r, 0); err == nil {
			t.Errorf("%s: WriteTable swallowed the write error", name)
		}
		if err := WriteMarkdown(failingWriter{}, r, 0); err == nil {
			t.Errorf("%s: WriteMarkdown swallowed the write error", name)
		}
	}
}

func TestSigned(t *testing.T) {
	tests := []struct {
		delta    int64
		cost     float64
		wantSize string
		wantCost string
	}{
		{0, 0, "0", "$0.00"},
		{1234, 0.2, "+1,234", "+$0.20"},
		{-5, -0.2, "-5", "-$0.20"},
		{math.MinInt64, -0.001, "-9,223,372,036,854,775,808", "-<$0.01"},
	}
	for _, tt := range tests {
		if got := signed(tt.delta); got != tt.wantSize {
			t.Errorf("signed(%d) = %q, want %q", tt.delta, got, tt.wantSize)
		}
		if got := signedUSD(tt.cost); got != tt.wantCost {
			t.Errorf("signedUSD(%v) = %q, want %q", tt.cost, got, tt.wantCost)
		}
	}
}

func TestRenderers_RowsCapTheLabelsOfEachMetric(t *testing.T) {
	// Arrange: one metric that gains five labels.
	head := metric("m", 1, label("a", 1), label("b", 1), label("c", 1), label("d", 1), label("e", 1))
	r := Compare("v2", reportOf([]report.Metric{metric("m", 1)}), reportOf([]report.Metric{head}))

	for name, write := range renderers {
		// Act
		out := render(t, write, r, 2)
		all := render(t, write, r, 0)

		// Assert
		if !strings.Contains(out, "… 3 more labels") || strings.Contains(all, "more label") {
			t.Errorf("%s: no line, or a line with rows 0, for the labels left out:\n%s", name, out)
		}
		for _, l := range []string{"a", "b", "c", "e"} {
			shown := strings.Contains(out, "  "+l+" ") || strings.Contains(out, "`"+l+"`")
			if shown != (l < "c") {
				t.Errorf("%s: label %s shown = %v with rows 2:\n%s", name, l, shown, out)
			}
		}
	}
}

func TestWriteMarkdown_HeadingsMatchCheck(t *testing.T) {
	// check --format markdown starts with "## cardinalityd budget"; diff
	// uses the same levels, so both read alike in one job summary.
	base, head := pair()

	out := render(t, renderers["markdown"], Compare("v2", base, head), 0)

	if !strings.HasPrefix(out, "## cardinalityd diff\n") || !strings.Contains(out, "\n### Metrics\n") ||
		!strings.Contains(out, "\n### Findings added\n") || !strings.Contains(out, "\n### Warnings\n") || strings.Contains(out, "####") {
		t.Errorf("headings are not at levels 2 and 3:\n%s", out)
	}
}
