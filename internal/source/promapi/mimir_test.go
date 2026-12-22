package promapi

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
)

// newMimir is a Grafana Mimir under /prometheus whose tenant t1 has the
// cardinality API and the metrics of fixtureMetrics.
func newMimir(t *testing.T) *modelBackend {
	return &modelBackend{t: t, prefix: "/prometheus", metrics: fixtureMetrics(), mimir: true, cardinality: true, tenant: "t1"}
}

// serve starts b behind a fake server; wrap, when set, may answer first.
func serve(t *testing.T, b *modelBackend, wrap func(w http.ResponseWriter, req *request) bool) *fakeServer {
	t.Helper()
	return newFake(t, b.prefix, func(w http.ResponseWriter, r *http.Request, req *request) {
		if wrap != nil && wrap(w, req) {
			return
		}
		b.handle(w, r, req)
	})
}

// failing answers the requests with the given keys with status.
func failing(status int, keys ...string) func(w http.ResponseWriter, req *request) bool {
	return func(w http.ResponseWriter, req *request) bool {
		if !slices.Contains(keys, req.key()) {
			return false
		}
		writeText(w, status, "busy\n")
		return true
	}
}

func streamModel(t *testing.T, f *fakeServer, prefix string, mod func(*Options)) (source.Stats, *recSink, error) {
	t.Helper()
	sink := newSink()
	stats, err := newTestSource(t, f.URL+prefix, mod).Stream(context.Background(), sink)
	return stats, sink, err
}

func TestStream_MimirSummary(t *testing.T) {
	// Arrange
	f := serve(t, newMimir(t), nil)

	// Act
	stats, sink, err := streamModel(t, f, "/prometheus", both(withTenant("t1"), func(o *Options) { o.Concurrency = 1 }))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if stats.Backend != BackendMimir || stats.BackendVersion != "3.2.5" || stats.TotalSeries != 305 || len(stats.Warnings) != 0 {
		t.Errorf("stats = %+v", stats)
	}
	wantKeys := []string{
		"buildinfo", "tsdb", "card values __name__", "metadata",
		"card names big_total", "card values big_total __name__,env,id", "values id",
		"card names http_requests_total", "card values http_requests_total __name__,code,method",
		"card names up", "card values up __name__,job",
	}
	if got := f.keys(); !slices.Equal(got, wantKeys) {
		t.Errorf("calls = %q\nwant    %q", got, wantKeys)
	}
	// id has more values than the top list holds, so a sample follows.
	ids := make([]source.ValueCount, 0, 100)
	for i := range 100 {
		ids = append(ids, source.ValueCount{Value: "u" + strconv.Itoa(1000+i), Series: 1})
	}
	sampled := make([]string, 0, DefaultSampleSize-100)
	for i := 100; i < DefaultSampleSize; i++ {
		sampled = append(sampled, "u"+strconv.Itoa(1000+i))
	}
	want := []source.MetricSummary{
		{Metric: "big_total", Series: 300, Labels: []source.LabelSummary{
			{Name: "env", Series: 300, Distinct: 3, Top: []source.ValueCount{{Value: "dev", Series: 100}, {Value: "prod", Series: 100}, {Value: "staging", Series: 100}}},
			{Name: "id", Series: 300, Distinct: 300, Top: ids, Sample: sampled},
		}},
		{Metric: "http_requests_total", Series: 4, Labels: []source.LabelSummary{
			{Name: "code", Series: 4, Distinct: 3, Top: []source.ValueCount{{Value: "200", Series: 2}, {Value: "404", Series: 1}, {Value: "500", Series: 1}}},
			{Name: "method", Series: 4, Distinct: 2, Top: []source.ValueCount{{Value: "GET", Series: 3}, {Value: "POST", Series: 1}}},
		}},
		{Metric: "up", Series: 1, Labels: []source.LabelSummary{{Name: "job", Series: 1, Distinct: 1, Top: []source.ValueCount{{Value: "a", Series: 1}}}}},
	}
	if !reflect.DeepEqual(sink.summaries, want) {
		t.Errorf("summaries = %+v\nwant        %+v", sink.summaries, want)
	}
	if len(sink.series) != 0 || len(sink.ends) != 0 {
		t.Errorf("series %d, ends %v; want summaries only", len(sink.series), sink.ends)
	}
}

func TestStream_MimirExactRequests(t *testing.T) {
	// Arrange
	f := serve(t, newMimir(t), nil)

	// Act
	_, _, err := streamModel(t, f, "/prometheus/", both(withTenant("t1"), func(o *Options) {
		o.Metrics = []string{"big_total"}
		o.TopK = 150
		o.SampleSize = 7
	}))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	sel := escQ(`{__name__="big_total"}`)
	names := "label_names%5B%5D="
	want := []struct{ path, query string }{
		{"/prometheus/api/v1/status/buildinfo", ""},
		{"/prometheus/api/v1/status/tsdb", "limit=10&topN=10"},
		{"/prometheus/api/v1/cardinality/label_values", "count_method=active&" + names + "__name__&limit=10"},
		{"/prometheus/api/v1/metadata", "limit=10000&partial_response=false"},
		{"/prometheus/api/v1/cardinality/label_names", "count_method=active&limit=151&selector=" + sel},
		{"/prometheus/api/v1/cardinality/label_values",
			"count_method=active&" + names + "__name__&" + names + "env&" + names + "id&limit=150&selector=" + sel},
		{"/prometheus/api/v1/label/id/values", "end=" + endUnix + "&limit=7&match%5B%5D=" + sel + "&partial_response=false&start=" + startUnix},
	}
	reqs := f.requests()
	if len(reqs) != len(want) {
		t.Fatalf("calls = %q", f.keys())
	}
	for i, w := range want {
		r := reqs[i]
		if r.Method != http.MethodGet || r.EscapedPath != w.path || r.Query.Encode() != w.query {
			t.Errorf("request %d = %s %s?%s\nwant          GET %s?%s", i, r.Method, r.EscapedPath, r.Query.Encode(), w.path, w.query)
		}
	}
}

func TestDiscover_MimirRankingLimit(t *testing.T) {
	many := func(n int) map[string][]map[string]string {
		out := map[string][]map[string]string{}
		for i := range n {
			out["m"+strconv.Itoa(1000+i)] = numberedSets(1 + i%7)
		}
		return out
	}
	clamped := []string{"Grafana Mimir ranks at most 500 metrics: the backend lists 600 metric names, only the 500 with the most series were analysed"}
	tests := []struct {
		name      string
		metrics   int
		limit     int
		wantLimit string
		wantN     int
		want      []string
	}{
		{"all metrics clamps at 500", 600, 0, "500", 500, clamped},
		{"a limit above 500 clamps", 600, 1000, "500", 500, clamped},
		{"a limit within 500", 600, 300, "300", 300, nil},
		{"a limit of exactly 500", 600, 500, "500", 500, nil},
		{"exactly 500 names", 500, 0, "500", 500, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := newMimir(t)
			b.metrics = many(tt.metrics)
			f := serve(t, b, nil)
			s := newTestSource(t, f.URL+"/prometheus", both(withTenant("t1"), func(o *Options) { o.Limit = tt.limit }))

			// Act
			p, err := s.discover(context.Background(), window{})

			// Assert
			if err != nil || !slices.Equal(p.stats.Warnings, tt.want) || len(p.targets) != tt.wantN {
				t.Fatalf("discover = %d targets, warnings %q, %v; want %d, %q", len(p.targets), p.stats.Warnings, err, tt.wantN, tt.want)
			}
			if got := f.requests()[2].Query.Get("limit"); got != tt.wantLimit {
				t.Errorf("ranking limit = %s; want %s", got, tt.wantLimit)
			}
			if p.targets[0].reported != 7 || p.targets[len(p.targets)-1].reported > p.targets[0].reported {
				t.Errorf("targets are not ranked: first %+v, last %+v", p.targets[0], p.targets[len(p.targets)-1])
			}
		})
	}
}

func TestStream_MimirReadsValuesOfTheLongestItAccepts(t *testing.T) {
	// Arrange: 8 labels of 100 values of 2,048 bytes each, the longest
	// Mimir accepts by default (-validation.max-length-label-value).
	sets := make([]map[string]string, 100)
	for i := range sets {
		sets[i] = map[string]string{}
		for l := range 8 {
			sets[i]["q"+strconv.Itoa(l)] = strings.Repeat("v", 2044) + strconv.Itoa(1000+i)
		}
	}
	b := newMimir(t)
	b.metrics = map[string][]map[string]string{"long": sets}
	f := serve(t, b, nil)

	// Act
	stats, sink, err := streamModel(t, f, "/prometheus", withTenant("t1"))

	// Assert
	if err != nil || len(stats.Warnings) != 0 || len(sink.summaries) != 1 {
		t.Fatalf("Stream = %v, warnings %.300q, %d summaries", err, stats.Warnings, len(sink.summaries))
	}
	for _, l := range sink.summaries[0].Labels {
		if len(l.Top) != 100 {
			t.Errorf("label %s: %d top values; want 100", l.Name, len(l.Top))
		}
	}
}

// numberedSets returns n label sets with a distinct id.
func numberedSets(n int) []map[string]string {
	out := make([]map[string]string, n)
	for i := range out {
		out[i] = map[string]string{"id": strconv.Itoa(i)}
	}
	return out
}

func TestStream_MimirSplitsLabelNames(t *testing.T) {
	wide := map[string]string{}
	for i := range 250 {
		wide["l"+strconv.Itoa(100+i)] = "v"
	}
	tests := []struct {
		name         string
		topK         int
		wantRequests []int // label names per label values request
		wantLabels   int
		wantWarnings []string
	}{
		{"a label list cut at topN", 0, []int{100, 1}, 100,
			[]string{`metric "wide": at least 100 labels; only those the backend listed were analysed`}},
		// 300 values per label: 33 names a request keep it to 10,000 values.
		{"more labels than one request holds", 300, []int{33, 33, 33, 33, 33, 33, 33, 20}, 250, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := newMimir(t)
			b.metrics = map[string][]map[string]string{"wide": {wide}}
			f := serve(t, b, nil)

			// Act
			stats, sink, err := streamModel(t, f, "/prometheus", both(withTenant("t1"), func(o *Options) { o.TopK = tt.topK }))

			// Assert
			if err != nil || !slices.Equal(stats.Warnings, tt.wantWarnings) {
				t.Fatalf("Stream = %v, warnings %q; want %q", err, stats.Warnings, tt.wantWarnings)
			}
			var sizes []int
			for _, r := range f.requests() {
				if r.key() != "card values __name__" && strings.HasPrefix(r.key(), "card values") {
					sizes = append(sizes, len(r.Query["label_names[]"]))
				}
			}
			if !slices.Equal(sizes, tt.wantRequests) {
				t.Errorf("label names per request = %v; want %v", sizes, tt.wantRequests)
			}
			if len(sink.summaries) != 1 || len(sink.summaries[0].Labels) != tt.wantLabels || sink.summaries[0].Series != 1 {
				t.Errorf("summaries = %d, labels %d; want one with %d", len(sink.summaries), len(sink.summaries[0].Labels), tt.wantLabels)
			}
		})
	}
}

func TestStream_MimirOutcomesStayVisible(t *testing.T) {
	tests := []struct {
		name          string
		omit          string
		wrap          func(w http.ResponseWriter, req *request) bool
		wantSummaries []string
		wantEnds      []source.MetricEnd
		wantWarnings  []string
	}{
		{
			name:          "a label the API leaves out is reported",
			omit:          "env",
			wantSummaries: []string{"big_total", "http_requests_total", "up"},
			wantWarnings:  []string{`metric "big_total": label "env" is missing from one of the backend's label lists; it was not analysed`},
		},
		{
			name:          "a failed metric keeps its ranked count",
			wrap:          failing(http.StatusServiceUnavailable, "card names big_total", "card values http_requests_total __name__,code,method"),
			wantSummaries: []string{"up"},
			wantEnds:      []source.MetricEnd{{Metric: "big_total", Truncated: true, Reported: 300}, {Metric: "http_requests_total", Truncated: true, Reported: 4}},
			wantWarnings: []string{
				`metric "big_total": GET /prometheus/api/v1/cardinality/label_names: HTTP 503 Service Unavailable`,
				`metric "http_requests_total": GET /prometheus/api/v1/cardinality/label_values: HTTP 503 Service Unavailable`,
			},
		},
		{
			name: "a listed metric the API then reports empty is explained",
			wrap: func(w http.ResponseWriter, req *request) bool {
				if req.key() != "card values up __name__,job" {
					return false
				}
				_, _ = w.Write([]byte(`{"series_count_total":305,"labels":[]}`))
				return true
			},
			wantSummaries: []string{"big_total", "http_requests_total"},
			wantWarnings:  []string{`metric "up": the backend lists 1 series, but its cardinality API for this metric reports none`},
		},
		{
			name: "an undecodable answer fails the metric",
			wrap: func(w http.ResponseWriter, req *request) bool {
				if req.key() != "card names up" {
					return false
				}
				_, _ = w.Write([]byte(`{"label_names_count":`))
				return true
			},
			wantSummaries: []string{"big_total", "http_requests_total"},
			wantEnds:      []source.MetricEnd{{Metric: "up", Truncated: true, Reported: 1}},
			wantWarnings:  []string{`metric "up": decode response: unexpected EOF`},
		},
		{
			name:          "a failed value sample is a warning",
			wrap:          failing(http.StatusServiceUnavailable, "values id"),
			wantSummaries: []string{"big_total", "http_requests_total", "up"},
			wantWarnings:  []string{`metric "big_total": label "id": value sample: GET /prometheus/api/v1/label/id/values: HTTP 503 Service Unavailable`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := newMimir(t)
			b.omit = tt.omit
			f := serve(t, b, tt.wrap)

			// Act
			stats, sink, err := streamModel(t, f, "/prometheus", both(withTenant("t1"), func(o *Options) { o.Concurrency = 1 }))

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, s := range sink.summaries {
				got = append(got, s.Metric)
			}
			if !slices.Equal(got, tt.wantSummaries) || !slices.Equal(sink.ends, tt.wantEnds) {
				t.Errorf("summaries = %q, ends %+v; want %q, %+v", got, sink.ends, tt.wantSummaries, tt.wantEnds)
			}
			if !slices.Equal(stats.Warnings, tt.wantWarnings) {
				t.Errorf("warnings = %q\nwant       %q", stats.Warnings, tt.wantWarnings)
			}
		})
	}
}

func TestStream_MimirNamedMetricWithoutSeries(t *testing.T) {
	f := serve(t, newMimir(t), nil)

	stats, sink, err := streamModel(t, f, "/prometheus", both(withTenant("t1"), func(o *Options) { o.Metrics = []string{"nope", "up"} }))

	if err != nil || len(stats.Warnings) != 0 {
		t.Fatalf("Stream = %v, warnings %q", err, stats.Warnings)
	}
	if len(sink.summaries) != 1 || sink.summaries[0].Metric != "up" || len(sink.ends) != 0 {
		t.Errorf("summaries = %+v, ends %+v; want up only", sink.summaries, sink.ends)
	}
}
