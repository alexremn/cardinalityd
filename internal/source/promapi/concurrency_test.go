package promapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// manyMetricsTSDB lists n metrics m0..m(n-1).
func manyMetricsTSDB(n int) string {
	var b strings.Builder
	b.WriteString(`{"status":"success","data":{"headStats":{"numSeries":1},"seriesCountByMetricName":[`)
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"name":"m` + strconv.Itoa(i) + `","value":` + strconv.Itoa(n-i) + `}`)
	}
	b.WriteString(`]}}`)
	return b.String()
}

// seriesHandler answers TSDB status with n metrics and series calls with
// perMetric series each, after calling before.
func seriesHandler(n, perMetric int, before func(r *http.Request)) handlerFunc {
	tsdb := manyMetricsTSDB(n)
	return func(w http.ResponseWriter, r *http.Request, req *request) {
		switch req.Route {
		case "/api/v1/status/tsdb":
			_, _ = io.WriteString(w, tsdb)
		case "/api/v1/series":
			before(r)
			_, _ = io.WriteString(w, seriesBody(numbered(metricOf(req.Form.Get("match[]")), perMetric)...))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func TestStream_MaxInFlightIsConcurrency(t *testing.T) {
	// Arrange
	var inFlight, peak atomic.Int64
	f := newFake(t, "", seriesHandler(12, 3, func(*http.Request) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		time.Sleep(30 * time.Millisecond)
	}))
	sink := newSink()

	// Act
	_, err := newTestSource(t, f.URL, func(o *Options) { o.Concurrency = 3 }).Stream(context.Background(), sink)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if p := peak.Load(); p > 3 || p < 2 {
		t.Errorf("peak in-flight requests = %d; want 2..3 with Concurrency 3", p)
	}
	if len(sink.series) != 36 || len(sink.ends) != 12 {
		t.Errorf("delivered %d series, %d ends; want 36, 12", len(sink.series), len(sink.ends))
	}
	if sink.foreign != 0 {
		t.Errorf("%d sink calls came from a goroutine other than Stream's", sink.foreign)
	}
}

func TestStream_EventsOfOneMetricStayInOrder(t *testing.T) {
	// Arrange: 1100 series span three batches per metric.
	f := newFake(t, "", seriesHandler(4, 1100, func(*http.Request) {}))
	sink := newSink()

	// Act
	_, err := newTestSource(t, f.URL, nil).Stream(context.Background(), sink)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	next := map[string]int{}
	for _, entry := range sink.log {
		if metric, isEnd := strings.CutPrefix(entry, "end "); isEnd {
			if next[metric] != 1100 {
				t.Errorf("end %s after %d series; want 1100", metric, next[metric])
			}
			next[metric] = -1
			continue
		}
		metric := strings.TrimPrefix(entry, "series ")
		if next[metric] < 0 {
			t.Errorf("series of %s after its end", metric)
		}
		next[metric]++
	}
	if len(next) != 4 || sink.foreign != 0 {
		t.Errorf("metrics seen = %v, foreign calls %d", next, sink.foreign)
	}
}

func TestStream_StopsReadingWhenTheServerIgnoresTheLimit(t *testing.T) {
	// Arrange: an endless stream would trip the size guard unless the client
	// stops right after the cap and drops the connection.
	handlerDone := make(chan struct{})
	f := newFake(t, "", func(w http.ResponseWriter, r *http.Request, req *request) {
		if req.Route != "/api/v1/series" {
			_, _ = io.WriteString(w, promTSDB)
			return
		}
		defer close(handlerDone)
		_, _ = io.WriteString(w, `{"status":"success","data":[{"__name__":"up","i":"0"}`)
		for i := 1; r.Context().Err() == nil && i < 10_000_000; i++ {
			if _, err := fmt.Fprintf(w, `,{"__name__":"up","i":"%d"}`, i); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	})
	sink := newSink()
	s := newTestSource(t, f.URL, func(o *Options) { o.Metrics = []string{"up"}; o.MaxSeriesPerMetric = 5 })

	// Act
	stats, err := s.Stream(context.Background(), sink)

	// Assert
	if err != nil || len(stats.Warnings) != 0 {
		t.Fatalf("Stream = %v, warnings %q", err, stats.Warnings)
	}
	if len(sink.series) != 5 || len(sink.ends) != 1 || !sink.ends[0].Truncated {
		t.Errorf("delivered %d series, ends %+v; want 5 and a truncated end", len(sink.series), sink.ends)
	}
	select {
	case <-handlerDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the server kept streaming: the client did not drop the response")
	}
}

func TestStream_NoGoroutineLeaks(t *testing.T) {
	errSink := errors.New("sink failed")
	tests := []struct {
		name    string
		hang    bool
		failAt  int
		cancel  bool // cancel from the sink
		timeout time.Duration
		wantErr error
	}{
		{name: "success"},
		{name: "sink error mid-stream", failAt: 700, wantErr: errSink},
		{name: "context cancelled mid-stream", cancel: true, wantErr: context.Canceled},
		{name: "server hangs until the deadline", hang: true, timeout: 100 * time.Millisecond, wantErr: context.DeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFake(t, "", seriesHandler(20, 600, func(r *http.Request) {
				if tt.hang {
					<-r.Context().Done()
				}
			}))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.timeout > 0 {
				ctx, cancel = context.WithTimeout(ctx, tt.timeout)
				defer cancel()
			}
			sink := newSink()
			sink.failAt, sink.err = tt.failAt, errSink
			if tt.cancel {
				sink.onCall = func(call int) {
					if call == 900 {
						cancel()
					}
				}
			}
			s := newTestSource(t, f.URL, func(o *Options) { o.Concurrency = 4 })
			before := runtime.NumGoroutine()

			// Act
			_, err := s.Stream(ctx, sink)

			// Assert
			if tt.wantErr == nil && err != nil || tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v; want %v", err, tt.wantErr)
			}
			if sink.foreign != 0 {
				t.Errorf("%d sink calls from a foreign goroutine", sink.foreign)
			}
			waitGoroutines(t, before)
		})
	}
}
