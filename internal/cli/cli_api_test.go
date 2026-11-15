package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAnalyze_PromAPIAgreesWithScrape(t *testing.T) {
	text, truth := fixture(t, 30)
	backend := newFakeBackend(t, parseExposition(t, text))
	backend.families = declaredTypes(text)
	server := backend.prometheus()

	viaScrape := decode(t, mustRun(t, text, "analyze", "--source", "scrape", "--target", "-", "--format", "json"))
	viaAPI := decode(t, mustRun(t, "", "analyze", "--source", "prom-api", "--target", server.URL, "--format", "json", "--limit", "0"))

	assertTruth(t, viaAPI, truth)
	for metric, want := range map[string]string{
		"fixture_http_requests_total":             "counter",
		"fixture_queue_depth":                     "gauge",
		"fixture_request_duration_seconds_bucket": "histogram",
	} {
		if m, _ := metricByName(viaAPI, metric); m.Type != want {
			t.Errorf("%s: type = %q, want %q", metric, m.Type, want)
		}
	}
	a, err := json.Marshal(viaScrape.Metrics)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(viaAPI.Metrics)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Errorf("the same series analysed through the API and through a scrape differ:\nscrape: %s\napi:    %s", a, b)
	}
	if viaAPI.Source.Backend != "prometheus" || viaAPI.Source.BackendVersion != "3.16.0" {
		t.Errorf("source = %+v", viaAPI.Source)
	}
}

func TestAnalyze_PromAPIDefaultLimitBoundsTheRun(t *testing.T) {
	var text strings.Builder
	for i := range 30 {
		for j := range i + 1 {
			fmt.Fprintf(&text, "metric_%02d{n=\"v%d\"} 1\n", i, j)
		}
	}
	backend := newFakeBackend(t, parseExposition(t, text.String()))
	server := backend.prometheus()

	r := decode(t, mustRun(t, "", "analyze", "--source", "prom-api", "--target", server.URL, "--format", "json"))

	if len(r.Metrics) != 20 || r.Metrics[0].Name != "metric_29" {
		t.Fatalf("metrics = %d (first %q), want the 20 largest", len(r.Metrics), r.Metrics[0].Name)
	}
	if got := len(backend.seen("/api/v1/series")); got != 20 {
		t.Errorf("series queries = %d, want 20: the default run must stay small", got)
	}
	if got := len(backend.seen("")); got != 3+20 {
		t.Errorf("requests = %d, want 3 + one per metric", got)
	}
	if r.Metrics[0].Type != "" {
		t.Errorf("type = %q from a backend without metadata", r.Metrics[0].Type)
	}
	if r.Summary.TotalSeries != 465 {
		t.Errorf("total = %d, want the backend-wide 465", r.Summary.TotalSeries)
	}
}

func TestAnalyze_PromAPITruncatedMetricIsIncomplete(t *testing.T) {
	text, _ := fixture(t, 30)
	backend := newFakeBackend(t, parseExposition(t, text))
	server := backend.prometheus()

	r := decode(t, mustRun(t, "", "analyze", "--source", "prom-api", "--target", server.URL,
		"--format", "json", "--metric", "fixture_http_requests_total", "--max-series-per-metric", "50"))

	m := r.Metrics[0]
	if m.Complete {
		t.Error("a metric cut at --max-series-per-metric must be reported incomplete")
	}
	if m.Series != 120 {
		t.Errorf("series = %d, want the backend-reported 120 rather than the 50 fetched", m.Series)
	}
	table := mustRun(t, "", "analyze", "--source", "prom-api", "--target", server.URL,
		"--metric", "fixture_http_requests_total", "--max-series-per-metric", "50")
	if !strings.Contains(table, "[incomplete") {
		t.Errorf("the table does not flag the incomplete metric:\n%s", table)
	}
}

func TestAnalyze_VictoriaMetricsUsesServerSideAggregates(t *testing.T) {
	text, truth := fixture(t, 300)
	backend := newFakeBackend(t, parseExposition(t, text))
	backend.families = declaredTypes(text)
	server := backend.victoriaMetrics()

	r := decode(t, mustRun(t, "", "analyze", "--source", "prom-api", "--target", server.URL, "--format", "json", "--limit", "0"))

	assertTruth(t, r, truth)
	if m, _ := metricByName(r, "fixture_request_duration_seconds_sum"); m.Type != "histogram" {
		t.Errorf("type = %q, want histogram", m.Type)
	}
	if r.Source.Backend != "victoriametrics" {
		t.Errorf("backend = %q", r.Source.Backend)
	}
	if r.Source.BackendVersion != "" {
		t.Errorf("backend version = %q: VictoriaMetrics reports a made-up Prometheus version that must not be shown", r.Source.BackendVersion)
	}
	if len(backend.seen("/api/v1/series")) != 0 {
		t.Error("the series endpoint was called")
	}
	uuid, _ := metricByName(r, "fixture_uuid_requests_total")
	for _, l := range uuid.Labels {
		switch l.Name {
		case "request_id":
			if !l.DistinctValuesExact || l.DistributionExact || l.DistinctValues != 300 {
				t.Errorf("request_id = %+v: the count is exact, the distribution beyond the top values is not", l)
			}
		case "env":
			if !l.DistinctValuesExact || !l.DistributionExact || l.DistinctValues != 3 || l.TopValues[0].Series != 100 {
				t.Errorf("env = %+v, want an exact 3-way split", l)
			}
		}
	}
}

func TestTop_PromAPIWithOwners(t *testing.T) {
	text, _ := fixture(t, 30)
	backend := newFakeBackend(t, parseExposition(t, text))
	server := backend.prometheus()
	teams := filepath.Join(t.TempDir(), "teams.yaml")
	writeFile(t, teams, `version: 1
default: unowned
rules:
  - owner: payments
    match:
      __name__: ["fixture_numeric_*", "fixture_path_*"]
  - owner: platform
    match:
      env: [prod]
`)
	r := decode(t, mustRun(t, "", "top", "--source", "prom-api", "--target", server.URL, "--teams", teams, "--limit", "0", "--format", "json"))
	table := mustRun(t, "", "top", "--source", "prom-api", "--target", server.URL, "--teams", teams, "--limit", "0")

	if len(r.Owners) != 3 {
		t.Fatalf("owners = %+v", r.Owners)
	}
	series := map[string]uint64{}
	var sum uint64
	for _, o := range r.Owners {
		series[o.Owner] = o.Series
		sum += o.Series
	}
	// payments: two whole metrics of 30. platform: env=prod in the five other
	// exploding metrics, 10 each. Everything else falls to the default.
	if series["payments"] != 60 || series["platform"] != 50 {
		t.Errorf("owners = %+v, want payments=60 platform=50", series)
	}
	if sum != r.Summary.AnalyzedSeries {
		t.Errorf("owner series sum to %d, want every analyzed series (%d) attributed", sum, r.Summary.AnalyzedSeries)
	}
	for _, want := range []string{"BY OWNER", "payments", "platform", "unowned", "RANK", "FINDINGS"} {
		if !strings.Contains(table, want) {
			t.Errorf("top table lacks %q:\n%s", want, table)
		}
	}
}

func TestTop_OwnersUnavailableOnServerSideAggregates(t *testing.T) {
	text, _ := fixture(t, 5)
	backend := newFakeBackend(t, parseExposition(t, text))
	server := backend.victoriaMetrics()
	teams := filepath.Join(t.TempDir(), "teams.yaml")
	writeFile(t, teams, "version: 1\nrules:\n  - owner: a\n    match:\n      env: [prod]\n")

	got := runOK(t, "", "top", "--source", "prom-api", "--target", server.URL, "--teams", teams, "--format", "json")
	r := decode(t, got.stdout)

	if len(r.Owners) != 0 {
		t.Errorf("owners = %+v, want none", r.Owners)
	}
	if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "ownership rules were not applied") {
		t.Errorf("warnings = %q, want the reason attribution is missing", r.Warnings)
	}
	if !strings.Contains(got.stderr, "warning: ownership rules were not applied") {
		t.Errorf("stderr = %q, want the warning repeated there", got.stderr)
	}
}

func TestOwnershipWarnings(t *testing.T) {
	text, _ := fixture(t, 30)
	backend := newFakeBackend(t, parseExposition(t, text))
	server := backend.prometheus()
	teams := filepath.Join(t.TempDir(), "teams.yaml")
	writeFile(t, teams, "version: 1\nrules:\n  - owner: a\n    match:\n      env: [prod]\n  - owner: b\n    match:\n      namespase: [payments]\n")

	got := runOK(t, "", "top", "--source", "prom-api", "--target", server.URL, "--teams", teams, "--format", "json",
		"--metric", "fixture_uuid_requests_total", "--max-series-per-metric", "10")
	r := decode(t, got.stdout)

	joined := strings.Join(r.Warnings, "\n")
	for _, want := range []string{
		`ownership rules refer to label "namespase", which none of the analysed metrics has`,
		"ownership covers only the series that were fetched for 1 incomplete metric,",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("warnings %q lack %q", r.Warnings, want)
		}
	}
}

func TestAnalyze_PromAPIFailedMetricStaysInTheRanking(t *testing.T) {
	text, _ := fixture(t, 30)
	backend := newFakeBackend(t, parseExposition(t, text))
	backend.failSeriesFor = "fixture_http_requests_total"
	server := backend.prometheus()

	got := runOK(t, "", "top", "--source", "prom-api", "--target", server.URL, "--limit", "3")

	if !strings.Contains(got.stdout, "fixture_http_requests_total") || !strings.Contains(got.stdout, "120*") {
		t.Errorf("the failed metric, the largest one, must stay in the ranking with its series count marked incomplete:\n%s", got.stdout)
	}
	if !strings.Contains(got.stdout, "WARNINGS") || !strings.Contains(got.stdout, `metric "fixture_http_requests_total"`) {
		t.Errorf("the failure must be reported:\n%s", got.stdout)
	}
}

func TestAnalyze_PromAPIListedButInactiveMetricIsExplained(t *testing.T) {
	text, _ := fixture(t, 30)
	backend := newFakeBackend(t, parseExposition(t, text))
	backend.emptySeriesFor = "fixture_cpu_seconds_total"
	server := backend.prometheus()

	got := runOK(t, "", "analyze", "--source", "prom-api", "--target", server.URL, "--limit", "0", "--format", "json")
	r := decode(t, got.stdout)

	if _, ok := metricByName(r, "fixture_cpu_seconds_total"); ok {
		t.Error("a metric without active series must not be analysed")
	}
	want := `metric "fixture_cpu_seconds_total": the backend lists 64 series, but none were active in the last 5m`
	if !slices.Contains(r.Warnings, want) {
		t.Errorf("warnings = %q, want %q", r.Warnings, want)
	}
}

func TestFix_WarnsWhenTheMetricIsIncomplete(t *testing.T) {
	text, _ := fixture(t, 30)
	backend := newFakeBackend(t, parseExposition(t, text))
	server := backend.prometheus()

	got := runOK(t, "", "fix", "fixture_uuid_requests_total", "--source", "prom-api", "--target", server.URL, "--max-series-per-metric", "10")

	if !strings.Contains(got.stderr, `warning: metric "fixture_uuid_requests_total" is incomplete`) {
		t.Errorf("stderr = %q, want the incompleteness stated", got.stderr)
	}
	if !strings.Contains(got.stdout, "metric_relabel_configs:") {
		t.Errorf("the advice must still be printed:\n%s", got.stdout)
	}
}

func TestFix_WarnsWhenASummaryLeftOutLabels(t *testing.T) {
	// Arrange: VictoriaMetrics gives one count of env and not the other, so
	// the summary covers the metric's series but not all of its labels.
	text, _ := fixture(t, 30)
	backend := newFakeBackend(t, parseExposition(t, text))
	backend.oneSided = "env"
	server := backend.victoriaMetrics()

	// Act
	got := run(t, "", nil, "fix", "fixture_uuid_requests_total", "--source", "prom-api", "--target", server.URL, "--strict")

	// Assert
	want := `warning: metric "fixture_uuid_requests_total" is incomplete: only part of it was analysed ` +
		`(some of its series or labels), so findings may be missing`
	if !strings.Contains(got.stderr, want) || got.code != ExitIncomplete {
		t.Errorf("exit %d, stderr = %q; want %q and exit %d", got.code, got.stderr, want, ExitIncomplete)
	}
}

func TestMaxDurationStopsTheRun(t *testing.T) {
	hang := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer hang.Close()

	start := time.Now()
	got := run(t, "", nil, "analyze", "--source", "prom-api", "--target", hang.URL, "--metric", "m", "--max-duration", "200ms")

	if got.code != ExitError || !strings.Contains(got.stderr, "stopped after --max-duration 200ms") {
		t.Errorf("exit %d, stderr %q", got.code, got.stderr)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("took %s, want about the limit", elapsed)
	}
}

func TestFix_PromAPIQueriesOnlyThatMetric(t *testing.T) {
	text, _ := fixture(t, 30)
	backend := newFakeBackend(t, parseExposition(t, text))
	server := backend.prometheus()

	out := mustRun(t, "", "fix", "fixture_ip_connections", "--source", "prom-api", "--target", server.URL)

	if !strings.Contains(out, "metric_relabel_configs:") || !strings.Contains(out, "client_ip") {
		t.Errorf("no relabel config for the finding:\n%s", out)
	}
	queries := backend.seen("/api/v1/series")
	if len(queries) != 1 {
		t.Fatalf("series queries = %d, want 1", len(queries))
	}
	if got := queries[0].Form.Get("match[]"); got != `{__name__="fixture_ip_connections"}` {
		t.Errorf("selector = %s", got)
	}
}

func TestAnalyze_FailedNamedMetricIsNotCalledMissing(t *testing.T) {
	text, _ := fixture(t, 30)
	backend := newFakeBackend(t, parseExposition(t, text))
	// Too small to be in the ten metrics the backend lists for a named run,
	// so its size is unknown and it cannot be kept as an incomplete entry.
	backend.failSeriesFor = "fixture_queue_depth"
	server := backend.prometheus()
	base := []string{"analyze", "--source", "prom-api", "--target", server.URL, "--format", "json", "--metric", "fixture_queue_depth"}

	t.Run("next to a metric that works", func(t *testing.T) {
		got := runOK(t, "", append(base[:len(base):len(base)], "--metric", "fixture_cpu_seconds_total")...)
		r := decode(t, got.stdout)

		if len(r.Metrics) != 1 || len(r.Warnings) != 1 {
			t.Fatalf("metrics = %d, warnings = %q", len(r.Metrics), r.Warnings)
		}
		if !strings.Contains(r.Warnings[0], `metric "fixture_queue_depth":`) || !strings.Contains(r.Warnings[0], "timed out") {
			t.Errorf("warning = %q, want the failure", r.Warnings[0])
		}
		if strings.Contains(strings.Join(r.Warnings, " "), "not found") {
			t.Errorf("a metric that failed must not be reported as not found: %q", r.Warnings)
		}
	})
	t.Run("next to a metric that does not exist", func(t *testing.T) {
		got := run(t, "", nil, append(base[:len(base):len(base)], "--metric", "no_such_metric")...)

		if got.code != ExitError {
			t.Fatalf("exit %d, want %d", got.code, ExitError)
		}
		for _, want := range []string{"could be analysed", "timed out", `not found at the source: "no_such_metric"`} {
			if !strings.Contains(got.stderr, want) {
				t.Errorf("stderr %q lacks %q", got.stderr, want)
			}
		}
	})
}
