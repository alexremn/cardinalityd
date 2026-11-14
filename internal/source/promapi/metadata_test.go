package promapi

import (
	"context"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
)

// Metadata response shapes as served by prom/prometheus:v3.16.0 and
// victoriametrics/victoria-metrics:v1.156.0 (help texts shortened).
const (
	promMetadata = `{"status":"success","data":{"prometheus_http_requests_total":[{"type":"counter","unit":"","help":"Counter of HTTP requests."}],` +
		`"prometheus_http_response_size_bytes":[{"type":"histogram","unit":"","help":"Histogram of response size for HTTP requests."}],` +
		`"go_goroutines":[{"type":"gauge","unit":"","help":"Number of goroutines."}]}}`
	vmMetadata = `{"status":"success","data": {"probe_big_total": [{"type":"counter","help":"Requests."}],"probe_small": [{"type":"gauge histogram","help":""}]}}`
)

// metadataRun streams the two metrics of promTSDB with the given metadata
// reply and returns the stats and the calls made.
func metadataRun(t *testing.T, metadata handlerFunc) (stats source.Stats, calls []string) {
	t.Helper()
	serve := replay(map[string]reply{
		"buildinfo":                             ok(promBuildInfo),
		"tsdb":                                  ok(promTSDB),
		"series prometheus_http_requests_total": ok(seriesBody(numbered("prometheus_http_requests_total", 2)...)),
		"series prometheus_http_response_size_bytes_bucket": ok(seriesBody(numbered("prometheus_http_response_size_bytes_bucket", 1)...)),
	})
	f := newFake(t, "", func(w http.ResponseWriter, r *http.Request, req *request) {
		if req.key() == "metadata" && metadata != nil {
			metadata(w, r, req)
			return
		}
		serve(w, r, req)
	})
	stats, err := newTestSource(t, f.URL, func(o *Options) { o.Limit = 2; o.Concurrency = 1 }).Stream(context.Background(), newSink())
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	return stats, f.keys()
}

func replyWith(rep reply) handlerFunc {
	return func(w http.ResponseWriter, _ *http.Request, _ *request) {
		w.WriteHeader(rep.status)
		_, _ = io.WriteString(w, rep.body)
	}
}

func TestStream_MetricTypesFromMetadata(t *testing.T) {
	// Arrange
	var query string
	metadata := func(w http.ResponseWriter, r *http.Request, req *request) {
		query = req.Query.Encode()
		replyWith(ok(promMetadata))(w, r, req)
	}

	// Act
	stats, keys := metadataRun(t, metadata)

	// Assert
	want := map[string]string{
		"prometheus_http_requests_total":             source.TypeCounter,
		"prometheus_http_response_size_bytes_bucket": source.TypeHistogram,
	}
	if !maps.Equal(stats.MetricTypes, want) || len(stats.Warnings) != 0 {
		t.Errorf("types = %v, warnings %q; want %v", stats.MetricTypes, stats.Warnings, want)
	}
	if query != "limit=10000&limit_per_metric=1" {
		t.Errorf("metadata query = %q", query)
	}
	// After discovery, before any per-metric call: never more in flight than
	// the workers would send.
	wantKeys := []string{"buildinfo", "tsdb", "metadata",
		"series prometheus_http_requests_total", "series prometheus_http_response_size_bytes_bucket"}
	if !slices.Equal(keys, wantKeys) {
		t.Errorf("calls = %q; want %q", keys, wantKeys)
	}
}

func TestStream_MetadataFailuresAreSilent(t *testing.T) {
	oversized := func(w http.ResponseWriter, _ *http.Request, _ *request) {
		_, _ = io.WriteString(w, `{"status":"success","data":{"prometheus_http_requests_total":[{"type":"counter","help":"`)
		chunk := strings.Repeat("x", 1<<20)
		for range smallBodyLimit>>20 + 1 {
			if _, err := io.WriteString(w, chunk); err != nil {
				return
			}
		}
		_, _ = io.WriteString(w, `"}]}}`)
	}
	tests := []struct {
		name     string
		metadata handlerFunc
	}{
		{"absent", replyWith(reply{http.StatusNotFound, promNotFound})},
		{"api error", replyWith(reply{http.StatusBadRequest, `{"status":"error","errorType":"bad_data","error":"invalid limit"}`})},
		{"malformed", replyWith(ok(`{"status":"success","data":{"prometheus_http_requests_total":"counter"}}`))},
		{"truncated", replyWith(ok(`{"status":"success","data":{"prometheus_http_requests_total":[{"type":"coun`))},
		{"not an object", replyWith(ok(`{"status":"success","data":[]}`))},
		{"oversized", oversized},
		{"empty", replyWith(ok(`{"status":"success","data":{}}`))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			stats, keys := metadataRun(t, tt.metadata)

			// Assert: the field is informational, like the version.
			if stats.MetricTypes != nil || len(stats.Warnings) != 0 {
				t.Errorf("types = %v, warnings %q; want neither", stats.MetricTypes, stats.Warnings)
			}
			if len(keys) != 5 {
				t.Errorf("calls = %q; want the run to go on", keys)
			}
		})
	}
}

func TestStream_MetadataTypesAreChecked(t *testing.T) {
	// Arrange: VictoriaMetrics spells one type with a space.
	body := `{"status":"success","data":{` +
		`"prometheus_http_requests_total":[{"type":"unknown"}],` +
		`"prometheus_http_response_size_bytes":[{"type":"gauge histogram"}],` +
		`"prometheus_http_requests":[{"type":"COUNTER"}],` +
		`"prometheus_http_response_size_bytes_bucket":[]}}`

	// Act
	stats, _ := metadataRun(t, replyWith(ok(body)))

	// Assert
	if stats.MetricTypes != nil {
		t.Errorf("types = %v; want none from unknown type strings", stats.MetricTypes)
	}
}

func TestStream_MetadataKeepsOnlyTheSelectedMetrics(t *testing.T) {
	// Arrange: a server that ignores limit and lists far more families.
	var b strings.Builder
	b.WriteString(`{"status":"success","data":{"prometheus_http_requests_total":[{"type":"counter"},{"type":"gauge"}]`)
	for i := range 2 * maxMetadataFamilies {
		b.WriteString(`,"other_` + strconv.Itoa(i) + `_total":[{"type":"counter"}]`)
	}
	b.WriteString(`}}`)

	// Act
	stats, _ := metadataRun(t, replyWith(ok(b.String())))

	// Assert
	want := map[string]string{"prometheus_http_requests_total": source.TypeCounter}
	if !maps.Equal(stats.MetricTypes, want) {
		t.Errorf("types = %v; want only the selected metric, with its first type", stats.MetricTypes)
	}
}

func TestStream_VictoriaMetricsMetadata(t *testing.T) {
	// Arrange
	replies := vmReplies()
	replies["metadata"] = ok(vmMetadata)
	f := newFake(t, "", replay(replies))

	// Act
	stats, err := newTestSource(t, f.URL, func(o *Options) { o.Limit = 1 }).Stream(context.Background(), newSink())

	// Assert
	if err != nil || stats.MetricTypes["probe_big_total"] != source.TypeCounter || len(stats.MetricTypes) != 1 {
		t.Errorf("types = %v, err %v", stats.MetricTypes, err)
	}
	if got := f.keys()[:4]; !slices.Equal(got, []string{"buildinfo", "tsdb", "metadata", "tsdb probe_big_total"}) {
		t.Errorf("calls = %q", got)
	}
}

func TestStream_NoMetadataCallWithoutMetrics(t *testing.T) {
	empty := `{"status":"success","data":{"headStats":{"numSeries":0},"seriesCountByMetricName":[]}}`
	f := newFake(t, "", replay(map[string]reply{"buildinfo": ok(promBuildInfo), "tsdb": ok(empty), "metadata": ok(promMetadata)}))

	stats, err := newTestSource(t, f.URL, nil).Stream(context.Background(), newSink())

	if err != nil || stats.MetricTypes != nil || !slices.Equal(f.keys(), []string{"buildinfo", "tsdb"}) {
		t.Errorf("Stream = %+v, %v; calls %q", stats, err, f.keys())
	}
}
