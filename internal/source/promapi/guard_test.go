package promapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
)

func TestStream_RedirectsAreNotFollowed(t *testing.T) {
	// Arrange: a 303 would turn the series POST into a bare GET elsewhere.
	f := newFake(t, "", func(w http.ResponseWriter, r *http.Request, req *request) {
		if req.Route == "/api/v1/series" {
			http.Redirect(w, r, "/api/v1/query?query=up", http.StatusSeeOther)
			return
		}
		replay(map[string]reply{"tsdb": ok(promTSDB)})(w, r, req)
	})
	s := newTestSource(t, f.URL, func(o *Options) { o.Metrics = []string{"up", "down"} })

	// Act
	_, err := s.Stream(context.Background(), newSink())

	// Assert
	if err == nil || !strings.Contains(err.Error(), "HTTP 303 See Other") {
		t.Fatalf("err = %v; want the redirect reported as an HTTP error", err)
	}
	want := []string{"buildinfo", "tsdb", "metadata", "series down", "series up"}
	got := f.keys()
	slices.Sort(got[3:])
	if !slices.Equal(got, want) {
		t.Errorf("calls = %q; want %q", got, want)
	}
	if s.opts.HTTPClient.CheckRedirect != nil {
		t.Error("the caller's client must not be modified")
	}
}

func TestSeriesStrategy_BatchesAreBoundedInBytes(t *testing.T) {
	// Arrange: 10 series of ~600 KiB each; 4 MiB fits 6, so the 7th flushes.
	big := strings.Repeat("v", 600<<10)
	sets := make([]map[string]string, 10)
	for i := range sets {
		sets[i] = map[string]string{"__name__": "m", "big": big, "id": string(rune('a' + i))}
	}
	f := promFake(t, "", map[string]string{"m": seriesBody(sets...)})
	s := newTestSource(t, f.URL, nil)
	var sizes []int

	// Act
	final := s.seriesStrategy(window{"0", "1"})(context.Background(), target{name: "m"}, func(ev event) bool {
		sizes = append(sizes, len(ev.series))
		return true
	})

	// Assert
	if final.err != nil || !slices.Equal(append(sizes, len(final.series)), []int{7, 3}) {
		t.Fatalf("batches = %v + final %d, err %v; want [7] + 3", sizes, len(final.series), final.err)
	}
}

func TestStream_ErrorTextIsBounded(t *testing.T) {
	// Arrange: decoder errors (a) and transport errors (b) may quote server
	// bytes this package never sanitised.
	hugeKey := strings.Repeat("k\x1b", 50<<10)
	f := newFake(t, "", func(w http.ResponseWriter, r *http.Request, req *request) {
		if req.key() != "series b" {
			replay(map[string]reply{
				"tsdb":     ok(promTSDB),
				"series a": ok(`{"status":"success","data":[{` + jsonString(hugeKey) + `:1}]}`),
			})(w, r, req)
			return
		}
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\n" + strings.Repeat("\x1bjunk", 20000) + "\r\n\r\n")
		_ = buf.Flush()
	})
	s := newTestSource(t, f.URL, func(o *Options) { o.Metrics = []string{"a", "b"} })

	// Act
	stats, err := s.Stream(context.Background(), newSink())

	// Assert
	if err == nil || len(stats.Warnings) != 2 {
		t.Fatalf("Stream = %+v, %v; want both metrics failing", stats, err)
	}
	for _, text := range append([]string{err.Error()}, stats.Warnings...) {
		if len(text) > maxErrorText+100 || strings.IndexFunc(text, unicode.IsControl) >= 0 {
			t.Errorf("text is %d bytes or has control characters: %.160q", len(text), text)
		}
	}
}

func TestBoundedError_KeepsTheChain(t *testing.T) {
	err := boundedError{context.Canceled}
	if !errors.Is(err, context.Canceled) || err.Error() != context.Canceled.Error() {
		t.Fatalf("boundedError = %v", err)
	}
}

func TestStream_NoLeakWhenTheServerStallsMidBody(t *testing.T) {
	// Arrange
	f := newFake(t, "", func(w http.ResponseWriter, r *http.Request, req *request) {
		if req.Route != "/api/v1/series" {
			_, _ = io.WriteString(w, promTSDB)
			return
		}
		_, _ = io.WriteString(w, `{"status":"success","data":[{"__name__":"up","a":"1"},`)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	s := newTestSource(t, f.URL, func(o *Options) { o.Metrics = []string{"up", "a", "b", "c", "d", "e"} })
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	before := runtime.NumGoroutine()

	// Act
	_, err := s.Stream(ctx, newSink())

	// Assert
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v; want context.DeadlineExceeded", err)
	}
	waitGoroutines(t, before)
}

func TestStream_SummaryMaxInFlightIsConcurrency(t *testing.T) {
	// Arrange: six metrics, each needing a TSDB, a focus and a values call.
	// Their status responses carry no name=value pairs, so the shortcut never
	// applies and each worker sends three requests in sequence per metric.
	replies := map[string]reply{
		"buildinfo": ok(vmBuildInfo),
		"tsdb":      ok(`{"status":"success","data":{"totalSeries":6,"seriesCountByMetricName":[{"name":"a","value":1},{"name":"b","value":1},{"name":"c","value":1},{"name":"d","value":1},{"name":"e","value":1},{"name":"f","value":1}]}}`),
		"values k":  ok(`{"status":"success","data":["x"]}`),
	}
	for _, m := range []string{"a", "b", "c", "d", "e", "f"} {
		replies["tsdb "+m] = ok(vmMetricTSDB("1", `[{"name":"k","value":1}]`, `[{"name":"k","value":2}]`))
		replies["tsdb "+m+" focus=k"] = ok(vmFocus(`[{"name":"y","value":1}]`))
	}
	var inFlight, peak atomic.Int64
	serve := replay(replies)
	f := newFake(t, "", func(w http.ResponseWriter, r *http.Request, req *request) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		time.Sleep(10 * time.Millisecond)
		serve(w, r, req)
	})
	sink := newSink()

	// Act
	_, err := newTestSource(t, f.URL, func(o *Options) { o.Concurrency = 2 }).Stream(context.Background(), sink)

	// Assert
	if err != nil || len(sink.summaries) != 6 {
		t.Fatalf("Stream = %v with %d summaries; want 6", err, len(sink.summaries))
	}
	if p := peak.Load(); p > 2 {
		t.Errorf("peak in-flight requests = %d; want at most 2", p)
	}
	if got := len(f.requests()); got != 3+6*3 {
		t.Errorf("sent %d requests; want %d", got, 3+6*3)
	}
}
