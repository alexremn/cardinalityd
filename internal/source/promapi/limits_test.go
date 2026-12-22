package promapi

import (
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestBodyLimit(t *testing.T) {
	tests := []struct {
		entries int
		want    int64
	}{
		{0, 64 << 10},
		{256, 256*1536 + 64<<10},
		{4 * maxTSDBLimit, 4*maxTSDBLimit*1536 + 64<<10},
		{math.MaxInt, math.MaxInt64},
	}
	for _, tt := range tests {
		if got := bodyLimit(tt.entries); got != tt.want {
			t.Errorf("bodyLimit(%d) = %d; want %d", tt.entries, got, tt.want)
		}
	}
	// The global TSDB status stays within what it was read with before.
	if got := bodyLimit(4 * maxTSDBLimit); got > 64<<20 {
		t.Errorf("global TSDB status limit = %d; want at most 64 MiB", got)
	}
}

func TestMimirLabelsPerRequest(t *testing.T) {
	for topN, want := range map[int]int{100: 100, 101: 99, 200: 50, 333: 30, 500: 20} {
		if got := mimirLabelsPerRequest(topN); got != want {
			t.Errorf("mimirLabelsPerRequest(%d) = %d; want %d", topN, got, want)
		}
	}
}

func TestStream_MimirSplitsByValues(t *testing.T) {
	// Arrange: a top-k of 500 asks for 500 values per label, so a request
	// carries at most 20 label names.
	wide := map[string]string{}
	for i := range 45 {
		wide["l"+strconv.Itoa(100+i)] = "v"
	}
	b := newMimir(t)
	b.metrics = map[string][]map[string]string{"wide": {wide}}
	f := serve(t, b, nil)

	// Act
	_, sink, err := streamModel(t, f, "/prometheus", both(withTenant("t1"), func(o *Options) { o.TopK = 500 }))

	// Assert
	if err != nil || len(sink.summaries) != 1 || len(sink.summaries[0].Labels) != 45 {
		t.Fatalf("Stream = %v, summaries %d", err, len(sink.summaries))
	}
	var sizes []int
	for _, r := range f.requests() {
		if strings.HasPrefix(r.key(), "card values wide") {
			sizes = append(sizes, len(r.Query["label_names[]"]))
		}
	}
	if !slices.Equal(sizes, []int{20, 20, 6}) {
		t.Errorf("label names per request = %v; want [20 20 6]", sizes)
	}
}

func TestStream_PerCallReadLimits(t *testing.T) {
	oversized := func(n int) string {
		return `{"status":"success","data":["` + strings.Repeat("v", n) + `"]}`
	}
	tests := []struct {
		name string
		wrap func(w http.ResponseWriter, req *request) bool
		want string
	}{
		{"a label value sample", func(w http.ResponseWriter, req *request) bool {
			if req.key() != "values id" {
				return false
			}
			_, _ = w.Write([]byte(oversized(int(valuesLimit(DefaultSampleSize)))))
			return true
		}, `metric "big_total": label "id": value sample: decode response: response body too large`},
		{"a cardinality answer", func(w http.ResponseWriter, req *request) bool {
			if req.key() != "card names up" {
				return false
			}
			_, _ = w.Write([]byte(`{"label_names_count":1,"cardinality":[{"label_name":"` +
				strings.Repeat("l", int(bodyLimit(mimirTopN(0)+1))) + `"}]}`))
			return true
		}, `metric "up": decode response: response body too large`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := serve(t, newMimir(t), tt.wrap)

			// Act
			stats, _, err := streamModel(t, f, "/prometheus", withTenant("t1"))

			// Assert: the call fails on its own limit, long before 64 MiB.
			if err != nil || !slices.ContainsFunc(stats.Warnings, func(w string) bool { return strings.HasPrefix(w, tt.want) }) {
				t.Fatalf("Stream = %v, warnings %.400q; want one starting %q", err, stats.Warnings, tt.want)
			}
		})
	}
}

func TestStream_NamesListReadLimit(t *testing.T) {
	// Arrange
	b := newCortex(t)
	f := serve(t, b, func(w http.ResponseWriter, req *request) bool {
		if req.key() != "values __name__" {
			return false
		}
		_, _ = w.Write([]byte(`{"status":"success","data":["` + strings.Repeat("m", int(bodyLimit(maxNameList+1))) + `"]}`))
		return true
	})

	// Act
	_, _, err := streamModel(t, f, "/prometheus", withTenant("t1"))

	// Assert
	if err == nil || !strings.Contains(err.Error(), "metric names: decode response: response body too large") {
		t.Fatalf("err = %v", err)
	}
}

func TestStream_VictoriaMetricsPerMetricReadLimit(t *testing.T) {
	// Arrange: a per-metric status far larger than topN entries can be.
	huge := vmMetricTSDB("4", `[{"name":"`+strings.Repeat("k", int(metricStatusLimit(minSummaryTopN+1)))+`","value":4}]`, `[]`)
	f := newFake(t, "", replay(vmSingle(map[string]reply{"tsdb m": ok(huge)})))

	// Act
	stats, sink, err := streamModel(t, f, "", nil)

	// Assert: the metric fails on its own and stays in the ranking.
	if err == nil || !strings.Contains(err.Error(), "response body too large") || len(sink.ends) != 1 || !sink.ends[0].Truncated {
		t.Fatalf("Stream = %v, ends %+v, warnings %q", err, sink.ends, stats.Warnings)
	}
}

func TestStream_GlobalStatusIgnoringTheLimitIsCutByTheClient(t *testing.T) {
	// Arrange: --limit 2 on a server that lists 5,000 metrics anyway.
	f := newFake(t, "", seriesHandler(5000, 1, func(*http.Request) {}))

	// Act
	_, sink, err := streamModel(t, f, "", func(o *Options) { o.Limit = 2 })

	// Assert
	if err != nil || len(sink.ends) != 2 {
		t.Fatalf("Stream = %v, %d metrics; want the two largest", err, len(sink.ends))
	}
}
