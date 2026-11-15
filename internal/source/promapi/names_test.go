package promapi

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alexremn/cardinalityd/internal/source"
)

// hostileName is a megabyte of underscores: every prefix of it ends where a
// suffix could start.
var hostileName = strings.Repeat("_", 1<<20)

func TestCandidateFamilies_IsLinearInTheNameLength(t *testing.T) {
	done := make(chan map[string]bool, 1)

	go func() { done <- candidateFamilies([]target{{name: hostileName}, {name: "x_total"}}) }()

	select {
	case got := <-done:
		if len(got) != 3 || !got["x"] || !got["x_total"] {
			t.Errorf("candidateFamilies = %d families; want the hostile name, x_total and x", len(got))
		}
	case <-time.After(time.Second):
		t.Fatal("candidateFamilies took more than a second")
	}
}

func TestNew_RefusesOverlongMetricNames(t *testing.T) {
	_, err := New(Options{BaseURL: "http://p", Metrics: []string{"up", strings.Repeat("m", source.MaxNameBytes+1)}})

	if err == nil || !strings.Contains(err.Error(), "metric 1 is 1025 bytes long, more than the 1024 allowed") {
		t.Fatalf("New = %v; want the over-long name refused", err)
	}
	if _, err := New(Options{BaseURL: "http://p", Metrics: []string{strings.Repeat("m", source.MaxNameBytes)}}); err != nil {
		t.Errorf("a name of exactly %d bytes: %v", source.MaxNameBytes, err)
	}
}

func TestStream_SkipsOverlongNamesFromTheBackend(t *testing.T) {
	long, longer := strings.Repeat("m", source.MaxNameBytes+1), strings.Repeat("n", 2*source.MaxNameBytes)
	skipped := fmt.Sprintf("2 metric names the backend lists are longer than %d bytes and were skipped", source.MaxNameBytes)
	tsdb := `{"status":"success","data":{"headStats":{"numSeries":5},"seriesCountByMetricName":[` +
		`{"name":"` + hostileName + `","value":9},{"name":"` + long + `","value":8},{"name":"up","value":1}]}}`
	tests := []struct {
		name    string
		bad     []string
		handler func(t *testing.T) (handlerFunc, string)
	}{
		{"TSDB ranking", []string{hostileName, long}, func(*testing.T) (handlerFunc, string) {
			return replay(map[string]reply{"buildinfo": ok(promBuildInfo), "tsdb": ok(tsdb), "series up": ok(seriesBody(numbered("up", 1)...))}), ""
		}},
		{"Mimir ranking", []string{longer, long}, func(t *testing.T) (handlerFunc, string) {
			b := newMimir(t)
			b.metrics = map[string][]map[string]string{longer: numberedSets(9), long: numberedSets(8), "up": numberedSets(1)}
			return b.handle, "/prometheus"
		}},
		{"names list", []string{hostileName, long}, func(t *testing.T) (handlerFunc, string) {
			b := newCortex(t)
			b.metrics = map[string][]map[string]string{hostileName: numberedSets(9), long: numberedSets(8), "up": numberedSets(1)}
			return b.handle, "/prometheus"
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a tight deadline; the hostile name used to take hours.
			handler, prefix := tt.handler(t)
			f := newFake(t, prefix, handler)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			sink := newSink()

			// Act
			stats, err := newTestSource(t, f.URL+prefix, withTenant("t1")).Stream(ctx, sink)

			// Assert: one counted warning, and not one request for them.
			if err != nil || !slices.Contains(stats.Warnings, skipped) {
				t.Fatalf("Stream = %v, warnings %.300q; want %q", err, stats.Warnings, skipped)
			}
			for _, r := range f.requests() {
				for _, bad := range tt.bad {
					if strings.Contains(r.Query.Encode()+r.Form.Encode(), bad[:64]) {
						t.Errorf("request %s %s carries a skipped name", r.Method, r.EscapedPath)
					}
				}
			}
			if len(sink.series)+len(sink.summaries) != 1 {
				t.Errorf("delivered %d series, %d summaries; want up only", len(sink.series), len(sink.summaries))
			}
		})
	}
}
