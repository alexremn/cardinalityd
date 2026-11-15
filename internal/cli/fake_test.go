package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
	"github.com/alexremn/cardinalityd/internal/source/scrape"
)

// collector keeps a private copy of every series a source delivers.
type collector struct{ series []source.Series }

func (c *collector) Series(s source.Series) error {
	c.series = append(c.series, source.Series{Metric: s.Metric, Labels: slices.Clone(s.Labels)})
	return nil
}
func (*collector) EndMetric(source.MetricEnd) error   { return nil }
func (*collector) Summary(source.MetricSummary) error { return nil }

// parseExposition turns exposition text into series with the scrape source,
// so the fake backends serve exactly what a scrape of the same text yields.
func parseExposition(t *testing.T, text string) []source.Series {
	t.Helper()
	path := filepath.Join(t.TempDir(), "metrics.prom")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	src, err := scrape.New(scrape.Options{Target: path})
	if err != nil {
		t.Fatal(err)
	}
	var c collector
	if _, err := src.Stream(context.Background(), &c); err != nil {
		t.Fatal(err)
	}
	return c.series
}

// fakeBackend serves a fixed set of series through a Prometheus-compatible
// API and records what it was asked.
type fakeBackend struct {
	t        *testing.T
	byMetric map[string][]source.Series
	total    int

	mu       sync.Mutex
	requests []*http.Request
	// ignoreSeriesLimit makes /api/v1/series return everything, like a
	// server that does not implement limit.
	ignoreSeriesLimit bool
	// failSeriesFor names a metric whose series query fails; emptySeriesFor
	// one that is listed but has no series in the queried window.
	failSeriesFor  string
	emptySeriesFor string
	// families is what /api/v1/metadata lists, family name to type; nil
	// answers 404, like a backend without the endpoint.
	families map[string]string
	// oneSided is a label VictoriaMetrics' per-metric status lists with its
	// series but not with its distinct values.
	oneSided string
}

// declaredTypes reads the TYPE lines of a text exposition, which is what a
// backend that scraped it lists as metadata.
func declaredTypes(text string) map[string]string {
	out := map[string]string{}
	for line := range strings.SplitSeq(text, "\n") {
		if f := strings.Fields(line); len(f) == 4 && f[0] == "#" && f[1] == "TYPE" {
			out[f[2]] = f[3]
		}
	}
	return out
}

func (f *fakeBackend) metadata(w http.ResponseWriter, r *http.Request) {
	f.record(r)
	if q := r.URL.Query(); q.Get("limit") == "" || q.Has("limit_per_metric") {
		f.t.Errorf("metadata query must be bounded by limit alone: %s", r.URL.RawQuery)
	}
	if f.families == nil {
		http.NotFound(w, r)
		return
	}
	data := make(map[string][]map[string]string, len(f.families))
	for family, typ := range f.families {
		data[family] = []map[string]string{{"type": typ, "unit": "", "help": ""}}
	}
	writeJSON(w, http.StatusOK, success(data))
}

func newFakeBackend(t *testing.T, series []source.Series) *fakeBackend {
	t.Helper()
	f := &fakeBackend{t: t, byMetric: map[string][]source.Series{}, total: len(series)}
	for _, s := range series {
		f.byMetric[s.Metric] = append(f.byMetric[s.Metric], s)
	}
	return f
}

func (f *fakeBackend) record(r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Clone(context.Background()))
}

// seen returns the recorded requests whose path ends in suffix.
func (f *fakeBackend) seen(suffix string) []*http.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*http.Request
	for _, r := range f.requests {
		if strings.HasSuffix(r.URL.Path, suffix) {
			out = append(out, r)
		}
	}
	return out
}

type nameValue struct {
	Name  string `json:"name"`
	Value int    `json:"value"`
}

func top(counts map[string]int, n int) []nameValue {
	out := make([]nameValue, 0, len(counts))
	for name, value := range counts {
		out = append(out, nameValue{Name: name, Value: value})
	}
	slices.SortFunc(out, func(a, b nameValue) int {
		return cmp.Or(cmp.Compare(b.Value, a.Value), cmp.Compare(a.Name, b.Name))
	})
	if n > 0 && len(out) > n {
		out = out[:n]
	}
	return out
}

func (f *fakeBackend) metricCounts() map[string]int {
	counts := make(map[string]int, len(f.byMetric))
	for name, series := range f.byMetric {
		counts[name] = len(series)
	}
	return counts
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func success(data any) map[string]any { return map[string]any{"status": "success", "data": data} }

// matchedMetric extracts the metric name from match[]={__name__="<name>"},
// the only selector shape the tool is allowed to send.
func (f *fakeBackend) matchedMetric(r *http.Request) (string, bool) {
	selectors := r.Form["match[]"]
	if len(selectors) != 1 {
		f.t.Errorf("%s %s: want exactly one match[], got %q", r.Method, r.URL.Path, selectors)
		return "", false
	}
	inner, ok := strings.CutPrefix(selectors[0], `{__name__=`)
	inner, ok2 := strings.CutSuffix(inner, `}`)
	name, err := strconv.Unquote(inner)
	if !ok || !ok2 || err != nil {
		f.t.Errorf("%s %s: selector %q is not a metric-name equality matcher", r.Method, r.URL.Path, selectors[0])
		return "", false
	}
	return name, true
}

// prometheus serves the endpoints of a plain Prometheus server.
func (f *fakeBackend) prometheus() *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/status/buildinfo", func(w http.ResponseWriter, r *http.Request) {
		f.record(r)
		writeJSON(w, http.StatusOK, success(map[string]string{"version": "3.16.0"}))
	})
	mux.HandleFunc("GET /api/v1/metadata", f.metadata)
	mux.HandleFunc("GET /api/v1/status/tsdb", func(w http.ResponseWriter, r *http.Request) {
		f.record(r)
		limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
		if err != nil || limit < 1 || limit > 10000 {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"status": "error", "errorType": "bad_data", "error": "limit must not exceed 10000",
			})
			return
		}
		writeJSON(w, http.StatusOK, success(map[string]any{
			"headStats":               map[string]int{"numSeries": f.total},
			"seriesCountByMetricName": top(f.metricCounts(), limit),
		}))
	})
	mux.HandleFunc("POST /api/v1/series", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			f.t.Errorf("series: %v", err)
		}
		f.record(r)
		metric, ok := f.matchedMetric(r)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]string{"status": "error", "errorType": "bad_data", "error": "bad selector"})
			return
		}
		for _, param := range []string{"start", "end", "limit"} {
			if r.Form.Get(param) == "" {
				f.t.Errorf("series query for %q lacks %s: every query must be bounded", metric, param)
			}
		}
		if metric == f.failSeriesFor {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"status": "error", "errorType": "timeout", "error": "query timed out in expression evaluation",
			})
			return
		}
		series := f.byMetric[metric]
		if metric == f.emptySeriesFor {
			series = nil
		}
		response := map[string]any{"status": "success"}
		if limit, _ := strconv.Atoi(r.Form.Get("limit")); !f.ignoreSeriesLimit && limit > 0 && len(series) > limit {
			series = series[:limit]
			response["warnings"] = []string{"results truncated due to limit"}
		}
		data := make([]map[string]string, 0, len(series))
		for _, s := range series {
			labels := map[string]string{"__name__": s.Metric}
			for _, l := range s.Labels {
				labels[l.Name] = l.Value
			}
			data = append(data, labels)
		}
		response["data"] = data
		writeJSON(w, http.StatusOK, response)
	})
	server := httptest.NewServer(mux)
	f.t.Cleanup(server.Close)
	return server
}

// victoriaMetrics serves the endpoints of a VictoriaMetrics server, including
// its refusal to list the series of a large metric.
func (f *fakeBackend) victoriaMetrics() *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/status/buildinfo", func(w http.ResponseWriter, r *http.Request) {
		f.record(r)
		writeJSON(w, http.StatusOK, success(map[string]string{"version": "2.24.0"}))
	})
	mux.HandleFunc("GET /api/v1/metadata", f.metadata)
	mux.HandleFunc("GET /api/v1/status/tsdb", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			f.t.Errorf("tsdb: %v", err)
		}
		f.record(r)
		topN, err := strconv.Atoi(r.Form.Get("topN"))
		if err != nil || topN < 1 {
			topN = 10
		}
		if len(r.Form["match[]"]) == 0 {
			writeJSON(w, http.StatusOK, success(map[string]any{
				"totalSeries":             f.total,
				"seriesCountByMetricName": top(f.metricCounts(), topN),
			}))
			return
		}
		metric, ok := f.matchedMetric(r)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]string{"status": "error", "errorType": "400", "error": "bad selector"})
			return
		}
		writeJSON(w, http.StatusOK, success(f.metricStatus(metric, r.Form.Get("focusLabel"), topN)))
	})
	mux.HandleFunc("GET /api/v1/label/{label}/values", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			f.t.Errorf("label values: %v", err)
		}
		f.record(r)
		metric, ok := f.matchedMetric(r)
		limit, err := strconv.Atoi(r.Form.Get("limit"))
		if !ok || err != nil || limit < 1 {
			f.t.Errorf("label values query must carry a matcher and a limit: %s", r.URL.RawQuery)
			writeJSON(w, http.StatusBadRequest, map[string]string{"status": "error", "errorType": "400", "error": "unbounded"})
			return
		}
		values := []string{}
		for value := range f.valueCounts(metric, r.PathValue("label")) {
			values = append(values, value)
		}
		slices.Sort(values)
		if len(values) > limit {
			values = values[:limit]
		}
		writeJSON(w, http.StatusOK, success(values))
	})
	mux.HandleFunc("/api/v1/series", func(w http.ResponseWriter, r *http.Request) {
		f.record(r)
		f.t.Error("/api/v1/series must not be called on VictoriaMetrics: it fails for every large metric")
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"status": "error", "errorType": "422", "error": "the number of matching timeseries exceeds 30000",
		})
	})
	server := httptest.NewServer(mux)
	f.t.Cleanup(server.Close)
	return server
}

func (f *fakeBackend) valueCounts(metric, label string) map[string]int {
	counts := map[string]int{}
	for _, s := range f.byMetric[metric] {
		for _, l := range s.Labels {
			if l.Name == label {
				counts[l.Value]++
			}
		}
	}
	return counts
}

func (f *fakeBackend) metricStatus(metric, focusLabel string, topN int) map[string]any {
	series := f.byMetric[metric]
	carrying := map[string]int{"__name__": len(series)}
	distinct := map[string]map[string]struct{}{"__name__": {metric: {}}}
	for _, s := range series {
		for _, l := range s.Labels {
			carrying[l.Name]++
			if distinct[l.Name] == nil {
				distinct[l.Name] = map[string]struct{}{}
			}
			distinct[l.Name][l.Value] = struct{}{}
		}
	}
	distinctCounts := make(map[string]int, len(distinct))
	for label, values := range distinct {
		if label != f.oneSided {
			distinctCounts[label] = len(values)
		}
	}
	focus := []nameValue{}
	if focusLabel != "" {
		focus = top(f.valueCounts(metric, focusLabel), topN)
	}
	return map[string]any{
		"totalSeries":                  len(series),
		"seriesCountByMetricName":      []nameValue{{Name: metric, Value: len(series)}},
		"seriesCountByLabelName":       top(carrying, topN),
		"labelValueCountByLabelName":   top(distinctCounts, topN),
		"seriesCountByFocusLabelValue": focus,
	}
}
