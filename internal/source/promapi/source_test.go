package promapi

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alexremn/cardinalityd/internal/source"
)

var _ source.Source = (*Source)(nil)

func TestNew_Validation(t *testing.T) {
	tests := []struct {
		name    string
		opts    Options
		wantErr string
	}{
		{"http ok", Options{BaseURL: "http://prom:9090"}, ""},
		{"https with path ok", Options{BaseURL: "https://vm.example/select/0/prometheus/"}, ""},
		{"userinfo ok", Options{BaseURL: "https://u:p@vm.example"}, ""},
		{"empty", Options{}, "scheme"},
		{"unparsable", Options{BaseURL: "http://[::1"}, "invalid base URL"},
		{"ftp", Options{BaseURL: "ftp://prom"}, "scheme"},
		{"no host", Options{BaseURL: "http:///api"}, "host"},
		{"query", Options{BaseURL: "http://prom/?x=1"}, "query"},
		{"empty query", Options{BaseURL: "http://prom/?"}, "query"},
		{"fragment", Options{BaseURL: "http://prom/#frag"}, "fragment"},
		{"empty fragment", Options{BaseURL: "http://prom/#"}, "fragment"},
		{"negative concurrency", Options{BaseURL: "http://p", Concurrency: -1}, "Concurrency"},
		{"negative limit", Options{BaseURL: "http://p", Limit: -1}, "Limit"},
		{"negative max series", Options{BaseURL: "http://p", MaxSeriesPerMetric: -1}, "MaxSeriesPerMetric"},
		{"negative lookback", Options{BaseURL: "http://p", Lookback: -time.Second}, "Lookback"},
		{"negative topk", Options{BaseURL: "http://p", TopK: -1}, "TopK"},
		{"negative sample", Options{BaseURL: "http://p", SampleSize: -1}, "SampleSize"},
		{"empty metric", Options{BaseURL: "http://p", Metrics: []string{"a", ""}}, "metric 1 is empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			s, err := New(tt.opts)

			// Assert
			if tt.wantErr == "" {
				if err != nil || s == nil {
					t.Fatalf("New() = %v, %v; want a source", s, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("New() error = %v; want it to mention %q", err, tt.wantErr)
			}
		})
	}
}

func TestNew_ErrorDoesNotLeakCredentials(t *testing.T) {
	_, err := New(Options{BaseURL: "http://user:s3cret@[::1"})
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("error = %v; want an error without the password", err)
	}
}

func TestNew_DefaultsAndDedupe(t *testing.T) {
	// Arrange
	metrics := []string{"b", "a", "b", "c", "a"}

	// Act
	s, err := New(Options{BaseURL: "http://p", Metrics: metrics})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	o := s.opts
	if !slices.Equal(o.Metrics, []string{"b", "a", "c"}) {
		t.Errorf("Metrics = %v", o.Metrics)
	}
	metrics[0] = "mutated"
	if o.Metrics[0] != "b" {
		t.Error("New must not alias the caller's Metrics slice")
	}
	if o.Concurrency != DefaultConcurrency || o.MaxSeriesPerMetric != DefaultMaxSeriesPerMetric ||
		o.Lookback != DefaultLookback || o.TopK != DefaultTopK || o.SampleSize != DefaultSampleSize ||
		o.UserAgent != "cardinalityd" || o.Now == nil {
		t.Errorf("defaults not applied: %+v", o)
	}
	if o.HTTPClient == nil || o.HTTPClient.Timeout != 2*time.Minute {
		t.Errorf("default client = %+v; want a 2m timeout", o.HTTPClient)
	}
}

// promFake serves the Prometheus captures plus the given series bodies.
func promFake(t *testing.T, prefix string, series map[string]string) *fakeServer {
	t.Helper()
	replies := map[string]reply{"buildinfo": ok(promBuildInfo), "tsdb": ok(promTSDB)}
	for metric, body := range series {
		replies["series "+metric] = ok(body)
	}
	return newFake(t, prefix, replay(replies))
}

func TestStream_PrometheusExactRequests(t *testing.T) {
	// Arrange
	f := promFake(t, "/prom", map[string]string{"prometheus_http_requests_total": promSeriesTruncated})
	s := newTestSource(t, f.URL+"/prom/", func(o *Options) { o.Limit = 1; o.UserAgent = "ua-test" })
	sink := newSink()

	// Act
	stats, err := s.Stream(context.Background(), sink)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	reqs := f.requests()
	if len(reqs) != 4 {
		t.Fatalf("requests = %v; want buildinfo, tsdb, metadata, series", f.keys())
	}
	wantGets := []struct{ path, query string }{
		{"/prom/api/v1/status/buildinfo", ""},
		{"/prom/api/v1/status/tsdb", "limit=1&topN=1"},
		{"/prom/api/v1/metadata", "limit=10000&partial_response=false"},
	}
	for i, w := range wantGets {
		r := reqs[i]
		if r.Method != http.MethodGet || r.EscapedPath != w.path || r.Query.Encode() != w.query {
			t.Errorf("request %d = %s %s?%s; want GET %s?%s", i, r.Method, r.EscapedPath, r.Query.Encode(), w.path, w.query)
		}
	}
	series := reqs[3]
	wantForm := url.Values{
		"match[]": {`{__name__="prometheus_http_requests_total"}`},
		"start":   {startUnix},
		"end":     {endUnix},
		"limit":   {"1000001"},
		// Thanos needs it; every other backend was seen to ignore it.
		"partial_response": {"false"},
	}
	if series.Method != http.MethodPost || series.EscapedPath != "/prom/api/v1/series" ||
		len(series.Query) != 0 || series.Form.Encode() != wantForm.Encode() {
		t.Errorf("series request = %s %s?%v body %v; want POST form %v",
			series.Method, series.EscapedPath, series.Query, series.Form, wantForm)
	}
	if ct := series.Header.Get("Content-Type"); ct != "application/x-www-form-urlencoded" {
		t.Errorf("Content-Type = %q", ct)
	}
	for i, r := range reqs {
		if r.Header.Get("User-Agent") != "ua-test" || r.Header.Get("Accept") != "application/json" {
			t.Errorf("request %d headers = %v", i, r.Header)
		}
	}
	want := source.Stats{Backend: BackendPrometheus, BackendVersion: "3.16.0", TotalSeries: 579}
	if stats.Backend != want.Backend || stats.BackendVersion != want.BackendVersion ||
		stats.TotalSeries != want.TotalSeries || len(stats.Warnings) != 0 {
		t.Errorf("stats = %+v; want %+v", stats, want)
	}
	wantSeries := source.Series{Metric: "prometheus_http_requests_total", Labels: []source.Label{
		{Name: "app", Value: "prometheus"}, {Name: "code", Value: "200"}, {Name: "handler", Value: "/"}, {Name: "instance", Value: "localhost:9090"}, {Name: "job", Value: "prometheus"},
	}}
	if len(sink.series) != 1 || !seriesEqual(sink.series[0], wantSeries) {
		t.Errorf("series = %+v; want %+v", sink.series, wantSeries)
	}
	wantEnd := source.MetricEnd{Metric: "prometheus_http_requests_total", Truncated: true, Reported: 65}
	if !slices.Equal(sink.ends, []source.MetricEnd{wantEnd}) {
		t.Errorf("ends = %+v; want %+v", sink.ends, wantEnd)
	}
}

func TestStream_BaseURLWithoutPath(t *testing.T) {
	f := promFake(t, "", nil)
	s := newTestSource(t, f.URL, func(o *Options) { o.Limit = 1 })

	_, _ = s.Stream(context.Background(), newSink())

	reqs := f.requests()
	if len(reqs) == 0 || reqs[0].EscapedPath != "/api/v1/status/buildinfo" {
		t.Fatalf("requests = %v", f.keys())
	}
}

func TestStream_BackendDetection(t *testing.T) {
	unknownTSDB := `{"status":"success","data":{"seriesCountByMetricName":[{"name":"m","value":1}]}}`
	tests := []struct {
		name        string
		buildinfo   reply
		tsdb        string
		wantBackend string
		wantVersion string
		wantTotal   uint64
		wantKeys    []string
	}{
		{"prometheus", ok(promBuildInfo), promTSDB, BackendPrometheus, "3.16.0", 579,
			[]string{"buildinfo", "tsdb", "metadata", "series prometheus_http_requests_total"}},
		{"Prometheus' shape without buildinfo is not named", reply{http.StatusInternalServerError, "oops"}, promTSDB, "", "", 579,
			[]string{"buildinfo", "tsdb", "metadata", "series prometheus_http_requests_total"}},
		{"victoriametrics ignores fake version", ok(vmBuildInfo), vmTSDBGlobal, BackendVictoriaMetrics, "", 40003,
			[]string{"buildinfo", "tsdb", "metadata", "tsdb probe_big_total"}},
		{"unknown uses series strategy", ok(promBuildInfo), unknownTSDB, "", "", 0,
			[]string{"buildinfo", "tsdb", "metadata", "series m"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFake(t, "", replay(map[string]reply{"buildinfo": tt.buildinfo, "tsdb": ok(tt.tsdb)}))
			s := newTestSource(t, f.URL, func(o *Options) { o.Limit = 1 })

			// Act
			stats, _ := s.Stream(context.Background(), newSink())

			// Assert
			if stats.Backend != tt.wantBackend || stats.BackendVersion != tt.wantVersion || stats.TotalSeries != tt.wantTotal {
				t.Errorf("stats = %+v", stats)
			}
			if got := f.keys(); !slices.Equal(got, tt.wantKeys) {
				t.Errorf("calls = %q; want %q", got, tt.wantKeys)
			}
		})
	}
}

func TestStream_ZeroMetricsSelected(t *testing.T) {
	emptyTSDB := func(total int) handlerFunc {
		return replay(map[string]reply{"buildinfo": ok(thanosBuildInfo), "tsdb": ok(
			`{"status":"success","data":{"headStats":{"numSeries":` + strconv.Itoa(total) + `},"seriesCountByMetricName":[]}}`)})
	}
	emptyMimir := newMimir(t)
	emptyMimir.metrics = map[string][]map[string]string{}
	emptyCortex := newCortex(t)
	emptyCortex.metrics = map[string][]map[string]string{}
	tests := []struct {
		name    string
		handler handlerFunc
		prefix  string
		metrics []string
		want    []string
	}{
		// Thanos Query answers so until it has found its stores.
		{"an empty TSDB status", emptyTSDB(0), "", nil, []string{"the backend lists no metrics"}},
		{"an empty list next to a series total", emptyTSDB(14282), "", nil,
			[]string{"the backend lists no metrics, although it reports 14282 series"}},
		{"an empty Mimir ranking", emptyMimir.handle, "/prometheus", nil, []string{"the backend lists no metrics"}},
		{"an empty names list", emptyCortex.handle, "/prometheus", nil, []string{"the backend lists no metrics"}},
		{"named metrics are never an empty selection", emptyTSDB(0), "", []string{"up"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFake(t, tt.prefix, tt.handler)
			sink := newSink()

			// Act
			stats, err := newTestSource(t, f.URL+tt.prefix, both(withTenant("t1"), func(o *Options) { o.Metrics = tt.metrics })).
				Stream(context.Background(), sink)

			// Assert: an empty report must not pass for a clean one.
			if tt.metrics != nil {
				if slices.ContainsFunc(stats.Warnings, func(w string) bool { return strings.Contains(w, "lists no metrics") }) {
					t.Errorf("warnings = %q", stats.Warnings)
				}
				return
			}
			if err != nil || !slices.Equal(stats.Warnings, tt.want) || len(sink.series)+len(sink.summaries) != 0 {
				t.Errorf("Stream = %v, warnings %q; want %q", err, stats.Warnings, tt.want)
			}
		})
	}
}

func seriesEqual(a, b source.Series) bool {
	return a.Metric == b.Metric && slices.Equal(a.Labels, b.Labels)
}
