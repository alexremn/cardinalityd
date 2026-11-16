package cli

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/fixtures"
)

// ownedReport analyses the fixture with ownership rules, so that the report
// has owners.
func ownedReport(t *testing.T) string {
	t.Helper()
	text, _ := fixture(t, 30)
	teams := filepath.Join(t.TempDir(), "teams.yaml")
	writeFile(t, teams, "version: 1\ndefault: platform\nrules:\n  - owner: payments\n    match:\n      queue: [billing, invoices]\n"+
		"  - owner: search\n    match:\n      handler: [/api/v1/search]\n")
	path := filepath.Join(t.TempDir(), "owned.json")
	writeFile(t, path, mustRun(t, text, "analyze", "--source", "scrape", "--target", "-", "--format", "json", "--teams", teams))
	return path
}

func TestBudgetInit_FixtureGolden(t *testing.T) {
	base, _, _ := reportFiles(t)

	doc := mustRun(t, "", "budget", "init", "--report", base)

	golden(t, "budget_init.golden.yaml", doc)
}

// TestBudgetInit_RoundTrip is the check of the plan: a starter budget
// passes the report it was written from.
func TestBudgetInit_RoundTrip(t *testing.T) {
	base, head, _ := reportFiles(t)
	reports := map[string]string{"fixture": base, "mutated fixture": head, "report with owners": ownedReport(t)}
	for name, path := range reports {
		for _, headroom := range []string{"20", "0"} {
			t.Run(name+" headroom "+headroom, func(t *testing.T) {
				budgetPath := filepath.Join(t.TempDir(), "budget.yaml")
				writeFile(t, budgetPath, mustRun(t, "", "budget", "init", "--report", path, "--headroom", headroom))

				got := runOK(t, "", "check", "--budget", budgetPath, "--report", path, "--no-baseline", "--format", "json")

				r := decodeCheck(t, got.stdout)
				if r.Summary.Denied != 0 || r.Summary.Warned != 0 || r.Summary.Waived == 0 {
					t.Errorf("summary = %+v: the findings must be waived and nothing else may fire", r.Summary)
				}
				if name == "report with owners" && !strings.Contains(readFile(t, budgetPath), "- owner: payments\n") {
					t.Errorf("no owners in the starter budget:\n%s", readFile(t, budgetPath))
				}
			})
		}
	}
}

func TestBudgetInit_ReadsStdin(t *testing.T) {
	base, _, _ := reportFiles(t)

	if got, want := mustRun(t, readFile(t, base), "budget", "init", "--report", "-"), mustRun(t, "", "budget", "init", "--report", base); got != want {
		t.Errorf("stdin gives another budget:\n%s", got)
	}
}

func TestBudgetInit_WarnsAboutAnIncompleteReport(t *testing.T) {
	base, _, _ := reportFiles(t)
	warned := filepath.Join(t.TempDir(), "warned.json")
	writeFile(t, warned, strings.Replace(readFile(t, base), `"warnings": []`, `"warnings": ["the scrape was slow"]`, 1))

	got := runOK(t, "", "budget", "init", "--report", warned)

	if got.stderr != "warning: the report has 1 warning and 0 incomplete metrics, so the caps of the starter budget may be too low\n" ||
		!strings.HasPrefix(got.stdout, "# Starter budget") {
		t.Errorf("stderr %q, stdout:\n%s", got.stderr, got.stdout)
	}
}

func TestBudgetInit_Errors(t *testing.T) {
	base, _, _ := reportFiles(t)
	empty := filepath.Join(t.TempDir(), "empty.json")
	writeFile(t, empty, runOK(t, "", "analyze", "--source", "scrape", "--target", "-", "--format", "json").stdout)
	missing := filepath.Join(t.TempDir(), "missing.json")
	tests := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"no report", []string{"budget", "init"}, ExitUsage, "--report is required"},
		{"negative headroom", []string{"budget", "init", "--report", base, "--headroom", "-1"}, ExitUsage, "--headroom must be between 0 and 1000"},
		{"headroom too large", []string{"budget", "init", "--report", base, "--headroom", "1001"}, ExitUsage, "--headroom must be between 0 and 1000"},
		{"headroom not a number", []string{"budget", "init", "--report", base, "--headroom", "1.5"}, ExitUsage, "invalid argument"},
		{"a positional argument", []string{"budget", "init", "--report", base, "extra"}, ExitUsage, `unknown command "extra"`},
		{"an unknown subcommand", []string{"budget", "tune"}, ExitUsage, `unknown command "tune"`},
		{"a missing report", []string{"budget", "init", "--report", missing}, ExitError, `read report "` + missing + `"`},
		{"a report without metrics", []string{"budget", "init", "--report", empty}, ExitError, "the report has no metrics"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := run(t, "", nil, tt.args...)

			if got.code != tt.code || !strings.Contains(got.stderr, tt.want) || got.stdout != "" {
				t.Errorf("exit %d, stdout %q, stderr %q; want exit %d and %q", got.code, got.stdout, got.stderr, tt.code, tt.want)
			}
		})
	}
}

func TestBudget_Help(t *testing.T) {
	alone := mustRun(t, "", "budget")
	help := run(t, "", nil, "budget", "init", "--help").stdout
	root := run(t, "", nil, "--help").stdout

	if !strings.Contains(alone, "init") || !strings.Contains(alone, "check") {
		t.Errorf("budget alone does not print its help:\n%s", alone)
	}
	for _, want := range []string{"--report", "--headroom", "budget init --report report.json > cardinality-budget.yaml"} {
		if !strings.Contains(help, want) {
			t.Errorf("budget init --help lacks %q:\n%s", want, help)
		}
	}
	if !strings.Contains(root, "budget ") {
		t.Errorf("the root help does not list budget:\n%s", root)
	}
}

func TestBudgetInit_MutatedFixtureHasAWaiverPerFinding(t *testing.T) {
	_, head, truth := reportFiles(t)

	doc := mustRun(t, "", "budget", "init", "--report", head)

	for _, m := range append(truth.Mutations, fixtures.Mutation{Metric: "fixture_uuid_requests_total", Label: "request_id"}) {
		if !strings.Contains(doc, "  - metric: "+m.Metric+"\n    label: "+m.Label+"\n") {
			t.Errorf("no waiver for %s{%s}", m.Metric, m.Label)
		}
	}
}
