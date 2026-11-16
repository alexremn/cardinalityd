//go:build e2e

package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/budget"
	"github.com/alexremn/cardinalityd/internal/cli"
)

// promAPIBackends are the backends of the nightly guard: Prometheus, and
// Thanos Query over a sidecar on it.
var promAPIBackends = []struct{ name, env string }{
	{"prometheus", "E2E_PROMETHEUS_URL"},
	{"thanos", "E2E_THANOS_URL"},
}

// reportFile runs analyze with --format json and writes the report to a
// file of the test.
func reportFile(t *testing.T, name string, args ...string) string {
	t.Helper()
	stdout, stderr, code := execute(t, append([]string{"analyze", "--format", "json"}, args...)...)
	if code != cli.ExitOK {
		t.Fatalf("analyze %v: exit %d: %s", args, code, stderr)
	}
	return writeTestFile(t, name, stdout)
}

func writeTestFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// starterBudget runs budget init on a report and writes the budget to a
// file of the test.
func starterBudget(t *testing.T, reportPath string) string {
	t.Helper()
	stdout, stderr, code := execute(t, "budget", "init", "--report", reportPath)
	if code != cli.ExitOK {
		t.Fatalf("budget init: exit %d: %s", code, stderr)
	}
	return writeTestFile(t, "budget.yaml", stdout)
}

// check runs check with --format json and decodes the result.
func check(t *testing.T, args ...string) (r budget.Result, code int) {
	t.Helper()
	stdout, stderr, code := execute(t, append([]string{"check", "--format", "json"}, args...)...)
	dec := json.NewDecoder(strings.NewReader(stdout))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		t.Fatalf("check %v: exit %d, no result: %v\nstderr: %s", args, code, err, stderr)
	}
	return r, code
}

func hasCoverage(r budget.Result) bool {
	return slices.ContainsFunc(r.Incomplete, func(e budget.Incomplete) bool { return e.Kind == "coverage" })
}

// TestBudget_StarterBudgetPassesItsReport is the round trip of budget init
// on a real report, whose series carry the target labels (job, instance)
// that a scrape does not have.
func TestBudget_StarterBudgetPassesItsReport(t *testing.T) {
	for _, backend := range promAPIBackends {
		t.Run(backend.name, func(t *testing.T) {
			report := reportFile(t, "report.json", "--source", "prom-api", "--target", env(t, backend.env), "--limit", "0")
			budgetPath := starterBudget(t, report)

			r, code := check(t, "--budget", budgetPath, "--report", report, "--no-baseline")
			strict, _ := check(t, "--budget", budgetPath, "--report", report, "--no-baseline", "--strict")

			if code != cli.ExitOK || r.Summary.Denied != 0 || r.Summary.Waived == 0 {
				t.Errorf("exit %d, summary %+v: the starter budget must pass its report, its findings waived", code, r.Summary)
			}
			if hasCoverage(strict) {
				t.Errorf("a report of every metric has a coverage entry: %+v", strict.Incomplete)
			}
		})
	}
}

// TestBudget_StrictFailsOnAPartialReport: the nightly guard of the largest
// metrics only cannot vouch for the others, and --strict says so.
func TestBudget_StrictFailsOnAPartialReport(t *testing.T) {
	for _, backend := range promAPIBackends {
		t.Run(backend.name, func(t *testing.T) {
			report := reportFile(t, "top.json", "--source", "prom-api", "--target", env(t, backend.env), "--limit", "5")
			budgetPath := starterBudget(t, report)

			r, code := check(t, "--budget", budgetPath, "--report", report, "--no-baseline", "--strict")

			if code != cli.ExitIncomplete || r.Summary.Denied != 0 || !hasCoverage(r) {
				t.Errorf("exit %d, summary %+v, incomplete %+v: want exit 3 with a coverage entry", code, r.Summary, r.Incomplete)
			}
		})
	}
}

func TestBudget_TotalCapFails(t *testing.T) {
	budgetPath := writeTestFile(t, "total.yaml", "version: 1\ndefaults: {new_labels: allow, new_metrics: allow}\ntotal: {max_series: 1}\n")
	for _, backend := range promAPIBackends {
		t.Run(backend.name, func(t *testing.T) {
			url := env(t, backend.env)
			base := reportFile(t, "base.json", "--source", "prom-api", "--target", url, "--limit", "0")
			head := reportFile(t, "head.json", "--source", "prom-api", "--target", url, "--limit", "0")

			for _, args := range [][]string{
				{"--budget", budgetPath, "--report", head, "--no-baseline"},
				{"--budget", budgetPath, "--report", head, "--baseline", base},
			} {
				r, code := check(t, args...)

				// The default findings: deny fires too; the cap is what matters here.
				if code != cli.ExitViolation || !slices.ContainsFunc(r.Violations, func(v budget.Violation) bool { return v.Rule == "total_max_series" }) {
					t.Errorf("%v: exit %d, violations %+v: want exit 4 and total_max_series", args, code, r.Violations)
				}
			}
		})
	}
}

func TestBudget_DiffOfTwoCaptures(t *testing.T) {
	for _, backend := range promAPIBackends {
		t.Run(backend.name, func(t *testing.T) {
			url := env(t, backend.env)
			base := reportFile(t, "base.json", "--source", "prom-api", "--target", url, "--limit", "0")
			head := reportFile(t, "head.json", "--source", "prom-api", "--target", url, "--limit", "0")

			stdout, stderr, code := execute(t, "diff", base, head)

			if code != cli.ExitOK || !strings.Contains(stdout, "Base:") {
				t.Errorf("exit %d, stderr %q, stdout:\n%s", code, stderr, stdout)
			}
		})
	}
}

// TestBudget_PullRequestFlow is the pull-request gate against a real
// endpoint: two captures of the demo exporter, checked with the demo budget.
func TestBudget_PullRequestFlow(t *testing.T) {
	url := env(t, "E2E_SCRAPE_URL")
	base := reportFile(t, "base.json", "--source", "scrape", "--target", url)
	head := reportFile(t, "head.json", "--source", "scrape", "--target", url)

	r, code := check(t, "--budget", "../../demo/cardinality-budget.yaml", "--report", head, "--baseline", base)

	if code != cli.ExitOK || r.Summary.Denied != 0 || r.Summary.PreexistingFindings == 0 {
		t.Errorf("exit %d, summary %+v, violations %+v: an unchanged service must pass, its findings pre-existing",
			code, r.Summary, r.Violations)
	}
}
