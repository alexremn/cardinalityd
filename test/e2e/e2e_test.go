//go:build e2e

// Package e2e checks the tool against a real Prometheus and a real
// VictoriaMetrics. demo/e2e.sh starts them, loads a generated fixture into
// both and runs these tests inside the same network.
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alexremn/cardinalityd/internal/cli"
	"github.com/alexremn/cardinalityd/internal/fixtures"
	"github.com/alexremn/cardinalityd/internal/report"
)

// env returns a required variable. A missing one fails the test: skipping
// would let a misconfigured run pass without checking anything.
func env(t *testing.T, key string) string {
	t.Helper()
	value := os.Getenv(key)
	if value == "" {
		t.Fatalf("%s is not set: run these tests through demo/e2e.sh", key)
	}
	return value
}

func envInt(t *testing.T, key string) int {
	t.Helper()
	n, err := strconv.Atoi(env(t, key))
	if err != nil {
		t.Fatalf("%s: %v", key, err)
	}
	return n
}

// truth regenerates the fixture the backends were loaded with; the generator
// is deterministic, so this is exactly what they hold.
func truth(t *testing.T) fixtures.Truth {
	t.Helper()
	spec := fixtures.Spec{Seed: uint64(envInt(t, "E2E_SEED")), Scale: envInt(t, "E2E_SCALE")}
	got, err := fixtures.Generate(io.Discard, spec)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func execute(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var out, errOut bytes.Buffer
	code = cli.Execute(ctx, args, cli.IO{
		Stdin:  strings.NewReader(""),
		Stdout: &out,
		Stderr: &errOut,
		Getenv: func(string) string { return "" },
		Now:    time.Now,
	})
	return out.String(), errOut.String(), code
}

func analyze(t *testing.T, args ...string) report.Report {
	t.Helper()
	stdout, stderr, code := execute(t, append([]string{"analyze", "--format", "json"}, args...)...)
	if code != cli.ExitOK {
		t.Fatalf("analyze %v: exit %d: %s", args, code, stderr)
	}
	var r report.Report
	dec := json.NewDecoder(strings.NewReader(stdout))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		t.Fatalf("decode: %v\n%s", err, stdout)
	}
	return r
}

func metric(r report.Report, name string) (report.Metric, bool) {
	for _, m := range r.Metrics {
		if m.Name == name {
			return m, true
		}
	}
	return report.Metric{}, false
}

func label(m report.Metric, name string) (report.Label, bool) {
	for _, l := range m.Labels {
		if l.Name == name {
			return l, true
		}
	}
	return report.Label{}, false
}

// assertFixture checks every fixture metric in the report: series, distinct
// values per label, completeness, and exactly the expected findings.
func assertFixture(t *testing.T, r report.Report, want fixtures.Truth) {
	t.Helper()
	expected := map[string]string{}
	for _, wm := range want.Metrics {
		gm, ok := metric(r, wm.Name)
		if !ok {
			t.Errorf("metric %s is missing", wm.Name)
			continue
		}
		if gm.Series != uint64(wm.Series) || !gm.Complete {
			t.Errorf("%s: series = %d complete = %v, want %d complete", wm.Name, gm.Series, gm.Complete, wm.Series)
		}
		for _, wl := range wm.Labels {
			gl, ok := label(gm, wl.Name)
			if !ok {
				t.Errorf("%s: label %s is missing", wm.Name, wl.Name)
				continue
			}
			if gl.DistinctValues != uint64(wl.Distinct) {
				t.Errorf("%s{%s}: distinct = %d, want %d", wm.Name, wl.Name, gl.DistinctValues, wl.Distinct)
			}
			if gl.Series != uint64(wm.Series) {
				t.Errorf("%s{%s}: carried by %d series, want all %d", wm.Name, wl.Name, gl.Series, wm.Series)
			}
		}
		// A label with a single value is never flagged.
		if wm.Heuristic != "" && wm.Series >= 2 {
			expected[wm.Name+"/"+wm.ExplodingLabel] = wm.Heuristic
		}
	}
	got := map[string]string{}
	for i := range r.Findings {
		f := &r.Findings[i]
		got[f.Metric+"/"+f.Label] = f.Name
	}
	for key, heuristic := range expected {
		if got[key] != heuristic {
			t.Errorf("%s: finding = %q, want %q", key, got[key], heuristic)
		}
	}
	for key, heuristic := range got {
		if _, ok := expected[key]; !ok {
			t.Errorf("%s: false positive %q", key, heuristic)
		}
	}
}

// assertTypes checks the types of fixture metrics whose family the
// exposition declares, including one a suffix derives from its family.
func assertTypes(t *testing.T, r report.Report) {
	t.Helper()
	for name, want := range map[string]string{
		"fixture_uuid_requests_total":             "counter",
		"fixture_queue_depth":                     "gauge",
		"fixture_request_duration_seconds_bucket": "histogram",
	} {
		if m, _ := metric(r, name); m.Type != want {
			t.Errorf("%s: type = %q, want %q", name, m.Type, want)
		}
	}
}

func TestScrape(t *testing.T) {
	want := truth(t)

	r := analyze(t, "--source", "scrape", "--target", env(t, "E2E_SCRAPE_URL"))

	assertFixture(t, r, want)
	assertTypes(t, r)
	if len(r.Metrics) != len(want.Metrics) || r.Summary.TotalSeries != uint64(want.Series) {
		t.Errorf("metrics = %d, total = %d, want %d and %d", len(r.Metrics), r.Summary.TotalSeries, len(want.Metrics), want.Series)
	}
	if len(r.Warnings) != 0 {
		t.Errorf("warnings = %q", r.Warnings)
	}
}

func TestPrometheus(t *testing.T) {
	want := truth(t)

	r := analyze(t, "--source", "prom-api", "--target", env(t, "E2E_PROMETHEUS_URL"), "--limit", "0")

	assertFixture(t, r, want)
	assertTypes(t, r)
	if r.Source.Backend != "prometheus" || r.Source.BackendVersion == "" {
		t.Errorf("source = %+v", r.Source)
	}
	if r.Summary.TotalSeries < uint64(want.Series) {
		t.Errorf("total = %d, want at least the fixture's %d", r.Summary.TotalSeries, want.Series)
	}
	if len(r.Warnings) != 0 {
		t.Errorf("warnings = %q", r.Warnings)
	}
	// Prometheus attaches the target labels to every scraped series.
	uuid, _ := metric(r, "fixture_uuid_requests_total")
	for _, name := range []string{"instance", "job"} {
		l, ok := label(uuid, name)
		if !ok || l.DistinctValues != 1 {
			t.Errorf("target label %s = %+v, want one value", name, l)
		}
	}
	// Its own scrape bookkeeping shows up as metrics too.
	if _, ok := metric(r, "up"); !ok {
		t.Error("the up metric is missing from an unlimited run")
	}
}

func TestPrometheusDefaultRunIsSmall(t *testing.T) {
	r := analyze(t, "--source", "prom-api", "--target", env(t, "E2E_PROMETHEUS_URL"), "--limit", "5")

	if len(r.Metrics) != 5 {
		t.Fatalf("metrics = %d, want 5", len(r.Metrics))
	}
	for i := 1; i < len(r.Metrics); i++ {
		if r.Metrics[i].Series > r.Metrics[i-1].Series {
			t.Errorf("metrics are not ranked by series: %s (%d) after %s (%d)",
				r.Metrics[i].Name, r.Metrics[i].Series, r.Metrics[i-1].Name, r.Metrics[i-1].Series)
		}
	}
}

func TestPrometheusTruncation(t *testing.T) {
	scale := envInt(t, "E2E_SCALE")
	if scale < 20 {
		t.Fatalf("E2E_SCALE=%d is too small to exercise truncation; use at least 20", scale)
	}

	r := analyze(t, "--source", "prom-api", "--target", env(t, "E2E_PROMETHEUS_URL"),
		"--metric", "fixture_uuid_requests_total", "--max-series-per-metric", "10")

	m, ok := metric(r, "fixture_uuid_requests_total")
	if !ok {
		t.Fatal("metric missing")
	}
	if m.Complete {
		t.Error("a metric cut at 10 series must be reported incomplete")
	}
	if m.Series != uint64(scale) {
		t.Errorf("series = %d, want the %d Prometheus reports", m.Series, scale)
	}
	l, _ := label(m, "request_id")
	if l.DistinctValues != 10 {
		t.Errorf("request_id distinct = %d, want the 10 fetched", l.DistinctValues)
	}
}

func TestVictoriaMetrics(t *testing.T) {
	want := truth(t)

	r := analyze(t, "--source", "prom-api", "--target", env(t, "E2E_VICTORIAMETRICS_URL"), "--limit", "0")

	assertFixture(t, r, want)
	// VictoriaMetrics keeps the metadata of imported expositions too.
	assertTypes(t, r)
	if r.Source.Backend != "victoriametrics" {
		t.Errorf("backend = %q", r.Source.Backend)
	}
	if len(r.Metrics) != len(want.Metrics) || r.Summary.TotalSeries != uint64(want.Series) {
		t.Errorf("metrics = %d, total = %d, want %d and %d", len(r.Metrics), r.Summary.TotalSeries, len(want.Metrics), want.Series)
	}
	if len(r.Warnings) != 0 {
		t.Errorf("warnings = %q", r.Warnings)
	}
	uuid, _ := metric(r, "fixture_uuid_requests_total")
	if l, ok := label(uuid, "env"); !ok || !l.DistinctValuesExact || !l.DistributionExact || len(l.TopValues) != 3 {
		t.Errorf("env = %+v, want an exact three-way split", l)
	}
	// VictoriaMetrics counts the values itself, but returns only the top 100.
	l, ok := label(uuid, "request_id")
	if !ok || !l.DistinctValuesExact {
		t.Errorf("request_id = %+v, want an exact count", l)
	}
	if partial := envInt(t, "E2E_SCALE") > 100; l.DistributionExact == partial {
		t.Errorf("request_id distribution_exact = %v with %d values, want %v", l.DistributionExact, l.DistinctValues, !partial)
	}
}

func TestVictoriaMetricsPathPrefix(t *testing.T) {
	r := analyze(t, "--source", "prom-api", "--target", env(t, "E2E_VICTORIAMETRICS_URL")+"/prometheus/",
		"--metric", "fixture_queue_depth")

	m, ok := metric(r, "fixture_queue_depth")
	if !ok || m.Series != 8 {
		t.Errorf("metric = %+v, want 8 series through the /prometheus prefix", m)
	}
}

func TestTopAndFix(t *testing.T) {
	// --strict: a run against a healthy backend must be clean enough for CI.
	for _, target := range []string{env(t, "E2E_PROMETHEUS_URL"), env(t, "E2E_VICTORIAMETRICS_URL")} {
		stdout, stderr, code := execute(t, "top", "--source", "prom-api", "--target", target, "--pricing", "datadog", "--strict")
		if code != cli.ExitOK || !strings.Contains(stdout, "RANK") || !strings.Contains(stdout, "fixture_") {
			t.Errorf("top %s: exit %d\n%s\n%s", target, code, stdout, stderr)
		}

		stdout, stderr, code = execute(t, "fix", "fixture_path_requests_total", "--source", "prom-api", "--target", target, "--strict")
		if code != cli.ExitOK || !strings.Contains(stdout, "metric_relabel_configs:") || !strings.Contains(stdout, ":id") {
			t.Errorf("fix %s: exit %d\n%s\n%s", target, code, stdout, stderr)
		}
	}
}

func TestUnknownMetric(t *testing.T) {
	for _, target := range []string{env(t, "E2E_PROMETHEUS_URL"), env(t, "E2E_VICTORIAMETRICS_URL")} {
		_, stderr, code := execute(t, "fix", "no_such_metric", "--source", "prom-api", "--target", target)
		if code != cli.ExitError || !strings.Contains(stderr, "was not found") {
			t.Errorf("fix on %s: exit %d, stderr %q", target, code, stderr)
		}
	}
}
