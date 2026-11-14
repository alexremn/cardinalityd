package promapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alexremn/cardinalityd/internal/source"
)

// Response bodies captured from prom/prometheus:v3.16.0 and
// victoriametrics/victoria-metrics:v1.156.0 (promBuildInfo is trimmed).
const (
	promBuildInfo       = `{"status":"success","data":{"version":"3.16.0","revision":"0","branch":"HEAD"}}`
	promTSDB            = `{"status":"success","data":{"headStats":{"numSeries":579,"numLabelPairs":473,"chunkCount":579,"minTime":1794619485997,"maxTime":1794619485997},"seriesCountByMetricName":[{"name":"prometheus_http_requests_total","value":65},{"name":"prometheus_http_response_size_bytes_bucket","value":27}],"labelValueCountByLabelName":[{"name":"__name__","value":296}],"memoryInBytesByLabelName":[{"name":"__name__","value":27936}],"seriesCountByLabelValuePair":[{"name":"job=prometheus","value":579}]}}`
	promSeriesTruncated = `{"status":"success","data":[{"__name__":"prometheus_http_requests_total","app":"prometheus","code":"200","handler":"/","instance":"localhost:9090","job":"prometheus"}],"warnings":["results truncated due to limit"]}`
	promLimitError      = `{"status":"error","errorType":"bad_data","error":"limit must not exceed 10000"}`
	promNotFound        = "404 page not found\n"

	vmBuildInfo       = `{"status":"success","data":{"version":"2.24.0"}}`
	vmTSDBGlobal      = `{"status":"success","data":{"totalSeries":40003,"totalLabelValuePairs":160009,"seriesCountByMetricName":[{"name":"probe_big_total","value":40000,"requestsCount":0,"lastRequestTimestamp":0},{"name":"probe_small","value":3,"requestsCount":0,"lastRequestTimestamp":0}],"seriesCountByLabelName":[{"name":"__name__","value":40003},{"name":"code","value":40000}],"seriesCountByFocusLabelValue":[],"seriesCountByLabelValuePair":[{"name":"__name__=probe_big_total","value":40000},{"name":"code=200","value":8000}],"labelValueCountByLabelName":[{"name":"path","value":40000},{"name":"user_id","value":40000}]}}`
	vmTSDBMetric      = `{"status":"success","data":{"totalSeries":40000,"totalLabelValuePairs":160000,"seriesCountByMetricName":[{"name":"probe_big_total","value":40000,"requestsCount":0,"lastRequestTimestamp":0}],"seriesCountByLabelName":[{"name":"__name__","value":40000},{"name":"code","value":40000},{"name":"path","value":40000}],"seriesCountByFocusLabelValue":[],"seriesCountByLabelValuePair":[{"name":"__name__=probe_big_total","value":40000},{"name":"code=200","value":8000}],"labelValueCountByLabelName":[{"name":"path","value":40000},{"name":"user_id","value":40000},{"name":"code","value":5}]}}`
	vmFocusCodeValues = `[{"name":"200","value":8000},{"name":"201","value":8000},{"name":"202","value":8000}]`
	vmLabelValues     = `{"status":"success","data":["u001887","u009379","u012312"]}`
	vmSeriesTooMany   = `{"status":"error","errorType":"422","error":"cannot fetch time series … the number of matching timeseries exceeds 30000; …"}`
)

// fixedNow is the clock of every test source; the series window derived
// from it with the default lookback is [startUnix, endUnix].
var fixedNow = time.Unix(1794619485, 0)

const (
	startUnix = "1794619185"
	endUnix   = "1794619485"
)

// vmFocus is the per-metric TSDB status with a focusLabel result.
func vmFocus(values string) string {
	return strings.Replace(vmTSDBMetric, `"seriesCountByFocusLabelValue":[]`,
		`"seriesCountByFocusLabelValue":`+values, 1)
}

// request is what the fake server saw.
type request struct {
	Method      string
	Route       string // unescaped path below the base URL's prefix
	EscapedPath string // full path as sent
	Query       url.Values
	Form        url.Values
	Header      http.Header
}

// key names the API call a request makes, independent of its exact URL.
func (r *request) key() string {
	switch {
	case r.Route == "/api/v1/status/buildinfo":
		return "buildinfo"
	case r.Route == "/api/v1/metadata":
		return "metadata"
	case r.Route == "/api/v1/status/tsdb":
		k := "tsdb"
		if m := r.Query.Get("match[]"); m != "" {
			k += " " + metricOf(m)
		}
		if f := r.Query.Get("focusLabel"); f != "" {
			k += " focus=" + f
		}
		return k
	case r.Route == "/api/v1/series":
		return "series " + metricOf(r.Form.Get("match[]"))
	case r.Route == "/api/v1/cardinality/label_names":
		return "card names " + metricOf(r.Query.Get("selector"))
	case r.Route == "/api/v1/cardinality/label_values":
		k := "card values"
		if sel := r.Query.Get("selector"); sel != "" {
			k += " " + metricOf(sel)
		}
		return k + " " + strings.Join(r.Query["label_names[]"], ",")
	case strings.HasPrefix(r.Route, "/api/v1/label/") && strings.HasSuffix(r.Route, "/values"):
		return "values " + strings.TrimSuffix(strings.TrimPrefix(r.Route, "/api/v1/label/"), "/values")
	}
	return r.Method + " " + r.Route
}

// metricOf extracts the metric name from a {__name__="..."} selector.
func metricOf(sel string) string {
	inner, okPrefix := strings.CutPrefix(sel, "{__name__=")
	inner, okSuffix := strings.CutSuffix(inner, "}")
	name, err := strconv.Unquote(inner)
	if !okPrefix || !okSuffix || err != nil {
		return "<bad selector " + sel + ">"
	}
	return name
}

type handlerFunc func(w http.ResponseWriter, r *http.Request, req *request)

type fakeServer struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []request
}

func newFake(t *testing.T, prefix string, handle handlerFunc) *fakeServer {
	t.Helper()
	f := &fakeServer{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(body))
		req := request{
			Method:      r.Method,
			Route:       strings.TrimPrefix(r.URL.Path, prefix),
			EscapedPath: r.URL.EscapedPath(),
			Query:       r.URL.Query(),
			Form:        form,
			Header:      r.Header.Clone(),
		}
		f.mu.Lock()
		f.reqs = append(f.reqs, req)
		f.mu.Unlock()
		handle(w, r, &req)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeServer) requests() []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reqs)
}

// keys lists the call key of every request in arrival order.
func (f *fakeServer) keys() []string {
	reqs := f.requests()
	out := make([]string, len(reqs))
	for i := range reqs {
		out[i] = reqs[i].key()
	}
	return out
}

type reply struct {
	status int
	body   string
}

func ok(body string) reply { return reply{http.StatusOK, body} }

// replay answers each request with the reply registered under its key and
// with Prometheus' plain-text 404 for anything else.
func replay(replies map[string]reply) handlerFunc {
	return func(w http.ResponseWriter, _ *http.Request, req *request) {
		rep, found := replies[req.key()]
		if !found {
			rep = reply{http.StatusNotFound, promNotFound}
		}
		w.WriteHeader(rep.status)
		_, _ = io.WriteString(w, rep.body)
	}
}

// seriesBody renders a successful series response holding the label sets.
func seriesBody(sets ...map[string]string) string {
	if sets == nil {
		sets = []map[string]string{}
	}
	b, err := json.Marshal(map[string]any{"status": "success", "data": sets})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// numbered returns n label sets of metric, each with a distinct id label.
func numbered(metric string, n int) []map[string]string {
	out := make([]map[string]string, n)
	for i := range out {
		out[i] = map[string]string{"__name__": metric, "id": strconv.Itoa(i)}
	}
	return out
}

func newTestSource(t *testing.T, base string, mod func(*Options)) *Source {
	t.Helper()
	opts := Options{
		BaseURL: base,
		HTTPClient: &http.Client{
			Timeout:   10 * time.Second,
			Transport: &http.Transport{DisableKeepAlives: true},
		},
		Now: func() time.Time { return fixedNow },
	}
	if mod != nil {
		mod(&opts)
	}
	s, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s
}

// recSink records every call. It has no lock on purpose: calls from more
// than one goroutine are a data race that -race reports, and calls from a
// goroutine other than the one that created it are counted in foreign.
type recSink struct {
	gid       uint64
	foreign   int
	calls     int
	log       []string
	series    []source.Series
	ends      []source.MetricEnd
	summaries []source.MetricSummary
	failAt    int // the 1-based call that returns err; 0 means never
	err       error
	onCall    func(call int)
}

func newSink() *recSink { return &recSink{gid: goid()} }

func (s *recSink) record(entry string) error {
	if goid() != s.gid {
		s.foreign++
	}
	s.calls++
	s.log = append(s.log, entry)
	if s.onCall != nil {
		s.onCall(s.calls)
	}
	if s.failAt > 0 && s.calls >= s.failAt {
		return s.err
	}
	return nil
}

func (s *recSink) Series(ser source.Series) error {
	ser.Labels = slices.Clone(ser.Labels)
	s.series = append(s.series, ser)
	return s.record("series " + ser.Metric)
}

func (s *recSink) EndMetric(e source.MetricEnd) error {
	s.ends = append(s.ends, e)
	return s.record("end " + e.Metric)
}

func (s *recSink) Summary(m source.MetricSummary) error {
	s.summaries = append(s.summaries, m)
	return s.record("summary " + m.Metric)
}

// goid returns the current goroutine's id from its stack header.
func goid() uint64 {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	fields := strings.Fields(string(buf[:n]))
	id, _ := strconv.ParseUint(fields[1], 10, 64)
	return id
}

// waitGoroutines fails the test unless the goroutine count drops back to
// before; server and transport goroutines wind down asynchronously.
func waitGoroutines(t *testing.T, before int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before {
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<16)
			n := runtime.Stack(buf, true)
			t.Fatalf("goroutine leak: %d before, %d after\n%s", before, runtime.NumGoroutine(), buf[:n])
		}
		time.Sleep(10 * time.Millisecond)
	}
}
