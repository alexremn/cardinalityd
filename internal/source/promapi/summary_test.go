package promapi

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
)

// vmReplies serves the VictoriaMetrics captures for probe_big_total.
func vmReplies() map[string]reply {
	return map[string]reply{
		"buildinfo":                          ok(vmBuildInfo),
		"tsdb":                               ok(vmTSDBGlobal),
		"tsdb probe_big_total":               ok(vmTSDBMetric),
		"tsdb probe_big_total focus=code":    ok(vmFocus(vmFocusCodeValues)),
		"tsdb probe_big_total focus=path":    ok(vmFocus(`[{"name":"/a","value":2},{"name":"/b","value":7},{"name":"","value":9}]`)),
		"tsdb probe_big_total focus=user_id": ok(vmFocus(`[{"name":"u001887","value":1}]`)),
		"values code":                        ok(`{"status":"success","data":["200","203","","203","204"]}`),
		"values path":                        ok(`{"status":"success","data":["/a","/c"]}`),
		"values user_id":                     ok(vmLabelValues),
		"series probe_big_total":             {http.StatusUnprocessableEntity, vmSeriesTooMany},
	}
}

func TestStream_VictoriaMetricsSummary(t *testing.T) {
	// Arrange
	f := newFake(t, "/select/0/prometheus", replay(vmReplies()))
	s := newTestSource(t, f.URL+"/select/0/prometheus/", func(o *Options) { o.Limit = 1; o.Concurrency = 1 })
	sink := newSink()

	// Act
	stats, err := s.Stream(context.Background(), sink)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	// The capture lists user_id with a distinct count but no series count.
	wantWarnings := []string{`metric "probe_big_total": label "user_id" is missing from one of the backend's label lists; it was not analysed`}
	if stats.Backend != BackendVictoriaMetrics || stats.BackendVersion != "" || stats.TotalSeries != 40003 ||
		!slices.Equal(stats.Warnings, wantWarnings) {
		t.Errorf("stats = %+v", stats)
	}
	want := source.MetricSummary{Metric: "probe_big_total", Series: 40000, Labels: []source.LabelSummary{
		{Name: "code", Series: 40000, Distinct: 5,
			Top:    []source.ValueCount{{Value: "200", Series: 8000}, {Value: "201", Series: 8000}, {Value: "202", Series: 8000}},
			Sample: []string{"203", "204"}},
		{Name: "path", Series: 40000, Distinct: 40000,
			Top:    []source.ValueCount{{Value: "/b", Series: 7}, {Value: "/a", Series: 2}},
			Sample: []string{"/c"}},
	}, Partial: true}
	if len(sink.summaries) != 1 || !reflect.DeepEqual(sink.summaries[0], want) {
		t.Errorf("summary = %+v\nwant      %+v", sink.summaries, want)
	}
	if len(sink.series) != 0 || len(sink.ends) != 0 {
		t.Errorf("summary strategy delivered series %v / ends %v", sink.series, sink.ends)
	}
	wantKeys := []string{
		"buildinfo", "tsdb", "metadata", "tsdb probe_big_total",
		"tsdb probe_big_total focus=code", "values code",
		"tsdb probe_big_total focus=path", "values path",
	}
	if got := f.keys(); !slices.Equal(got, wantKeys) {
		t.Errorf("calls = %q\nwant    %q", got, wantKeys)
	}
}

func TestStream_VictoriaMetricsExactRequests(t *testing.T) {
	// Arrange
	f := newFake(t, "/vm", replay(vmReplies()))
	s := newTestSource(t, f.URL+"/vm", func(o *Options) {
		o.Metrics = []string{"probe_big_total"}
		o.TopK = 150
		o.SampleSize = 7
	})

	// Act
	if _, err := s.Stream(context.Background(), newSink()); err != nil {
		t.Fatal(err)
	}

	// Assert
	sel := `{__name__="probe_big_total"}`
	want := []struct{ path, query string }{
		{"/vm/api/v1/status/buildinfo", ""},
		{"/vm/api/v1/status/tsdb", "limit=10&topN=10"},
		{"/vm/api/v1/metadata", "limit=10000&partial_response=false"},
		{"/vm/api/v1/status/tsdb", "match%5B%5D=" + escQ(sel) + "&topN=151"},
		{"/vm/api/v1/status/tsdb", "focusLabel=code&match%5B%5D=" + escQ(sel) + "&topN=150"},
		{"/vm/api/v1/label/code/values", "end=" + endUnix + "&limit=7&match%5B%5D=" + escQ(sel) + "&partial_response=false&start=" + startUnix},
	}
	reqs := f.requests()
	if len(reqs) < len(want) {
		t.Fatalf("calls = %q", f.keys())
	}
	for i, w := range want {
		r := reqs[i]
		if r.Method != http.MethodGet || r.EscapedPath != w.path || r.Query.Encode() != w.query {
			t.Errorf("request %d = %s %s?%s\nwant          GET %s?%s", i, r.Method, r.EscapedPath, r.Query.Encode(), w.path, w.query)
		}
		if r.Header.Get("User-Agent") != "cardinalityd" || r.Header.Get("Accept") != "application/json" {
			t.Errorf("request %d headers = %v", i, r.Header)
		}
	}
}

// vmMetricTSDB renders a per-metric TSDB status.
func vmMetricTSDB(series, labels, distinct string) string {
	return `{"status":"success","data":{"totalSeries":` + series +
		`,"seriesCountByLabelName":` + labels + `,"labelValueCountByLabelName":` + distinct + `}}`
}

// vmSingle serves a VictoriaMetrics with the single metric m.
func vmSingle(replies map[string]reply) map[string]reply {
	replies["buildinfo"] = ok(vmBuildInfo)
	replies["tsdb"] = ok(`{"status":"success","data":{"totalSeries":4,"seriesCountByMetricName":[{"name":"m","value":4}]}}`)
	return replies
}

func TestStream_SummaryEdgeCases(t *testing.T) {
	tests := []struct {
		name         string
		replies      map[string]reply
		wantKeys     []string
		wantLabels   []source.LabelSummary
		wantSummary  bool
		wantWarnings []string
	}{
		{
			name: "values not requested when top covers every value",
			replies: map[string]reply{
				"tsdb m":         ok(vmMetricTSDB("4", `[{"name":"__name__","value":4},{"name":"k","value":4}]`, `[{"name":"k","value":2}]`)),
				"tsdb m focus=k": ok(vmFocus(`[{"name":"x","value":2},{"name":"y","value":2}]`)),
			},
			wantKeys:    []string{"tsdb m", "tsdb m focus=k"},
			wantLabels:  []source.LabelSummary{{Name: "k", Series: 4, Distinct: 2, Top: []source.ValueCount{{Value: "x", Series: 2}, {Value: "y", Series: 2}}}},
			wantSummary: true,
		},
		{
			name:         "zero-series metric skipped and explained",
			replies:      map[string]reply{"tsdb m": ok(vmMetricTSDB("0", `[]`, `[]`))},
			wantKeys:     []string{"tsdb m"},
			wantWarnings: []string{`metric "m": the backend lists 4 series, but its TSDB status for this metric reports none`},
		},
		{
			name: "label values failure becomes a warning",
			replies: map[string]reply{
				"tsdb m":         ok(vmMetricTSDB("4", `[{"name":"k","value":4}]`, `[{"name":"k","value":9}]`)),
				"tsdb m focus=k": ok(vmFocus(`[{"name":"x","value":4}]`)),
				"values k":       {http.StatusServiceUnavailable, `{"status":"error","errorType":"unavailable","error":"busy"}`},
			},
			wantKeys:     []string{"tsdb m", "tsdb m focus=k", "values k"},
			wantLabels:   []source.LabelSummary{{Name: "k", Series: 4, Distinct: 9, Top: []source.ValueCount{{Value: "x", Series: 4}}}},
			wantSummary:  true,
			wantWarnings: []string{`metric "m": label "k": value sample: GET /api/v1/label/k/values: HTTP 503: unavailable: busy`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFake(t, "", replay(vmSingle(tt.replies)))
			sink := newSink()

			// Act
			stats, err := newTestSource(t, f.URL, nil).Stream(context.Background(), sink)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if got := f.keys()[3:]; !slices.Equal(got, tt.wantKeys) {
				t.Errorf("calls = %q; want %q", got, tt.wantKeys)
			}
			if tt.wantSummary != (len(sink.summaries) == 1) {
				t.Fatalf("summaries = %+v; want one: %v", sink.summaries, tt.wantSummary)
			}
			if tt.wantSummary && !reflect.DeepEqual(sink.summaries[0].Labels, tt.wantLabels) {
				t.Errorf("labels = %+v\nwant     %+v", sink.summaries[0].Labels, tt.wantLabels)
			}
			if !slices.Equal(stats.Warnings, tt.wantWarnings) {
				t.Errorf("warnings = %q; want %q", stats.Warnings, tt.wantWarnings)
			}
		})
	}
}

func TestStream_SummaryEscapesLabelPaths(t *testing.T) {
	// Arrange: path cleaning would turn ".." into a request for /api/v1/values.
	f := newFake(t, "", replay(vmSingle(map[string]reply{
		"tsdb m": ok(vmMetricTSDB("4", `[{"name":"a/b","value":2},{"name":"..","value":2},{"name":"","value":2}]`,
			`[{"name":"a/b","value":2},{"name":"..","value":2},{"name":"","value":2}]`)),
		"tsdb m focus=a/b": ok(vmFocus(`[]`)),
		"tsdb m focus=..":  ok(vmFocus(`[]`)),
		"values a/b":       ok(`{"status":"success","data":["v"]}`),
		"values ..":        ok(`{"status":"success","data":["w"]}`),
	})))
	sink := newSink()

	// Act
	if _, err := newTestSource(t, f.URL, nil).Stream(context.Background(), sink); err != nil {
		t.Fatal(err)
	}

	// Assert
	var paths []string
	for _, r := range f.requests() {
		if strings.Contains(r.EscapedPath, "/label/") {
			paths = append(paths, r.EscapedPath)
		}
	}
	if !slices.Equal(paths, []string{"/api/v1/label/%2E%2E/values", "/api/v1/label/a%2Fb/values"}) {
		t.Errorf("label paths = %q; calls %q", paths, f.keys())
	}
	want := []source.LabelSummary{
		{Name: "..", Series: 2, Distinct: 2, Top: []source.ValueCount{}, Sample: []string{"w"}},
		{Name: "a/b", Series: 2, Distinct: 2, Top: []source.ValueCount{}, Sample: []string{"v"}},
	}
	if len(sink.summaries) != 1 || !reflect.DeepEqual(sink.summaries[0].Labels, want) {
		t.Errorf("summaries = %+v; want labels %+v", sink.summaries, want)
	}
}

func TestStream_SummaryCapsHostileLists(t *testing.T) {
	// Arrange: a server that ignores topN must not multiply the requests.
	var names, values strings.Builder
	for i := range 300 {
		if i > 0 {
			names.WriteByte(',')
			values.WriteByte(',')
		}
		names.WriteString(`{"name":"l` + strconv.Itoa(i) + `","value":1}`)
		values.WriteString(`{"name":"v` + strconv.Itoa(i) + `","value":1}`)
	}
	f := newFake(t, "", func(w http.ResponseWriter, _ *http.Request, req *request) {
		switch {
		case req.key() == "tsdb m":
			_, _ = io.WriteString(w, vmMetricTSDB("4", "["+names.String()+"]", "["+names.String()+"]"))
		case strings.HasPrefix(req.key(), "tsdb m focus="):
			_, _ = io.WriteString(w, vmFocus("["+values.String()+"]"))
		default:
			replay(vmSingle(map[string]reply{}))(w, nil, req)
		}
	})
	sink := newSink()

	// Act
	stats, err := newTestSource(t, f.URL, nil).Stream(context.Background(), sink)

	// Assert: topN is max(TopK, 100) = 100.
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{`metric "m": at least 100 labels; only those the backend listed were analysed`}; !slices.Equal(stats.Warnings, want) {
		t.Errorf("warnings = %q; want %q", stats.Warnings, want)
	}
	if n := len(f.requests()); n != 3+1+100 {
		t.Errorf("sent %d requests; want %d", n, 3+1+100)
	}
	labels := sink.summaries[0].Labels
	if len(labels) != 100 || len(labels[0].Top) != 100 {
		t.Errorf("got %d labels, %d top values; want 100 each", len(labels), len(labels[0].Top))
	}
}

// escQ query-escapes a selector the way url.Values.Encode does.
func escQ(s string) string {
	return strings.NewReplacer("{", "%7B", "}", "%7D", `"`, "%22", "=", "%3D").Replace(s)
}

func TestStream_SummaryFullLabelListOnlyWithNameIsNotCut(t *testing.T) {
	// Arrange: 99 labels and __name__ make VictoriaMetrics' series-per-label
	// list exactly T (100) long; nothing was left out. Each label has one
	// value, all of whose series the pair list holds, so no focus call is
	// needed.
	const labels = minSummaryTopN - 1
	series := append(make([]string, 0, 1+labels), `{"name":"__name__","value":4}`)
	distinct, pairs := make([]string, 0, labels), make([]string, 0, labels)
	want := make([]source.LabelSummary, 0, labels)
	for i := range labels {
		name := fmt.Sprintf("l%02d", i)
		series = append(series, fmt.Sprintf(`{"name":%q,"value":4}`, name))
		distinct = append(distinct, fmt.Sprintf(`{"name":%q,"value":1}`, name))
		pairs = append(pairs, fmt.Sprintf(`{"name":"%s=v","value":4}`, name))
		want = append(want, source.LabelSummary{Name: name, Series: 4, Distinct: 1, Top: []source.ValueCount{{Value: "v", Series: 4}}})
	}
	status := `{"status":"success","data":{"totalSeries":4,"seriesCountByLabelName":[` + strings.Join(series, ",") +
		`],"labelValueCountByLabelName":[` + strings.Join(distinct, ",") +
		`],"seriesCountByLabelValuePair":[` + strings.Join(pairs, ",") + `]}}`
	f := newFake(t, "", replay(vmSingle(map[string]reply{"tsdb m": ok(status)})))
	sink := newSink()

	// Act
	stats, err := newTestSource(t, f.URL, nil).Stream(context.Background(), sink)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if len(stats.Warnings) != 0 {
		t.Errorf("warnings = %q; want none", stats.Warnings)
	}
	if len(sink.summaries) != 1 || sink.summaries[0].Partial || !reflect.DeepEqual(sink.summaries[0].Labels, want) {
		t.Errorf("summaries = %+v; want m complete with its %d labels", sink.summaries, labels)
	}
}
