package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnalyze_PromAPIAgreesWithScrape(t *testing.T) {
	text, truth := fixture(t, 30)
	backend := newFakeBackend(t, parseExposition(t, text))
	server := backend.prometheus()

	viaScrape := decode(t, mustRun(t, text, "analyze", "--source", "scrape", "--target", "-", "--format", "json"))
	viaAPI := decode(t, mustRun(t, "", "analyze", "--source", "prom-api", "--target", server.URL, "--format", "json", "--limit", "0"))

	assertTruth(t, viaAPI, truth)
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
	server := backend.victoriaMetrics()

	r := decode(t, mustRun(t, "", "analyze", "--source", "prom-api", "--target", server.URL, "--format", "json", "--limit", "0"))

	assertTruth(t, r, truth)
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

	r := decode(t, mustRun(t, "", "top", "--source", "prom-api", "--target", server.URL, "--teams", teams, "--format", "json"))

	if len(r.Owners) != 0 {
		t.Errorf("owners = %+v, want none", r.Owners)
	}
	if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "ownership rules were not applied") {
		t.Errorf("warnings = %q, want the reason attribution is missing", r.Warnings)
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
