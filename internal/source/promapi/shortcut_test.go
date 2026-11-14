package promapi

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
)

// vmMetricWithPairs renders a per-metric TSDB status that also carries the
// top name=value pairs, as VictoriaMetrics does.
func vmMetricWithPairs(series, labels, distinct, pairs string) string {
	return `{"status":"success","data":{"totalSeries":` + series +
		`,"seriesCountByLabelName":` + labels + `,"labelValueCountByLabelName":` + distinct +
		`,"seriesCountByLabelValuePair":` + pairs + `,"seriesCountByFocusLabelValue":[]}}`
}

// nameCounts renders a TSDB status list.
func nameCounts(entries ...nameCount) string {
	b, err := json.Marshal(entries)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func TestStream_SummaryShortcutUsesLabelValuePairs(t *testing.T) {
	// Arrange: three low-cardinality labels whose whole distribution is in
	// the pair list, and user_id, which needs the focusLabel call.
	dist := map[string][]source.ValueCount{
		"code":   {{Value: "200", Series: 24000}, {Value: "201", Series: 8000}, {Value: "404", Series: 4000}, {Value: "500", Series: 3000}, {Value: "503", Series: 1000}},
		"method": {{Value: "GET", Series: 20000}, {Value: "POST", Series: 12000}, {Value: "PUT", Series: 5000}, {Value: "DELETE", Series: 3000}},
		"env":    {{Value: "prod", Series: 30000}, {Value: "staging", Series: 7000}, {Value: "dev", Series: 3000}},
	}
	pairs := []nameCount{{"__name__=api_requests_total", 40000}}
	replies := map[string]reply{
		"buildinfo": ok(vmBuildInfo),
		"tsdb":      ok(`{"status":"success","data":{"totalSeries":40000,"seriesCountByMetricName":[{"name":"api_requests_total","value":40000}]}}`),
	}
	for label, values := range dist {
		focus := make([]nameCount, len(values))
		for i, v := range values {
			pairs = append(pairs, nameCount{label + "=" + v.Value, v.Series})
			focus[i] = nameCount{v.Value, v.Series}
		}
		replies["tsdb api_requests_total focus="+label] = ok(vmFocus(nameCounts(focus...)))
	}
	pairs = append(pairs, nameCount{"user_id=u000001", 1}, nameCount{"user_id=u000002", 1})
	slices.SortFunc(pairs, func(a, b nameCount) int { return int(b.Value) - int(a.Value) })
	replies["tsdb api_requests_total"] = ok(vmMetricWithPairs("40000",
		nameCounts(nameCount{"__name__", 40000}, nameCount{"code", 40000}, nameCount{"env", 40000}, nameCount{"method", 40000}, nameCount{"user_id", 40000}),
		nameCounts(nameCount{"user_id", 40000}, nameCount{"code", 5}, nameCount{"method", 4}, nameCount{"env", 3}, nameCount{"__name__", 1}),
		nameCounts(pairs...)))
	replies["tsdb api_requests_total focus=user_id"] = ok(vmFocus(`[{"name":"u000001","value":1},{"name":"u000002","value":1}]`))
	replies["values user_id"] = ok(`{"status":"success","data":["u000001","u000003"]}`)
	f := newFake(t, "", replay(replies))
	sink := newSink()

	// Act
	_, err := newTestSource(t, f.URL, nil).Stream(context.Background(), sink)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	wantKeys := []string{"buildinfo", "tsdb", "metadata", "tsdb api_requests_total", "tsdb api_requests_total focus=user_id", "values user_id"}
	if got := f.keys(); !slices.Equal(got, wantKeys) {
		t.Errorf("calls = %q\nwant    %q", got, wantKeys)
	}
	if len(sink.summaries) != 1 {
		t.Fatalf("summaries = %+v", sink.summaries)
	}
	for _, l := range sink.summaries[0].Labels {
		want, isLow := dist[l.Name]
		if !isLow {
			want = []source.ValueCount{{Value: "u000001", Series: 1}, {Value: "u000002", Series: 1}}
		}
		if !reflect.DeepEqual(l.Top, want) {
			t.Errorf("%s Top = %+v; want what focusLabel returns: %+v", l.Name, l.Top, want)
		}
	}
	if n := len(f.requests()); n > 3+1*(1+2*minSummaryTopN) {
		t.Errorf("%d requests exceed the documented worst case", n)
	}
}

func TestStream_SummaryShortcutFallbacks(t *testing.T) {
	overflow := strconv.FormatUint(^uint64(0), 10)
	var junk strings.Builder
	for i := range 150 {
		junk.WriteString(`,{"name":"z=v` + strconv.Itoa(i) + `","value":1}`)
	}
	tests := []struct {
		name     string
		labels   string // seriesCountByLabelName
		distinct string // labelValueCountByLabelName
		pairs    string
		focus    map[string]string
		wantKeys []string
		wantTop  map[string][]source.ValueCount
	}{
		{name: "single-valued label needs no call",
			labels: `[{"name":"k","value":4}]`, distinct: `[{"name":"k","value":1}]`,
			pairs:    `[{"name":"__name__=m","value":4},{"name":"k=v","value":4}]`,
			wantKeys: []string{"tsdb m"},
			wantTop:  map[string][]source.ValueCount{"k": {{Value: "v", Series: 4}}}},
		{name: "counts not summing to the series fall back",
			labels: `[{"name":"k","value":4}]`, distinct: `[{"name":"k","value":2}]`,
			pairs:    `[{"name":"k=x","value":2},{"name":"k=y","value":1}]`,
			focus:    map[string]string{"k": `[{"name":"x","value":2},{"name":"y","value":2}]`},
			wantKeys: []string{"tsdb m", "tsdb m focus=k"},
			wantTop:  map[string][]source.ValueCount{"k": {{Value: "x", Series: 2}, {Value: "y", Series: 2}}}},
		{name: "fewer values than distinct fall back",
			labels: `[{"name":"k","value":4}]`, distinct: `[{"name":"k","value":3}]`,
			pairs:    `[{"name":"k=x","value":2},{"name":"k=y","value":2}]`,
			focus:    map[string]string{"k": `[{"name":"x","value":2},{"name":"y","value":1},{"name":"z","value":1}]`},
			wantKeys: []string{"tsdb m", "tsdb m focus=k"},
			wantTop:  map[string][]source.ValueCount{"k": {{Value: "x", Series: 2}, {Value: "y", Series: 1}, {Value: "z", Series: 1}}}},
		{name: "overflowing counts fall back",
			labels: `[{"name":"k","value":4}]`, distinct: `[{"name":"k","value":2}]`,
			pairs:    `[{"name":"k=x","value":` + overflow + `},{"name":"k=y","value":5}]`,
			focus:    map[string]string{"k": `[{"name":"x","value":2},{"name":"y","value":2}]`},
			wantKeys: []string{"tsdb m", "tsdb m focus=k"},
			wantTop:  map[string][]source.ValueCount{"k": {{Value: "x", Series: 2}, {Value: "y", Series: 2}}}},
		{name: "a label name with = disables the shortcut for the metric",
			labels: `[{"name":"a=b","value":4},{"name":"k","value":4}]`, distinct: `[{"name":"a=b","value":1},{"name":"k","value":1}]`,
			pairs:    `[{"name":"a=b=c","value":4},{"name":"k=v","value":4}]`,
			focus:    map[string]string{"a=b": `[{"name":"c","value":4}]`, "k": `[{"name":"v","value":4}]`},
			wantKeys: []string{"tsdb m", "tsdb m focus=a=b", "tsdb m focus=k"},
			wantTop: map[string][]source.ValueCount{
				"a=b": {{Value: "c", Series: 4}}, "k": {{Value: "v", Series: 4}},
			}},
		{name: "malformed and oversized pair lists are harmless",
			labels: `[{"name":"k","value":4},{"name":"q","value":1}]`, distinct: `[{"name":"k","value":1},{"name":"q","value":1}]`,
			pairs:    `[{"name":"noequals","value":4},{"name":"k=","value":4},{"name":"=x","value":4},{"name":"k=v","value":4},{"name":"k=v","value":4}` + junk.String() + `,{"name":"q=w","value":1}]`,
			focus:    map[string]string{"q": `[{"name":"w","value":1}]`},
			wantKeys: []string{"tsdb m", "tsdb m focus=q"},
			wantTop: map[string][]source.ValueCount{
				"k": {{Value: "v", Series: 4}}, "q": {{Value: "w", Series: 1}},
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			replies := map[string]reply{"tsdb m": ok(vmMetricWithPairs("4", tt.labels, tt.distinct, tt.pairs))}
			for label, values := range tt.focus {
				replies["tsdb m focus="+label] = ok(vmFocus(values))
			}
			f := newFake(t, "", replay(vmSingle(replies)))
			sink := newSink()

			// Act
			stats, err := newTestSource(t, f.URL, nil).Stream(context.Background(), sink)

			// Assert
			if err != nil || len(stats.Warnings) != 0 || len(sink.summaries) != 1 {
				t.Fatalf("Stream = %v, warnings %q, summaries %+v", err, stats.Warnings, sink.summaries)
			}
			if got := f.keys()[3:]; !slices.Equal(got, tt.wantKeys) {
				t.Errorf("calls = %q; want %q", got, tt.wantKeys)
			}
			got := map[string][]source.ValueCount{}
			for _, l := range sink.summaries[0].Labels {
				got[l.Name] = l.Top
			}
			if !reflect.DeepEqual(got, tt.wantTop) {
				t.Errorf("top = %+v; want %+v", got, tt.wantTop)
			}
		})
	}
}
