package promapi

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
)

// newCortex is a Cortex under /prometheus as it runs by default: no build
// info, no TSDB status, tenant t1 required.
func newCortex(t *testing.T) *modelBackend {
	return &modelBackend{t: t, prefix: "/prometheus", metrics: fixtureMetrics(), tenant: "t1"}
}

// newMimirWithoutAPI is a Grafana Mimir whose tenant has the default: no
// cardinality API.
func newMimirWithoutAPI(t *testing.T) *modelBackend {
	b := newMimir(t)
	b.cardinality = false
	return b
}

func TestStream_NoRanking(t *testing.T) {
	cannotRank := "name the metrics with --metric, or pass --limit 0 to analyse every metric it lists (at most 10000), " +
		"at one series request per metric name"
	cortexReason := "the backend has no TSDB status, so it cannot rank metrics by size"
	tests := []struct {
		name        string
		backend     func(*testing.T) *modelBackend
		limit       int
		metrics     []string
		wantBackend string
		wantErr     []string
		wantWarning string
		wantMetrics []string
	}{
		{name: "Cortex, a limit", backend: newCortex, limit: 20,
			wantErr: []string{cortexReason + " (TSDB status: GET /prometheus/api/v1/status/tsdb: HTTP 404 Not Found): " + cannotRank}},
		{name: "Cortex, every metric", backend: newCortex, limit: 0,
			wantMetrics: []string{"big_total", "http_requests_total", "up"}},
		{name: "Cortex, named metrics", backend: newCortex, limit: 20, metrics: []string{"up", "big_total"},
			wantWarning: cortexReason + ", analysing the named metrics with the series API: TSDB status: GET /prometheus/api/v1/status/tsdb: HTTP 404 Not Found",
			wantMetrics: []string{"big_total", "up"}},
		{name: "Mimir without the cardinality API, a limit", backend: newMimirWithoutAPI, limit: 5, wantBackend: BackendMimir,
			wantErr: []string{mimirDisabled + " (GET /prometheus/api/v1/cardinality/label_values: HTTP 400: cardinality analysis is disabled for the tenant): " +
				cannotRank, "cardinality_analysis_enabled"}},
		{name: "Mimir without the cardinality API, every metric", backend: newMimirWithoutAPI, limit: 0, wantBackend: BackendMimir,
			wantMetrics: []string{"big_total", "http_requests_total", "up"}},
		{name: "Mimir without the cardinality API, named metrics", backend: newMimirWithoutAPI, metrics: []string{"up"}, wantBackend: BackendMimir,
			wantWarning: mimirDisabled + ", analysing the named metrics with the series API: " +
				"GET /prometheus/api/v1/cardinality/label_values: HTTP 400: cardinality analysis is disabled for the tenant",
			wantMetrics: []string{"up"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := serve(t, tt.backend(t), nil)

			// Act
			stats, sink, err := streamModel(t, f, "/prometheus", both(withTenant("t1"), func(o *Options) {
				o.Limit = tt.limit
				o.Metrics = tt.metrics
			}))

			// Assert
			if stats.Backend != tt.wantBackend {
				t.Errorf("backend = %q; want %q", stats.Backend, tt.wantBackend)
			}
			if tt.wantErr != nil {
				for _, want := range tt.wantErr {
					if err == nil || !strings.Contains(err.Error(), want) {
						t.Errorf("err = %v; want it to contain %q", err, want)
					}
				}
				if sink.calls != 0 {
					t.Errorf("%d sink calls; want none", sink.calls)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var want []string
			if tt.wantWarning != "" {
				want = []string{tt.wantWarning}
			}
			if !slices.Equal(stats.Warnings, want) {
				t.Errorf("warnings = %q\nwant       %q", stats.Warnings, want)
			}
			var got []string
			for _, e := range sink.ends {
				if e.Truncated || e.Reported != 0 {
					t.Errorf("end %+v; want complete, without a listed count", e)
				}
				got = append(got, e.Metric)
			}
			slices.Sort(got)
			if !slices.Equal(got, tt.wantMetrics) || len(sink.series) == 0 {
				t.Errorf("metrics = %q with %d series; want %q", got, len(sink.series), tt.wantMetrics)
			}
		})
	}
}

func TestStream_NoRankingScanRequests(t *testing.T) {
	// Arrange
	f := serve(t, newCortex(t), nil)

	// Act
	_, _, err := streamModel(t, f, "/prometheus", both(withTenant("t1"), func(o *Options) { o.Concurrency = 1 }))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	wantKeys := []string{"buildinfo", "tsdb", "values __name__", "metadata", "series big_total", "series http_requests_total", "series up"}
	if got := f.keys(); !slices.Equal(got, wantKeys) {
		t.Errorf("calls = %q; want %q", got, wantKeys)
	}
	names := f.requests()[2]
	want := "end=" + endUnix + "&limit=10001&partial_response=false&start=" + startUnix
	if names.Method != http.MethodGet || names.EscapedPath != "/prometheus/api/v1/label/__name__/values" || names.Query.Encode() != want {
		t.Errorf("names request = %s %s?%s; want GET ?%s", names.Method, names.EscapedPath, names.Query.Encode(), want)
	}
	for _, r := range f.requests() {
		if r.Header.Get("X-Scope-OrgID") != "t1" {
			t.Errorf("%s without the tenant header", r.key())
		}
	}
}

func TestDiscover_NamesList(t *testing.T) {
	lots := func(n int) map[string][]map[string]string {
		out := map[string][]map[string]string{}
		for i := range n {
			out["m"+strconv.Itoa(100000+i)] = numberedSets(1)
		}
		return out
	}
	cut := func(n int) string {
		return "only " + strconv.Itoa(n) + " of the metric names the backend lists were analysed, a subset not chosen by size"
	}
	tests := []struct {
		name    string
		metrics int
		clamp   int
		ignore  bool
		wantN   int
		want    []string
	}{
		{"one under the cap", maxNameList - 1, 0, false, maxNameList - 1, nil},
		{"exactly the cap is whole", maxNameList, 0, false, maxNameList, nil},
		{"one over the cap", maxNameList + 1, 0, false, maxNameList, []string{cut(maxNameList)}},
		{"far over the cap", maxNameList + 50, 0, false, maxNameList, []string{cut(maxNameList)}},
		{"a server ignoring the limit", maxNameList + 50, 0, true, maxNameList, []string{cut(maxNameList)}},
		{"clamped and cut", 50, 20, false, 20, []string{cut(20)}},
		{"clamped without a cut", 15, 20, false, 15, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := newCortex(t)
			b.metrics, b.clamp, b.ignoreLimit = lots(tt.metrics), tt.clamp, tt.ignore
			f := serve(t, b, nil)
			s := newTestSource(t, f.URL+"/prometheus", withTenant("t1"))

			// Act
			p, err := s.discover(context.Background(), window{"1", "2"})

			// Assert
			if err != nil || len(p.targets) != tt.wantN || !slices.Equal(p.stats.Warnings, tt.want) {
				t.Fatalf("discover = %d targets, warnings %q, %v; want %d, %q", len(p.targets), p.stats.Warnings, err, tt.wantN, tt.want)
			}
			if p.targets[0] != (target{name: "m100000"}) || !slices.IsSortedFunc(p.targets, func(a, b target) int { return strings.Compare(a.name, b.name) }) {
				t.Errorf("targets start at %+v; want every name in name order, without a count", p.targets[0])
			}
		})
	}
}

func TestDiscover_NamesListWarningsAreKept(t *testing.T) {
	// Arrange
	b := newCortex(t)
	b.note = "partial result: store \x1b[31mb\x1b[0m unavailable"
	f := serve(t, b, nil)

	// Act
	p, err := newTestSource(t, f.URL+"/prometheus", withTenant("t1")).discover(context.Background(), window{"1", "2"})

	// Assert
	want := []string{"metric names: partial result: store  [31mb [0m unavailable"}
	if err != nil || !slices.Equal(p.stats.Warnings, want) {
		t.Fatalf("discover = %q, %v; want %q", p.stats.Warnings, err, want)
	}
}

func TestStream_NoRankingFailures(t *testing.T) {
	tenantHint := `HTTP 401: the backend needs a tenant: pass --header "X-Scope-OrgID: <tenant>"`
	tests := []struct {
		name    string
		tenant  bool
		metrics []string
		wrap    func(w http.ResponseWriter, req *request) bool
		wantErr string
	}{
		{name: "no tenant, every metric", wantErr: "metric names: GET /prometheus/api/v1/label/__name__/values: " + tenantHint},
		{name: "no tenant, named metrics", metrics: []string{"up"}, wantErr: `metric "up": POST /prometheus/api/v1/series: ` + tenantHint},
		{name: "names list failing", tenant: true, wrap: failing(http.StatusServiceUnavailable, "values __name__"),
			wantErr: "metric names: GET /prometheus/api/v1/label/__name__/values: HTTP 503 Service Unavailable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := serve(t, newCortex(t), tt.wrap)
			mod := func(o *Options) { o.Metrics = tt.metrics }
			if tt.tenant {
				mod = both(withTenant("t1"), mod)
			}

			// Act
			_, sink, err := streamModel(t, f, "/prometheus", mod)

			// Assert
			if err == nil || err.Error() != tt.wantErr {
				t.Fatalf("err = %v\nwant  %s", err, tt.wantErr)
			}
			if len(sink.series) != 0 || len(sink.summaries) != 0 {
				t.Errorf("sink = %q; want nothing delivered", sink.log)
			}
		})
	}
}

func TestStream_NoRankingOutcomes(t *testing.T) {
	// Arrange: one metric's series call fails; it has no listed count, so it
	// is only a warning.
	f := serve(t, newCortex(t), failing(http.StatusServiceUnavailable, "series big_total"))

	// Act
	stats, sink, err := streamModel(t, f, "/prometheus", withTenant("t1"))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	want := []string{`metric "big_total": POST /prometheus/api/v1/series: HTTP 503 Service Unavailable`}
	if !slices.Equal(stats.Warnings, want) {
		t.Errorf("warnings = %q; want %q", stats.Warnings, want)
	}
	wantEnds := []source.MetricEnd{{Metric: "http_requests_total"}, {Metric: "up"}}
	ends := slices.Clone(sink.ends)
	slices.SortFunc(ends, func(a, b source.MetricEnd) int { return strings.Compare(a.Metric, b.Metric) })
	if !slices.Equal(ends, wantEnds) {
		t.Errorf("ends = %+v; want %+v", ends, wantEnds)
	}
}
