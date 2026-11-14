package promapi

import (
	"context"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// TestStream_RequestSequences pins, per strategy, every request a run sends
// and in which order: the list docs/API_CALLS.md describes. One worker
// makes the per-metric order deterministic.
func TestStream_RequestSequences(t *testing.T) {
	cortexMetrics := []string{"series big_total", "series http_requests_total", "series up"}
	tests := []struct {
		name    string
		backend func(*testing.T) *modelBackend
		limit   int
		metrics []string
		want    []string
	}{
		{name: "Mimir with the cardinality API", backend: newMimir, limit: 2, want: []string{
			"buildinfo", "tsdb", "card values __name__", "metadata",
			"card names big_total", "card values big_total __name__,env,id", "values id",
			"card names http_requests_total", "card values http_requests_total __name__,code,method",
		}},
		{name: "Mimir with the cardinality API, named metrics", backend: newMimir, metrics: []string{"up"}, want: []string{
			"buildinfo", "tsdb", "card values __name__", "metadata", "card names up", "card values up __name__,job",
		}},
		{name: "Mimir without the cardinality API, a limit", backend: newMimirWithoutAPI, limit: 20,
			want: []string{"buildinfo", "tsdb", "card values __name__"}},
		{name: "Mimir without the cardinality API, every metric", backend: newMimirWithoutAPI,
			want: append([]string{"buildinfo", "tsdb", "card values __name__", "values __name__", "metadata"}, cortexMetrics...)},
		{name: "Mimir without the cardinality API, named metrics", backend: newMimirWithoutAPI, metrics: []string{"up"},
			want: []string{"buildinfo", "tsdb", "card values __name__", "metadata", "series up"}},
		{name: "Cortex, a limit", backend: newCortex, limit: 20, want: []string{"buildinfo", "tsdb"}},
		{name: "Cortex, every metric", backend: newCortex,
			want: append([]string{"buildinfo", "tsdb", "values __name__", "metadata"}, cortexMetrics...)},
		{name: "Cortex, named metrics", backend: newCortex, metrics: []string{"up", "big_total"},
			want: []string{"buildinfo", "tsdb", "metadata", "series up", "series big_total"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := serve(t, tt.backend(t), nil)

			// Act
			_, _, _ = streamModel(t, f, "/prometheus", both(withTenant("t1"), func(o *Options) {
				o.Concurrency = 1
				o.Limit = tt.limit
				o.Metrics = tt.metrics
			}))

			// Assert
			if got := f.keys(); !slices.Equal(got, tt.want) {
				t.Errorf("calls = %q\nwant    %q", got, tt.want)
			}
		})
	}
}

func TestStream_NewPathsKeepTheConcurrencyBound(t *testing.T) {
	tests := []struct {
		name    string
		backend func(*testing.T) *modelBackend
	}{
		{"Mimir summaries", newMimir},
		{"a names scan", newCortex},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: eight metrics, each needing several requests.
			b := tt.backend(t)
			b.metrics = map[string][]map[string]string{}
			for _, m := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
				b.metrics[m] = numberedSets(300)
			}
			var inFlight, peak atomic.Int64
			f := serve(t, b, func(http.ResponseWriter, *request) bool {
				n := inFlight.Add(1)
				for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
				}
				time.Sleep(5 * time.Millisecond)
				inFlight.Add(-1)
				return false
			})

			// Act
			_, sink, err := streamModel(t, f, "/prometheus", both(withTenant("t1"), func(o *Options) { o.Concurrency = 3 }))

			// Assert
			if err != nil || len(sink.summaries)+len(sink.ends) != 8 {
				t.Fatalf("Stream = %v with %d summaries, %d ends; want 8 metrics", err, len(sink.summaries), len(sink.ends))
			}
			if p := peak.Load(); p > 3 || p < 2 {
				t.Errorf("peak in-flight requests = %d; want 2..3 with Concurrency 3", p)
			}
			if sink.foreign != 0 {
				t.Errorf("%d sink calls from a foreign goroutine", sink.foreign)
			}
		})
	}
}

func TestStream_NewPathsCancel(t *testing.T) {
	// Arrange: a Mimir that stalls its per-metric calls.
	b := newMimir(t)
	f := serve(t, b, func(_ http.ResponseWriter, req *request) bool {
		if req.key() == "card names big_total" {
			time.Sleep(200 * time.Millisecond)
		}
		return false
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	// Act
	_, err := newTestSource(t, f.URL+"/prometheus", withTenant("t1")).Stream(ctx, newSink())

	// Assert
	if err == nil {
		t.Fatal("want the deadline to stop the run")
	}
}
