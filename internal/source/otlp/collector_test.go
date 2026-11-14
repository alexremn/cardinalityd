package otlp

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/fixtures"
	"github.com/alexremn/cardinalityd/internal/source"
)

// collectorCapture is the first two exports of a real Collector,
// otel/opentelemetry-collector-contrib:0.165.0 with demo/otelcol.yaml, whose
// prometheus receiver scraped the fixture exposition of seed 1, scale 10.
const (
	collectorCapture = "testdata/collector.jsonl"
	captureSeed      = 1
	captureScale     = 10
)

// counter is a sink that counts the series of each metric.
type counter struct{ series map[string]int }

func (c *counter) Series(s source.Series) error {
	c.series[s.Metric]++
	if !slices.IsSortedFunc(s.Labels, func(a, b source.Label) int { return strings.Compare(a.Name, b.Name) }) {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func (c *counter) EndMetric(source.MetricEnd) error   { return nil }
func (c *counter) Summary(source.MetricSummary) error { return nil }

func TestStream_CollectorCaptureMatchesTheFixture(t *testing.T) {
	truth, err := fixtures.Generate(io.Discard, fixtures.Spec{Seed: captureSeed, Scale: captureScale})
	if err != nil {
		t.Fatal(err)
	}
	src, err := New(Options{Target: collectorCapture})
	if err != nil {
		t.Fatal(err)
	}
	got := &counter{series: map[string]int{}}

	stats, err := src.Stream(context.Background(), got)
	if err != nil {
		t.Fatal(err)
	}

	// The receiver turns the three series names of a Prometheus histogram
	// into one histogram metric with a data point per label set.
	want := map[string]int{"fixture_request_duration_seconds": 6}
	for _, m := range truth.Metrics {
		if !strings.HasPrefix(m.Name, "fixture_request_duration_seconds_") {
			want[m.Name] = m.Series
		}
	}
	// What Prometheus records about every scrape, one series each.
	for _, name := range []string{"up", "scrape_duration_seconds", "scrape_samples_scraped", "scrape_samples_post_metric_relabeling", "scrape_series_added"} {
		want[name] = 1
	}
	total := 0
	for name, n := range want {
		total += n
		if got.series[name] != n {
			t.Errorf("%s: %d series, want %d", name, got.series[name], n)
		}
	}
	if len(got.series) != len(want) || stats.TotalSeries != uint64(total) {
		t.Errorf("%d metrics and %d series, want %d and %d", len(got.series), stats.TotalSeries, len(want), total)
	}
	assertCaptureStats(t, stats)
}

func assertCaptureStats(t *testing.T, stats source.Stats) {
	t.Helper()
	types := map[string]string{
		"fixture_uuid_requests_total":      source.TypeCounter,
		"fixture_queue_depth":              source.TypeGauge,
		"fixture_ip_connections":           source.TypeGauge,
		"fixture_request_duration_seconds": source.TypeHistogram,
		"up":                               source.TypeGauge,
	}
	for name, typ := range types {
		if stats.MetricTypes[name] != typ {
			t.Errorf("type of %s = %q, want %q", name, stats.MetricTypes[name], typ)
		}
	}
	resource := []string{"otel.scope.name", "otel.scope.version", "server.address", "server.port", "service.instance.id", "service.name", "url.scheme"}
	if !slices.Equal(stats.ResourceLabels, resource) {
		t.Errorf("resource labels = %q, want %q", stats.ResourceLabels, resource)
	}
	if len(stats.Warnings) != 0 {
		t.Errorf("warnings = %q", stats.Warnings)
	}
}
