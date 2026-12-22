package promapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/alexremn/cardinalityd/internal/source"
)

func TestStream_OneMetricFailing(t *testing.T) {
	// Arrange
	f := newFake(t, "", replay(map[string]reply{
		"buildinfo": ok(promBuildInfo),
		"tsdb":      ok(promTSDB),
		"series a":  ok(seriesBody(numbered("a", 2)...)),
		"series b":  {http.StatusUnprocessableEntity, vmSeriesTooMany},
		"series c":  ok(`{"status":"success","data":[{"__name__":"c","id":"0"},{"__name__":"c","id":`),
		"series d":  ok(seriesBody()),
	}))
	s := newTestSource(t, f.URL, func(o *Options) { o.Metrics = []string{"a", "b", "c", "d"}; o.Concurrency = 1 })
	sink := newSink()

	// Act
	stats, err := s.Stream(context.Background(), sink)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	wantLog := []string{"series a", "series a", "end a", "series c", "end c", "end d"}
	if !slices.Equal(sink.log, wantLog) {
		t.Errorf("sink calls = %q; want %q", sink.log, wantLog)
	}
	wantEnds := []source.MetricEnd{{Metric: "a"}, {Metric: "c", Truncated: true}, {Metric: "d"}}
	if !slices.Equal(sink.ends, wantEnds) {
		t.Errorf("ends = %+v; want %+v", sink.ends, wantEnds)
	}
	if len(stats.Warnings) != 2 ||
		!strings.HasPrefix(stats.Warnings[0], `metric "b": POST /api/v1/series: HTTP 422: 422: cannot fetch time series`) ||
		!strings.HasPrefix(stats.Warnings[1], `metric "c": decode series response: series 1: `) {
		t.Errorf("warnings = %q", stats.Warnings)
	}
}

func TestStream_AllMetricsFailing(t *testing.T) {
	// Arrange
	f := newFake(t, "", replay(map[string]reply{"buildinfo": ok(promBuildInfo), "tsdb": ok(promTSDB)}))
	s := newTestSource(t, f.URL, func(o *Options) { o.Metrics = []string{"x", "y", "z"} })

	// Act
	stats, err := s.Stream(context.Background(), newSink())

	// Assert
	if err == nil || !strings.HasPrefix(err.Error(), `metric "x": POST /api/v1/series: HTTP 404 Not Found`) {
		t.Fatalf("err = %v; want the first metric's error", err)
	}
	if !slices.IsSorted(stats.Warnings) || len(stats.Warnings) != 3 {
		t.Errorf("warnings = %q; want three, sorted", stats.Warnings)
	}
}

func TestStream_TSDBStatusFailing(t *testing.T) {
	tests := []struct {
		name    string
		tsdb    reply
		metrics []string
		wantErr string
		wantMsg string
	}{
		{"api error without metrics", ok(`{"status":"error","errorType":"bad_data","error":"nope"}`), nil,
			"metrics must be named explicitly", ""},
		{"500 without metrics", reply{http.StatusInternalServerError, "oops"}, nil,
			"TSDB status unavailable, so the metrics must be named explicitly: TSDB status: GET /api/v1/status/tsdb: HTTP 500 Internal Server Error", ""},
		{"undecodable with metrics", ok(`{"status":"success","data":`), []string{"up"}, "",
			"TSDB status unavailable"},
		{"400 with metrics", reply{http.StatusBadRequest, promLimitError}, []string{"up"}, "",
			"HTTP 400: bad_data: limit must not exceed 10000"},
		{"404 with metrics", reply{http.StatusNotFound, promNotFound}, []string{"up"}, "",
			"the backend has no TSDB status, so it cannot rank metrics by size, analysing the named metrics with the series API: " +
				"TSDB status: GET /api/v1/status/tsdb: HTTP 404 Not Found"},
		{"warnings with metrics", ok(`{"status":"success","data":{"headStats":{"numSeries":0}},"warnings":["store down"]}`), []string{"up"}, "",
			"TSDB status unavailable, analysing the named metrics with the series API: TSDB status: the response has 1 warnings, so its numbers are not used; the first: store down"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFake(t, "", replay(map[string]reply{
				"buildinfo": ok(promBuildInfo),
				"tsdb":      tt.tsdb,
				"series up": ok(seriesBody(map[string]string{"__name__": "up", "job": "p"})),
			}))
			sink := newSink()

			// Act
			stats, err := newTestSource(t, f.URL, func(o *Options) { o.Metrics = tt.metrics }).Stream(context.Background(), sink)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v; want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if stats.Backend != "" || len(stats.Warnings) != 1 || !strings.Contains(stats.Warnings[0], tt.wantMsg) {
				t.Errorf("stats = %+v; want backend \"\" and a warning containing %q", stats, tt.wantMsg)
			}
			if !slices.Equal(sink.log, []string{"series up", "end up"}) {
				t.Errorf("sink calls = %q; want the series strategy", sink.log)
			}
		})
	}
}

func TestStream_HostileErrorTextIsSanitised(t *testing.T) {
	// Arrange
	hostile := strings.Repeat("\x1b]0;pwned\x07\r\n\x00", 1000)
	body := fmt.Sprintf(`{"status":"error","errorType":%s,"error":%s}`, jsonString(hostile), jsonString(hostile))
	f := newFake(t, "", replay(map[string]reply{
		"buildinfo": ok(promBuildInfo),
		"tsdb":      ok(promTSDB),
		"series a":  {http.StatusInternalServerError, body},
		"series b":  ok(`{"status":"success","data":[],"warnings":[` + jsonString(hostile) + `]}`),
	}))
	s := newTestSource(t, f.URL, func(o *Options) { o.Metrics = []string{"a\nb", "a", "b"} })

	// Act
	stats, _ := s.Stream(context.Background(), newSink())

	// Assert
	if len(stats.Warnings) != 3 {
		t.Fatalf("warnings = %q", stats.Warnings)
	}
	for _, w := range stats.Warnings {
		if strings.IndexFunc(w, unicode.IsControl) >= 0 {
			t.Errorf("warning contains control characters: %q", w)
		}
		if len(w) > 2*maxServerText+200 {
			t.Errorf("warning is %d bytes; server text must be cut to %d", len(w), maxServerText)
		}
	}
}

func TestStream_MetricNamesNeedingEscaping(t *testing.T) {
	// Arrange
	names := []string{`a"b\c`, "métrique_ü", "a\nb"}
	f := newFake(t, "", func(w http.ResponseWriter, _ *http.Request, req *request) {
		switch req.Route {
		case "/api/v1/status/tsdb":
			_, _ = w.Write([]byte(promTSDB))
		case "/api/v1/series":
			m := metricOf(req.Form.Get("match[]"))
			_, _ = w.Write([]byte(seriesBody(map[string]string{"__name__": m, "k": "v"})))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	sink := newSink()

	// Act
	_, err := newTestSource(t, f.URL, func(o *Options) { o.Metrics = names; o.Concurrency = 1 }).Stream(context.Background(), sink)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(sink.series))
	for _, ser := range sink.series {
		got = append(got, ser.Metric)
	}
	if !slices.Equal(got, names) {
		t.Errorf("series metrics = %q; want %q", got, names)
	}
	wantSel := []string{`{__name__="a\"b\\c"}`, `{__name__="métrique_ü"}`, `{__name__="a\nb"}`}
	var sels []string
	for _, r := range f.requests() {
		if r.Route == "/api/v1/series" {
			sels = append(sels, r.Form.Get("match[]"))
		}
	}
	if !slices.Equal(sels, wantSel) {
		t.Errorf("selectors = %q; want %q", sels, wantSel)
	}
}

func TestStream_SinkErrorReturnedUnchanged(t *testing.T) {
	for _, call := range []int{1, 2, 3} {
		t.Run(fmt.Sprintf("call %d", call), func(t *testing.T) {
			// Arrange: calls are series, end a, series b.
			errSink := errors.New("sink full")
			f := newFake(t, "", replay(map[string]reply{
				"tsdb":     ok(promTSDB),
				"series a": ok(seriesBody(numbered("a", 1)...)),
				"series b": ok(seriesBody(numbered("b", 1)...)),
			}))
			sink := newSink()
			sink.failAt, sink.err = call, errSink

			// Act
			_, err := newTestSource(t, f.URL, func(o *Options) { o.Metrics = []string{"a", "b"}; o.Concurrency = 1 }).
				Stream(context.Background(), sink)

			// Assert
			if !errors.Is(err, errSink) || sink.calls != call {
				t.Fatalf("err = %v after %d calls; want the sink error after %d", err, sink.calls, call)
			}
		})
	}
}

func TestStream_SummarySinkError(t *testing.T) {
	errSink := errors.New("sink full")
	f := newFake(t, "", replay(vmReplies()))
	sink := newSink()
	sink.failAt, sink.err = 1, errSink

	_, err := newTestSource(t, f.URL, func(o *Options) { o.Limit = 1 }).Stream(context.Background(), sink)

	if !errors.Is(err, errSink) {
		t.Fatalf("err = %v; want the sink error", err)
	}
}

func TestStream_SummaryMetricFailing(t *testing.T) {
	// Arrange: a fails at its TSDB status, b at a focusLabel call, c works.
	tsdb := `{"status":"success","data":{"totalSeries":9,"seriesCountByMetricName":[{"name":"a","value":3},{"name":"b","value":3},{"name":"c","value":3}]}}`
	f := newFake(t, "", replay(map[string]reply{
		"buildinfo":      ok(vmBuildInfo),
		"tsdb":           ok(tsdb),
		"tsdb a":         {http.StatusServiceUnavailable, `{"status":"error","errorType":"unavailable","error":"busy"}`},
		"tsdb b":         ok(vmMetricTSDB("3", `[{"name":"k","value":3}]`, `[{"name":"k","value":1}]`)),
		"tsdb b focus=k": {http.StatusBadRequest, `{"status":"error","errorType":"bad_data","error":"no"}`},
		"tsdb c":         ok(vmMetricTSDB("3", `[{"name":"k","value":3}]`, `[{"name":"k","value":1}]`)),
		"tsdb c focus=k": ok(vmFocus(`[{"name":"v","value":3}]`)),
	}))
	sink := newSink()

	// Act
	stats, err := newTestSource(t, f.URL, nil).Stream(context.Background(), sink)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if len(sink.summaries) != 1 || sink.summaries[0].Metric != "c" {
		t.Errorf("summaries = %+v; want only c", sink.summaries)
	}
	ends := slices.Clone(sink.ends)
	slices.SortFunc(ends, func(x, y source.MetricEnd) int { return strings.Compare(x.Metric, y.Metric) })
	wantEnds := []source.MetricEnd{{Metric: "a", Truncated: true, Reported: 3}, {Metric: "b", Truncated: true, Reported: 3}}
	if !slices.Equal(ends, wantEnds) {
		t.Errorf("ends = %+v; want the failed metrics kept with their listed counts %+v", ends, wantEnds)
	}
	want := []string{
		`metric "a": TSDB status: GET /api/v1/status/tsdb: HTTP 503: unavailable: busy`,
		`metric "b": label "k": TSDB status: GET /api/v1/status/tsdb: HTTP 400: bad_data: no`,
	}
	if !slices.Equal(stats.Warnings, want) {
		t.Errorf("warnings = %q; want %q", stats.Warnings, want)
	}
}

func TestStream_ContextCancelledBeforeStart(t *testing.T) {
	f := promFake(t, "", nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := newTestSource(t, f.URL, func(o *Options) { o.Metrics = []string{"up"} }).Stream(ctx, newSink())

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v; want context.Canceled", err)
	}
}

// longStatus is a TSDB status for m with label k of n values of size bytes
// each, one series per value. Its name=value pairs, and with focus its focus
// list, hold the first listed of them, as the server cuts them at topN.
func longStatus(n, listed, size int, focus bool) string {
	long := strings.Repeat("x", size)
	values, pairs := make([]string, 0, listed), make([]string, 0, listed)
	for i := range listed {
		values = append(values, fmt.Sprintf(`{"name":"%s%03d","value":1}`, long, i))
		pairs = append(pairs, fmt.Sprintf(`{"name":"k=%s%03d","value":1}`, long, i))
	}
	focusList := "[]"
	if focus {
		focusList = "[" + strings.Join(values, ",") + "]"
	}
	return fmt.Sprintf(`{"status":"success","data":{"totalSeries":%d,`+
		`"seriesCountByLabelName":[{"name":"__name__","value":%[1]d},{"name":"k","value":%[1]d}],`+
		`"labelValueCountByLabelName":[{"name":"k","value":%[1]d}],"seriesCountByFocusLabelValue":%s,`+
		`"seriesCountByLabelValuePair":[%s]}}`, n, focusList, strings.Join(pairs, ","))
}

func TestStream_ValuesOfTheLongestVictoriaMetricsAcceptsAreReadWhole(t *testing.T) {
	// Arrange: 200 values of 4,090 bytes, about VictoriaMetrics' default
	// -maxLabelValueLen (4,096); its lists hold topN of them.
	const n, size = 200, 4090
	f := newFake(t, "", replay(vmSingle(map[string]reply{
		"tsdb m":         ok(longStatus(n, minSummaryTopN+1, size, false)),
		"tsdb m focus=k": ok(longStatus(n, minSummaryTopN, size, true)),
		"values k":       ok(`{"status":"success","data":[]}`),
	})))
	sink := newSink()

	// Act
	stats, err := newTestSource(t, f.URL, nil).Stream(context.Background(), sink)

	// Assert: m is complete, k has its top values.
	if err != nil {
		t.Fatal(err)
	}
	if len(stats.Warnings) != 0 || len(sink.summaries) != 1 || sink.summaries[0].Partial ||
		len(sink.summaries[0].Labels) != 1 || len(sink.summaries[0].Labels[0].Top) != minSummaryTopN {
		t.Fatalf("warnings %q, summaries %d; want m complete with %d top values of k", stats.Warnings, len(sink.summaries), minSummaryTopN)
	}
}

func TestStream_FocusValuesTooLongKeepTheMetric(t *testing.T) {
	// Arrange: the focusLabel answer for k holds values far longer than the
	// read limit allows for, as on a VictoriaMetrics whose -maxLabelValueLen
	// was raised for SQL text or URLs.
	long := strings.Repeat("x", 32<<10)
	values := make([]string, 0, 200)
	for i := range 200 {
		values = append(values, fmt.Sprintf(`{"name":"%s%d","value":1}`, long, i))
	}
	f := newFake(t, "", replay(vmSingle(map[string]reply{
		"tsdb m":         ok(vmMetricTSDB("200", `[{"name":"k","value":200}]`, `[{"name":"k","value":200}]`)),
		"tsdb m focus=k": ok(vmFocus("[" + strings.Join(values, ",") + "]")),
	})))
	sink := newSink()

	// Act
	stats, err := newTestSource(t, f.URL, nil).Stream(context.Background(), sink)

	// Assert: m is reported, incomplete, with k counted but without values.
	if err != nil {
		t.Fatal(err)
	}
	want := []source.MetricSummary{{Metric: "m", Series: 200, Labels: []source.LabelSummary{
		{Name: "k", Series: 200, Distinct: 200},
	}, Partial: true}}
	if !reflect.DeepEqual(sink.summaries, want) {
		t.Errorf("summaries = %+v; want %+v", sink.summaries, want)
	}
	if len(stats.Warnings) != 1 || !strings.HasPrefix(stats.Warnings[0], `metric "m": label "k": its values were not listed: `) ||
		!strings.Contains(stats.Warnings[0], "response body too large") {
		t.Errorf("warnings = %q; want one saying k's values were too long to list", stats.Warnings)
	}
}
