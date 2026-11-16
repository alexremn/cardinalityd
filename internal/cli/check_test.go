package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/alexremn/cardinalityd/internal/budget"
	"github.com/alexremn/cardinalityd/internal/fixtures"
	"github.com/alexremn/cardinalityd/internal/output"
	"github.com/alexremn/cardinalityd/internal/report"
)

const (
	checkSchemaPath = "../../schema/check.v1.schema.json"
	// checkBudget is relative so that the golden files, which show it, do
	// not depend on where the repository is.
	checkBudget = "testdata/check.budget.yaml"
)

func decodeCheck(t *testing.T, doc string) budget.Result {
	t.Helper()
	validateSchema(t, checkSchemaPath, doc)
	var r budget.Result
	dec := json.NewDecoder(strings.NewReader(doc))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		t.Fatalf("decode check result: %v\n%s", err, doc)
	}
	return r
}

// budgetFile writes a budget into a temporary directory.
func budgetFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "budget.yaml")
	writeFile(t, path, content)
	return path
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCheck_MutatedFixtureGolden(t *testing.T) {
	base, head, _ := reportFiles(t)
	args := []string{"check", "--budget", checkBudget, "--report", head, "--baseline", base}
	for _, tt := range []struct{ format, golden string }{
		{"table", "check_mutated.golden.txt"},
		{"json", "check_mutated.golden.json"},
		{"markdown", "check_mutated.golden.md"},
		{"github", "check_mutated.golden.github"},
	} {
		t.Run(tt.format, func(t *testing.T) {
			got := run(t, "", nil, append(args[:len(args):len(args)], "--format", tt.format)...)

			if got.code != ExitViolation || !strings.HasPrefix(got.stderr, "error: the budget is violated: ") {
				t.Fatalf("exit %d, stderr %q; want %d and the violation message", got.code, got.stderr, ExitViolation)
			}
			golden(t, tt.golden, got.stdout)
			if tt.format == "json" {
				r := decodeCheck(t, got.stdout)
				if got.stderr != "error: the budget is violated: "+output.Plural(uint64(r.Summary.Denied), "denied violation")+"\n" ||
					r.Summary.Denied == 0 || r.Summary.Warned == 0 || r.Summary.Waived == 0 || r.Summary.PreexistingFindings != 7 {
					t.Errorf("summary = %+v, stderr %q", r.Summary, got.stderr)
				}
			}
		})
	}
}

// copyOf writes a copy of a file, for a clean pair of reports.
func copyOf(t *testing.T, path string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "copy-"+filepath.Base(path))
	writeFile(t, dst, readFile(t, path))
	return dst
}

func TestCheck_CleanPairPasses(t *testing.T) {
	base, _, _ := reportFiles(t)
	path := budgetFile(t, "version: 1\n")

	got := runOK(t, "", "check", "--budget", path, "--report", copyOf(t, base), "--baseline", base)

	if !strings.HasPrefix(got.stdout, "PASS: 0 denied") || got.stderr != "" {
		t.Errorf("stdout:\n%s\nstderr: %s", got.stdout, got.stderr)
	}
	if !strings.Contains(got.stdout, "Pre-existing findings: 7 findings") {
		t.Errorf("the findings both reports have are not counted:\n%s", got.stdout)
	}
}

// TestCheck_FlagsEveryMutation is the flagship case of the plan: a head that
// adds an unbounded label to existing metrics fails against a clean
// baseline, with a new_label violation for every label added.
func TestCheck_FlagsEveryMutation(t *testing.T) {
	base, head, truth := reportFiles(t)
	path := budgetFile(t, "version: 1\ndefaults: {findings: allow}\n")

	got := run(t, "", nil, "check", "--budget", path, "--report", head, "--baseline", base, "--format", "json")

	if got.code != ExitViolation {
		t.Fatalf("exit %d, want %d\nstderr: %s", got.code, ExitViolation, got.stderr)
	}
	r := decodeCheck(t, got.stdout)
	newLabels := make([]fixtures.Mutation, 0, len(r.Violations))
	for _, v := range r.Violations {
		if v.Rule != "new_label" || v.Level != budget.Deny || v.Waived {
			t.Errorf("unexpected violation %+v", v)
		}
		newLabels = append(newLabels, fixtures.Mutation{Metric: v.Metric, Label: v.Label})
	}
	want := make([]fixtures.Mutation, 0, len(truth.Mutations))
	for _, m := range truth.Mutations {
		want = append(want, fixtures.Mutation{Metric: m.Metric, Label: m.Label})
	}
	if !slices.Equal(newLabels, want) || len(want) != 7 {
		t.Errorf("new_label violations = %+v, want one per mutation %+v", newLabels, want)
	}
}

// TestCheck_EmptyBaselineIsAnError is the counterpart: against an empty
// baseline everything would be new, and a gate must not read that as a pass.
func TestCheck_EmptyBaselineIsAnError(t *testing.T) {
	_, head, _ := reportFiles(t)
	empty := filepath.Join(t.TempDir(), "empty.json")
	writeFile(t, empty, runOK(t, "", "analyze", "--source", "scrape", "--target", "-", "--format", "json").stdout)
	path := budgetFile(t, "version: 1\n")

	got := run(t, "", nil, "check", "--budget", path, "--report", head, "--baseline", empty)

	if got.code != ExitError || !strings.Contains(got.stderr, "the baseline has no metrics") || got.stdout != "" {
		t.Errorf("exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
}

func TestCheck_ExitCodes(t *testing.T) {
	base, head, _ := reportFiles(t)
	warned := filepath.Join(t.TempDir(), "warned.json")
	writeFile(t, warned, strings.Replace(readFile(t, base), `"warnings": []`, `"warnings": ["the scrape was slow"]`, 1))
	clean := copyOf(t, base)
	pass := budgetFile(t, "version: 1\n")
	fail := budgetFile(t, "version: 1\ndefaults: {new_labels: allow, findings: allow}\ntotal: {max_series: 10}\n")
	tests := []struct {
		name   string
		args   []string
		code   int
		stderr string
	}{
		{"within budget", []string{"--budget", pass, "--report", clean, "--baseline", base}, ExitOK, ""},
		{"violated", []string{"--budget", fail, "--report", head, "--baseline", base}, ExitViolation,
			"error: the budget is violated: 1 denied violation\n"},
		{"strict without anything left unjudged", []string{"--budget", pass, "--report", clean, "--baseline", base, "--strict"}, ExitOK, ""},
		{"strict with warnings", []string{"--budget", pass, "--report", warned, "--baseline", base, "--strict"}, ExitIncomplete,
			"error: --strict: the check has 1 warning\n"},
		{"warnings without strict", []string{"--budget", pass, "--report", warned, "--baseline", base}, ExitOK, ""},
		{"violation wins over strict", []string{"--budget", fail, "--report", warned, "--baseline", base, "--strict"}, ExitViolation,
			"error: the budget is violated: 1 denied violation\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := run(t, "", nil, append([]string{"check"}, tt.args...)...)

			if got.code != tt.code || got.stderr != tt.stderr || got.stdout == "" {
				t.Errorf("exit %d, stderr %q; want %d and %q; the output is always written", got.code, got.stderr, tt.code, tt.stderr)
			}
		})
	}
}

func TestCheck_StrictCountsIncompleteEntries(t *testing.T) {
	base, _, _ := reportFiles(t)
	partial := filepath.Join(t.TempDir(), "partial.json")
	writeFile(t, partial, strings.Replace(readFile(t, base), `"total_series": 487`, `"total_series": 600`, 1))
	path := budgetFile(t, "version: 1\ndefaults: {findings: allow}\n")

	got := run(t, "", nil, "check", "--budget", path, "--report", partial, "--no-baseline", "--strict")

	if got.code != ExitIncomplete || got.stderr != "error: --strict: the check has 1 incomplete entry\n" {
		t.Errorf("exit %d, stderr %q", got.code, got.stderr)
	}
}

func TestCheck_Errors(t *testing.T) {
	base, head, _ := reportFiles(t)
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.yaml")
	link := filepath.Join(dir, "link.json")
	if err := os.Link(base, link); err != nil {
		t.Fatal(err)
	}
	ok := budgetFile(t, "version: 1\n")
	quietBudget := budgetFile(t, "version: 1\ndefaults: {new_labels: allow}\n")
	invalid := budgetFile(t, "version: 1\ndefaults: {max_series: 1.5}\n")
	owners := budgetFile(t, "version: 1\nowners: [{owner: payments, max_series: 5}]\n")
	tests := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"no budget", []string{"--report", head}, ExitUsage, "--budget is required"},
		{"no report", []string{"--budget", ok}, ExitUsage, "--report is required"},
		{"a positional argument", []string{"--budget", ok, "--report", head, "extra"}, ExitUsage, `unknown command "extra"`},
		{"unknown format", []string{"--budget", ok, "--report", head, "--format", "sarif"}, ExitUsage, `unknown --format "sarif": use table, json, markdown or github`},
		{"negative limit", []string{"--budget", ok, "--report", head, "--limit", "-1"}, ExitUsage, "--limit must not be negative"},
		{"both from stdin", []string{"--budget", ok, "--report", "-", "--baseline", "-"}, ExitUsage, "only one of --report and --baseline can be - (stdin)"},
		{"baseline and no baseline", []string{"--budget", ok, "--report", head, "--baseline", base, "--no-baseline"}, ExitUsage, "exclude each other"},
		{"the same file", []string{"--budget", ok, "--report", base, "--baseline", base}, ExitUsage, "--report and --baseline name the same file"},
		{"the same file spelled twice", []string{"--budget", ok, "--report", base, "--baseline", filepath.Join(filepath.Dir(base), ".", filepath.Base(base))},
			ExitUsage, "name the same file"},
		{"the same file under two names", []string{"--budget", ok, "--report", base, "--baseline", link}, ExitUsage, "name the same file"},
		{"baseline rules without a baseline", []string{"--budget", ok, "--report", head}, ExitUsage,
			"the budget has rules relative to a baseline (new_label): pass --baseline with a report of the base, or --no-baseline to skip them"},
		{"unknown flag", []string{"--budget", ok, "--report", head, "--base", base}, ExitUsage, "unknown flag: --base"},
		{"a missing budget", []string{"--budget", missing, "--report", head}, ExitError, `read budget "` + missing + `": no such file or directory`},
		{"a directory as the budget", []string{"--budget", dir, "--report", head}, ExitError, `read budget "` + dir + `": is a directory`},
		{"an invalid budget", []string{"--budget", invalid, "--report", head}, ExitError, `read budget "` + invalid + `": line 2: "1.5" is not a whole number`},
		{"a missing report", []string{"--budget", quietBudget, "--report", missing}, ExitError, `read report "` + missing + `": no such file or directory`},
		{"a missing baseline", []string{"--budget", ok, "--report", head, "--baseline", missing}, ExitError, `read report "` + missing + `"`},
		{"a budget instead of a report", []string{"--budget", quietBudget, "--report", ok}, ExitError, "not a cardinalityd report"},
		{"owners without owners", []string{"--budget", owners, "--report", head, "--no-baseline"}, ExitError, "--teams"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := run(t, "", nil, append([]string{"check"}, tt.args...)...)

			if got.code != tt.code || !strings.Contains(got.stderr, tt.want) {
				t.Errorf("exit %d, stderr %q; want exit %d and %q", got.code, got.stderr, tt.code, tt.want)
			}
			if got.stdout != "" {
				t.Errorf("stdout = %q, want nothing when the check did not run", got.stdout)
			}
			for _, path := range []string{missing, dir} {
				if strings.Count(got.stderr, path) > 1 {
					t.Errorf("stderr %q names %s more than once", got.stderr, path)
				}
			}
		})
	}
}

func TestCheck_ReadsFromStdin(t *testing.T) {
	base, head, _ := reportFiles(t)
	path := budgetFile(t, "version: 1\ndefaults: {findings: allow}\n")
	want := run(t, "", nil, "check", "--budget", path, "--report", head, "--baseline", base, "--format", "json")

	fromStdin := run(t, readFile(t, head), nil, "check", "--budget", path, "--report", "-", "--baseline", base, "--format", "json")
	baseFromStdin := run(t, readFile(t, base), nil, "check", "--budget", path, "--report", head, "--baseline", "-", "--format", "json")

	if fromStdin.stdout != want.stdout || baseFromStdin.stdout != want.stdout || fromStdin.code != ExitViolation || baseFromStdin.code != ExitViolation {
		t.Errorf("stdin gives other results:\n%s\n%s", fromStdin.stdout, baseFromStdin.stdout)
	}
}

func TestCheck_NoBaselineSkipsAndSaysSo(t *testing.T) {
	_, head, _ := reportFiles(t)
	path := budgetFile(t, "version: 1\ndefaults: {findings: allow}\ngrowth: {max_series_increase: 0}\n")

	table := runOK(t, "", "check", "--budget", path, "--report", head, "--no-baseline")
	r := decodeCheck(t, runOK(t, "", "check", "--budget", path, "--report", head, "--no-baseline", "--format", "json").stdout)

	if !strings.HasPrefix(table.stdout, "PASS: 0 denied, 0 warned, 0 waived, 0 incomplete; baseline rules skipped\n") ||
		!strings.Contains(table.stdout, "BASELINE RULES SKIPPED (--no-baseline)\n- new_label\n- growth_max_series_increase\n") {
		t.Errorf("table:\n%s", table.stdout)
	}
	if strings.Join(r.SkippedRules, " ") != "new_label growth_max_series_increase" || r.Baseline != nil {
		t.Errorf("skipped = %q, baseline = %+v", r.SkippedRules, r.Baseline)
	}
}

func TestCheck_WarningsAlsoGoToStderr(t *testing.T) {
	base, head, _ := reportFiles(t)
	path := budgetFile(t, "version: 1\ndefaults: {new_labels: allow}\n")
	want := "warning: a baseline was given, but the budget has no rule relative to a baseline"

	for _, format := range []string{"json", "github"} {
		got := runOK(t, "", "check", "--budget", path, "--report", base, "--baseline", head, "--format", format)

		if !strings.HasPrefix(got.stderr, want) {
			t.Errorf("%s: stderr %q", format, got.stderr)
		}
	}
	for _, format := range []string{"table", "markdown"} {
		if got := runOK(t, "", "check", "--budget", path, "--report", base, "--baseline", head, "--format", format); got.stderr != "" {
			t.Errorf("%s: stderr %q, want the warnings in the output only", format, got.stderr)
		}
	}
}

func TestCheck_LimitCutsListsNotJSON(t *testing.T) {
	base, head, _ := reportFiles(t)
	args := []string{"check", "--budget", checkBudget, "--report", head, "--baseline", base}

	for _, format := range []string{"table", "markdown", "github"} {
		out := run(t, "", nil, append(args[:len(args):len(args)], "--format", format, "--limit", "1")...).stdout

		if !strings.Contains(out, "more violations not shown; `--format json` has all of them") {
			t.Errorf("%s --limit 1 does not say what it left out:\n%s", format, out)
		}
		if all := run(t, "", nil, append(args[:len(args):len(args)], "--format", format, "--limit", "0")...).stdout; strings.Contains(all, "not shown") {
			t.Errorf("%s --limit 0 cut something:\n%s", format, all)
		}
	}
	r := decodeCheck(t, run(t, "", nil, append(args[:len(args):len(args)], "--format", "json", "--limit", "1")...).stdout)
	if len(r.Violations) < 10 {
		t.Errorf("JSON has %d violations, want all of them", len(r.Violations))
	}
}

func TestCheck_Help(t *testing.T) {
	help := run(t, "", nil, "check", "--help").stdout
	root := run(t, "", nil, "--help").stdout

	for _, want := range []string{"--budget", "--report", "--baseline", "--no-baseline", "--format", "--limit", "--strict", "github", "exits with 0", "4 when the budget is violated"} {
		if !strings.Contains(help, want) {
			t.Errorf("check --help lacks %q:\n%s", want, help)
		}
	}
	if !strings.Contains(root, "check ") {
		t.Errorf("the root help does not list check:\n%s", root)
	}
}

// TestCheck_StrictDoesNotFailOnSkippedBaselineRules pins a decision: with
// --no-baseline, --strict still exits 0 when nothing else is open. The flag
// is the explicit statement to skip those rules, and the verdict line says
// that they were skipped; failing on it would make the flag useless with
// --strict.
func TestCheck_StrictDoesNotFailOnSkippedBaselineRules(t *testing.T) {
	base, _, _ := reportFiles(t)
	path := budgetFile(t, "version: 1\ndefaults: {findings: allow}\n")

	got := run(t, "", nil, "check", "--budget", path, "--report", base, "--no-baseline", "--strict")

	if got.code != ExitOK || got.stderr != "" || !strings.Contains(got.stdout, "; baseline rules skipped") {
		t.Errorf("exit %d, stderr %q, stdout:\n%s", got.code, got.stderr, got.stdout)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestCheck_AFailedWriteIsAnError(t *testing.T) {
	base, head, _ := reportFiles(t)

	for _, format := range []string{"table", "json", "markdown", "github"} {
		var stderr bytes.Buffer
		code := Execute(context.Background(), []string{"check", "--budget", checkBudget, "--report", head, "--baseline", base, "--format", format},
			IO{Stdin: strings.NewReader(""), Stdout: failingWriter{}, Stderr: &stderr, Now: func() time.Time { return fixedNow }})

		if code != ExitError || !strings.Contains(stderr.String(), "disk full") {
			t.Errorf("%s: exit %d, stderr %q; want %d: a violated budget whose result was not written must not pass, nor read as a verdict",
				format, code, stderr.String(), ExitError)
		}
	}
}

// writeReport writes a report built in a test as 'analyze --format json'
// would.
func writeReport(t *testing.T, r report.Report) string {
	t.Helper()
	var buf bytes.Buffer
	if err := output.WriteJSON(&buf, r); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "report.json")
	writeFile(t, path, buf.String())
	return path
}

// builtReport is a complete scrape report of the metrics.
func builtReport(metrics []report.Metric) report.Report {
	var total uint64
	for i := range metrics {
		total += metrics[i].Series
	}
	return report.Report{
		SchemaVersion: "1", Tool: report.Tool{Name: "cardinalityd", Version: "test"}, GeneratedAt: "2026-11-14T12:00:00Z",
		Source:   report.Source{Type: "scrape", Target: "stdin"},
		Pricing:  report.Pricing{Provider: "selfhosted", Unit: "active series", Currency: "USD", DataVersion: 1, DataUpdated: "2026-01-02"},
		Summary:  report.Summary{TotalSeries: total, AnalyzedSeries: total, AnalyzedMetrics: len(metrics)},
		Metrics:  metrics,
		Findings: []report.Finding{}, Warnings: []string{},
	}
}

func TestCheck_OverTheListLimit(t *testing.T) {
	const n = 10_001
	metrics := make([]report.Metric, 0, n)
	for i := range n {
		metrics = append(metrics, report.Metric{Name: fmt.Sprintf("m%05d", i), Series: 2, Complete: true, Labels: []report.Label{}})
	}
	path := writeReport(t, builtReport(metrics))
	b := budgetFile(t, "version: 1\ndefaults: {max_series: 1, new_labels: allow}\n")

	got := run(t, "", nil, "check", "--budget", b, "--report", path, "--format", "json")
	table := run(t, "", nil, "check", "--budget", b, "--report", path)

	if got.code != ExitViolation || got.stderr != "error: the budget is violated: 10,001 denied violations\n" {
		t.Fatalf("exit %d, stderr %q", got.code, got.stderr)
	}
	r := decodeCheck(t, got.stdout)
	if len(r.Violations) != 10_000 || r.Summary.UnlistedViolations != 1 || r.Summary.Denied != n || r.Result != budget.Fail {
		t.Errorf("%d listed, summary %+v, result %s", len(r.Violations), r.Summary, r.Result)
	}
	if table.code != ExitViolation || !strings.Contains(table.stdout, "… 9,951 more violations not shown; `--format json` lists 10,000 of all 10,001 violations") {
		t.Errorf("exit %d, the table does not say what the JSON lists:\n%s", table.code, table.stdout[len(table.stdout)-400:])
	}
}

func TestErrors_AreBoundedWhenTheyEchoInput(t *testing.T) {
	base, _, _ := reportFiles(t)
	huge := filepath.Join(t.TempDir(), "huge.json")
	writeFile(t, huge, strings.Replace(readFile(t, base), `"total_series": 487`, `"total_series": `+strings.Repeat("1", 5<<20), 1))
	longKey := budgetFile(t, "version: 1\n? "+strings.Repeat("k", 1<<20)+"\n: 1\n")
	ok := budgetFile(t, "version: 1\ndefaults: {new_labels: allow}\n")

	for name, args := range map[string][]string{
		"a 5 MiB number in a report":       {"check", "--budget", ok, "--report", huge},
		"a long unknown key in the budget": {"check", "--budget", longKey, "--report", base},
	} {
		t.Run(name, func(t *testing.T) {
			got := run(t, "", nil, args...)

			if got.code != ExitError || len(got.stderr) > 2*maxErrorRunes*4 {
				t.Fatalf("exit %d, %d bytes on stderr", got.code, len(got.stderr))
			}
			for _, line := range strings.Split(strings.TrimSuffix(got.stderr, "\n"), "\n") {
				if n := utf8.RuneCountInString(strings.TrimPrefix(line, "error: ")); n > maxErrorRunes {
					t.Errorf("a line of %d runes", n)
				}
			}
		})
	}
}

func TestPrintError_BoundsTheLines(t *testing.T) {
	lines := make([]string, 60)
	for i := range lines {
		lines[i] = fmt.Sprintf("problem %d", i)
	}
	var buf bytes.Buffer

	printError(&buf, errors.New(strings.Join(lines, "\n")))

	got := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(got) != maxErrorLines+1 || got[maxErrorLines-1] != "error: problem 49" || got[maxErrorLines] != "error: … 10 more lines" {
		t.Errorf("printed %d lines, ending %q", len(got), got[len(got)-2:])
	}
}

// TestCheck_TheShippedExampleIsUsable: the documented example budget works
// with the captures the documentation shows, which have no owners.
func TestCheck_TheShippedExampleIsUsable(t *testing.T) {
	base, head, _ := reportFiles(t)
	const example = "../../examples/cardinality-budget.yaml"

	for _, args := range [][]string{
		{"check", "--budget", example, "--report", head, "--no-baseline"},
		{"check", "--budget", example, "--report", head, "--baseline", base},
	} {
		got := run(t, "", nil, args...)

		if got.code == ExitError || got.code == ExitUsage {
			t.Errorf("%v: exit %d, stderr %q", args, got.code, got.stderr)
		}
	}
}
