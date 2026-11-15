//go:build e2e

package e2e

import (
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/cli"
	"github.com/alexremn/cardinalityd/internal/report"
)

// Tenants as demo/prometheus-e2e.yml writes them; demo/mimir-runtime.yaml
// gives the first one Mimir's cardinality API.
const (
	mimirWithAPI    = "cardinality-on"
	mimirWithoutAPI = "cardinality-off"
	cortexTenant    = "e2e"
)

// withTenant prefixes args with the tenant header.
func withTenant(tenant string, args ...string) []string {
	return append([]string{"--header", "X-Scope-OrgID: " + tenant}, args...)
}

// assertExternalLabel checks the label every series of the demo Prometheus
// carries once it leaves through the sidecar or remote write.
func assertExternalLabel(t *testing.T, r report.Report) {
	t.Helper()
	uuid, ok := metric(r, "fixture_uuid_requests_total")
	if !ok {
		t.Fatal("fixture_uuid_requests_total is missing")
	}
	if l, ok := label(uuid, "prometheus"); !ok || l.DistinctValues != 1 {
		t.Errorf("external label prometheus = %+v, want one value", l)
	}
}

func TestThanos(t *testing.T) {
	want := truth(t)

	r := analyze(t, "--source", "prom-api", "--target", env(t, "E2E_THANOS_URL"), "--limit", "0")

	assertFixture(t, r, want)
	assertTypes(t, r)
	if r.Source.Backend != "thanos" || r.Source.BackendVersion == "" {
		t.Errorf("source = %+v", r.Source)
	}
	if r.Summary.TotalSeries < uint64(want.Series) {
		t.Errorf("total = %d, want at least the fixture's %d", r.Summary.TotalSeries, want.Series)
	}
	if len(r.Warnings) != 0 {
		t.Errorf("warnings = %q", r.Warnings)
	}
	assertExternalLabel(t, r)
}

func TestMimir(t *testing.T) {
	want := truth(t)

	r := analyze(t, withTenant(mimirWithAPI, "--source", "prom-api", "--target", env(t, "E2E_MIMIR_URL"), "--limit", "0")...)

	assertFixture(t, r, want)
	assertTypes(t, r)
	if r.Source.Backend != "mimir" || r.Source.BackendVersion == "" {
		t.Errorf("source = %+v", r.Source)
	}
	if r.Summary.TotalSeries < uint64(want.Series) {
		t.Errorf("total = %d, want at least the fixture's %d", r.Summary.TotalSeries, want.Series)
	}
	if len(r.Warnings) != 0 {
		t.Errorf("warnings = %q", r.Warnings)
	}
	assertExternalLabel(t, r)
	uuid, _ := metric(r, "fixture_uuid_requests_total")
	if l, ok := label(uuid, "env"); !ok || !l.DistinctValuesExact || !l.DistributionExact || len(l.TopValues) != 3 {
		t.Errorf("env = %+v, want an exact three-way split", l)
	}
	if l, ok := label(uuid, "request_id"); !ok || !l.DistinctValuesExact {
		t.Errorf("request_id = %+v, want an exact count", l)
	}
}

func TestMimirRanksTheLargest(t *testing.T) {
	largest := 0
	for _, m := range truth(t).Metrics {
		largest = max(largest, m.Series)
	}

	r := analyze(t, withTenant(mimirWithAPI, "--source", "prom-api", "--target", env(t, "E2E_MIMIR_URL"), "--limit", "3")...)

	if len(r.Metrics) != 3 || r.Metrics[0].Series != uint64(largest) {
		t.Fatalf("metrics = %+v, want 3 led by one of %d series", r.Metrics, largest)
	}
	for i := 1; i < len(r.Metrics); i++ {
		if r.Metrics[i].Series > r.Metrics[i-1].Series {
			t.Errorf("metrics are not ranked by series: %s (%d) after %s (%d)",
				r.Metrics[i].Name, r.Metrics[i].Series, r.Metrics[i-1].Name, r.Metrics[i-1].Series)
		}
	}
}

// TestMimirSeriesFlags: the series-only flags do nothing on metrics Mimir's
// cardinality API summarised, and apply where Mimir streams series.
func TestMimirSeriesFlags(t *testing.T) {
	for _, tt := range []struct {
		tenant string
		warned bool
	}{{mimirWithAPI, true}, {mimirWithoutAPI, false}} {
		r := analyze(t, withTenant(tt.tenant, "--source", "prom-api", "--target", env(t, "E2E_MIMIR_URL"),
			"--metric", "fixture_queue_depth", "--lookback", "1h")...)

		warned := strings.Contains(strings.Join(r.Warnings, "\n"),
			"--lookback sets only the window of the label value samples on metrics the backend summarised")
		if warned != tt.warned {
			t.Errorf("%s: warnings = %q, want the --lookback warning: %v", tt.tenant, r.Warnings, tt.warned)
		}
	}
}

// TestCannotRank covers the backends with no bounded way to rank metrics:
// a limit is refused, --limit 0 analyses every metric, named metrics work.
func TestCannotRank(t *testing.T) {
	want := truth(t)
	for _, tt := range []struct {
		name, target, tenant, backend, refusal string
	}{
		{"Cortex", env(t, "E2E_CORTEX_URL"), cortexTenant, "", "the backend has no TSDB status"},
		{"Mimir without the cardinality API", env(t, "E2E_MIMIR_URL"), mimirWithoutAPI, "mimir", "cardinality_analysis_enabled"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, stderr, code := execute(t, withTenant(tt.tenant, "top", "--source", "prom-api", "--target", tt.target)...)
			if code != cli.ExitError || !strings.Contains(stderr, tt.refusal) ||
				!strings.Contains(stderr, "--metric") || !strings.Contains(stderr, "--limit 0") {
				t.Errorf("default run: exit %d, stderr %q; want the refusal with both ways forward", code, stderr)
			}

			r := analyze(t, withTenant(tt.tenant, "--source", "prom-api", "--target", tt.target, "--limit", "0")...)
			assertFixture(t, r, want)
			assertTypes(t, r)
			if r.Source.Backend != tt.backend || len(r.Warnings) != 0 {
				t.Errorf("source = %+v, warnings %q", r.Source, r.Warnings)
			}
			assertExternalLabel(t, r)

			r = analyze(t, withTenant(tt.tenant, "--source", "prom-api", "--target", tt.target, "--metric", "fixture_queue_depth")...)
			if m, ok := metric(r, "fixture_queue_depth"); !ok || m.Series != 8 || !m.Complete {
				t.Errorf("named metric = %+v, want 8 series", m)
			}
			if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "analysing the named metrics with the series API") {
				t.Errorf("warnings = %q, want the reason sizes were not known up front", r.Warnings)
			}
		})
	}
}

func TestMissingTenant(t *testing.T) {
	for _, target := range []string{env(t, "E2E_MIMIR_URL"), env(t, "E2E_CORTEX_URL")} {
		_, stderr, code := execute(t, "analyze", "--source", "prom-api", "--target", target, "--limit", "0")
		if code != cli.ExitError || !strings.Contains(stderr, `--header "X-Scope-OrgID: <tenant>"`) {
			t.Errorf("%s: exit %d, stderr %q", target, code, stderr)
		}
	}
}

// TestEmptyRanking runs against a Thanos Query whose only store never
// answers: it lists no metrics, as a real one does until it has found its
// stores, and the report must say so rather than pass for a clean one.
func TestEmptyRanking(t *testing.T) {
	stdout, stderr, code := execute(t, "analyze", "--source", "prom-api", "--target", env(t, "E2E_THANOS_EMPTY_URL"),
		"--format", "json", "--strict")

	if code != cli.ExitIncomplete || !strings.Contains(stdout, `"the backend lists no metrics"`) || !strings.Contains(stdout, `"metrics": []`) {
		t.Errorf("exit %d, stdout %s, stderr %q; want the empty ranking reported", code, stdout, stderr)
	}
}
