package promapi

import (
	"context"
	"io"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// TestStream_SummariesMissingLabelsArePartial pins when a summary is
// Partial: exactly when the tool left out a label the metric has. A failed
// value sample does not make it partial.
func TestStream_SummariesMissingLabelsArePartial(t *testing.T) {
	wideLabels := map[string]string{}
	for i := range 150 {
		wideLabels["l"+strconv.Itoa(100+i)] = "v"
	}
	var names strings.Builder
	for i := range 300 {
		if i > 0 {
			names.WriteByte(',')
		}
		names.WriteString(`{"name":"l` + strconv.Itoa(i) + `","value":1}`)
	}
	tests := []struct {
		name    string
		handler func(t *testing.T) (handlerFunc, string)
		want    map[string]bool // metric → Partial
	}{
		{"VictoriaMetrics, a label in one list only", func(*testing.T) (handlerFunc, string) {
			return replay(vmReplies()), ""
		}, map[string]bool{"probe_big_total": true}},
		{"VictoriaMetrics, both lists whole", func(*testing.T) (handlerFunc, string) {
			return replay(vmSingle(map[string]reply{
				"tsdb m":         ok(vmMetricTSDB("4", `[{"name":"k","value":4}]`, `[{"name":"k","value":9}]`)),
				"tsdb m focus=k": ok(vmFocus(`[{"name":"x","value":4}]`)),
				"values k":       {http.StatusServiceUnavailable, promNotFound},
			})), ""
		}, map[string]bool{"m": false}},
		{"VictoriaMetrics, label lists cut", func(*testing.T) (handlerFunc, string) {
			return func(w http.ResponseWriter, _ *http.Request, req *request) {
				switch {
				case req.key() == "tsdb m":
					_, _ = io.WriteString(w, vmMetricTSDB("4", "["+names.String()+"]", "["+names.String()+"]"))
				case strings.HasPrefix(req.key(), "tsdb m focus="):
					_, _ = io.WriteString(w, vmFocus(`[{"name":"v","value":1}]`))
				default:
					replay(vmSingle(map[string]reply{}))(w, nil, req)
				}
			}, ""
		}, map[string]bool{"m": true}},
		{"Mimir, every label answered, a sample failing", func(t *testing.T) (handlerFunc, string) {
			b := newMimir(t)
			return func(w http.ResponseWriter, r *http.Request, req *request) {
				if req.key() == "values id" {
					writeText(w, http.StatusServiceUnavailable, "busy")
					return
				}
				b.handle(w, r, req)
			}, "/prometheus"
		}, map[string]bool{"big_total": false, "http_requests_total": false, "up": false}},
		{"Mimir, a label left out", func(t *testing.T) (handlerFunc, string) {
			b := newMimir(t)
			b.omit = "code"
			return b.handle, "/prometheus"
		}, map[string]bool{"big_total": false, "http_requests_total": true, "up": false}},
		{"Mimir, label names cut", func(t *testing.T) (handlerFunc, string) {
			b := newMimir(t)
			b.metrics = map[string][]map[string]string{"wide": {wideLabels}, "up": {{"job": "a"}}}
			return b.handle, "/prometheus"
		}, map[string]bool{"wide": true, "up": false}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			handler, prefix := tt.handler(t)
			f := newFake(t, prefix, handler)
			sink := newSink()

			// Act
			_, err := newTestSource(t, f.URL+prefix, withTenant("t1")).Stream(context.Background(), sink)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]bool{}
			for _, s := range sink.summaries {
				got[s.Metric] = s.Partial
			}
			if !maps.Equal(got, tt.want) {
				t.Errorf("partial = %v; want %v", got, tt.want)
			}
		})
	}
}
