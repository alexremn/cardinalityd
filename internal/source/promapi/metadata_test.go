package promapi

import (
	"context"
	"errors"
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
	if query != "limit=10000&partial_response=false" {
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
		for range metadataBodyLimit>>20 + 1 {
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
	// Arrange
	body := `{"status":"success","data":{` +
		`"prometheus_http_requests_total":[{"type":"unknown"}],` +
		`"prometheus_http_response_size_bytes":[{"type":"Histogram"}],` +
		`"prometheus_http_requests":[{"type":"COUNTER"}],` +
		`"prometheus_http_response_size_bytes_bucket":[]}}`

	// Act
	stats, _ := metadataRun(t, replyWith(ok(body)))

	// Assert
	if stats.MetricTypes != nil {
		t.Errorf("types = %v; want none from unknown type strings", stats.MetricTypes)
	}
}

// familiesBody renders a metadata response with the given families first
// and then others up to n families in all.
func familiesBody(n int, first map[string]string) string {
	var b strings.Builder
	b.WriteString(`{"status":"success","data":{`)
	i := 0
	for _, family := range slices.Sorted(maps.Keys(first)) {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`"` + family + `":[{"type":"` + first[family] + `","help":"h","unit":""}]`)
		i++
	}
	for ; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`"other_` + strconv.Itoa(i) + `_total":[{"type":"counter","help":"` + strings.Repeat("x", 50) + `"}]`)
	}
	b.WriteString(`}}`)
	return b.String()
}

func TestStream_MetadataSubsetBoundary(t *testing.T) {
	selected := map[string]string{"prometheus_http_requests_total": "counter", "prometheus_http_response_size_bytes": "histogram"}
	tests := []struct {
		name     string
		families int
		want     map[string]string
	}{
		{"just under the limit", maxMetadataFamilies - 1, map[string]string{
			"prometheus_http_requests_total":             source.TypeCounter,
			"prometheus_http_response_size_bytes_bucket": source.TypeHistogram,
		}},
		{"at the limit: possibly a subset, so no types", maxMetadataFamilies, nil},
		{"a server ignoring the limit", 3 * maxMetadataFamilies, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			stats, keys := metadataRun(t, replyWith(ok(familiesBody(tt.families, selected))))

			// Assert: no warning either way, and the run goes on.
			if !maps.Equal(stats.MetricTypes, tt.want) || len(stats.Warnings) != 0 || len(keys) != 5 {
				t.Errorf("types = %v, warnings %q, calls %q; want %v", stats.MetricTypes, stats.Warnings, keys, tt.want)
			}
		})
	}
}

func TestDecodeMetadata_RetainsOnlyTheCandidates(t *testing.T) {
	// Arrange: far more families than selected.
	keep := candidateFamilies([]target{{name: "a_total"}, {name: "h_bucket"}, {name: "g"}})
	body := familiesBody(maxMetadataFamilies-1, map[string]string{"a": "counter", "h": "histogram", "g": "gauge", "z": "gauge"})

	// Act
	got, err := decodeMetadata(newBoundedReader(strings.NewReader(body), metadataBodyLimit, maxValueBytes), keep)

	// Assert
	want := map[string]string{"a": "counter", "h": "histogram", "g": "gauge"}
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("decodeMetadata = %v, %v; want only the candidates %v", got, err, want)
	}
}

func TestCandidateFamilies(t *testing.T) {
	got := candidateFamilies([]target{
		{name: "x_bucket"}, {name: "y_gcount"}, {name: "z_created"}, {name: "w_info"},
		{name: "plain"}, {name: "a_b_total"}, {name: "_total"}, {name: "q_seconds"},
	})

	want := map[string]bool{
		"x_bucket": true, "x": true, "y_gcount": true, "y": true, "z_created": true, "z": true,
		"w_info": true, "w": true, "plain": true, "a_b_total": true, "a_b": true, "_total": true, "": true, "q_seconds": true,
	}
	if !maps.Equal(got, want) {
		t.Errorf("candidateFamilies = %v; want %v", got, want)
	}
}

func TestDecodeMetadata(t *testing.T) {
	keep := map[string]bool{"a": true, "b": true}
	tests := []struct {
		name    string
		body    string
		want    map[string]string
		wantErr string
	}{
		{name: "agreeing duplicates", body: `{"status":"success","data":{"a":[{"type":"counter","help":"x"},{"type":"counter","help":"y"}]}}`,
			want: map[string]string{"a": "counter"}},
		{name: "conflicting entries have no type, whatever their order",
			body: `{"status":"success","data":{"a":[{"type":"counter"},{"type":"gauge"},{"type":"counter"}],"b":[{"type":"gauge"},{"type":"counter"}]}}`,
			want: map[string]string{"a": "", "b": ""}},
		{name: "a family listed twice must agree with itself",
			body: `{"status":"success","data":{"a":[{"type":"counter"}],"b":[{"type":"gauge"}],"a":[{"type":"gauge"}],"b":[{"type":"gauge"}]}}`,
			want: map[string]string{"a": "", "b": "gauge"}},
		{name: "VictoriaMetrics spelling", body: `{"status":"success","data":{"a":[{"type":"gauge histogram"}]}}`,
			want: map[string]string{"a": "gaugehistogram"}},
		{name: "unknown and miscased types are no type", body: `{"status":"success","data":{"a":[{"type":"unknown"}],"b":[{"type":"Counter"}]}}`,
			want: map[string]string{"a": "", "b": ""}},
		{name: "one unknown entry spoils agreement", body: `{"status":"success","data":{"a":[{"type":"counter"},{"type":"unknown"}]}}`,
			want: map[string]string{"a": ""}},
		{name: "no entries, null entries, entry without type",
			body: `{"status":"success","data":{"a":[],"b":null,"c":[{"help":"x"}]}}`, want: map[string]string{"a": "", "b": ""}},
		{name: "status after data", body: `{"data":{"a":[{"type":"counter"}]},"status":"success","warnings":["w"]}`,
			want: map[string]string{"a": "counter"}},
		{name: "data null", body: `{"status":"success","data":null}`, want: map[string]string{}},
		{name: "Thanos over Receive", body: `{"status":"success","data":{}}`, want: map[string]string{}},
		{name: "status error", body: `{"status":"error","errorType":"bad_data","error":"x"}`, wantErr: `API status "error"`},
		{name: "status missing", body: `{"data":{"a":[{"type":"counter"}]}}`, wantErr: `API status ""`},
		{name: "status not a string", body: `{"status":1}`, wantErr: "status"},
		{name: "not an object", body: `[]`, wantErr: "expected {"},
		{name: "empty body", body: ``, wantErr: "unexpected EOF"},
		{name: "data not an object", body: `{"status":"success","data":[]}`, wantErr: "data: expected {"},
		{name: "family not an array", body: `{"status":"success","data":{"a":"counter"}}`, wantErr: "family 1: expected array"},
		{name: "entry not an object", body: `{"status":"success","data":{"a":["counter"]}}`, wantErr: "entry 0: expected {"},
		{name: "type not a string", body: `{"status":"success","data":{"a":[{"type":1}]}}`, wantErr: "type"},
		{name: "skipped family malformed", body: `{"status":"success","data":{"z":[{"type":}]}}`, wantErr: "family 1: missing value"},
		{name: "cut in an entry", body: `{"status":"success","data":{"a":[{"type":"coun`, wantErr: "family 1: entry 0: type: unexpected EOF"},
		{name: "cut between entries", body: `{"status":"success","data":{"a":[{"type":"counter"},`, wantErr: "family 1: entry 1: unexpected end"},
		{name: "cut in data", body: `{"status":"success","data":{"a":[]`, wantErr: "unexpected end"},
		{name: "cut at the end", body: `{"status":"success","data":{}`, wantErr: "unexpected end"},
		{name: "unclosed entry list", body: `{"status":"success","data":{"a":[{"type":"counter"}}}`, wantErr: "family 1: invalid character '}' after array element"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := decodeMetadata(newBoundedReader(strings.NewReader(tt.body), metadataBodyLimit, maxValueBytes), keep)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v; want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || !maps.Equal(got, tt.want) {
				t.Errorf("decodeMetadata = %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

func TestDecodeMetadata_OneOversizedFamily(t *testing.T) {
	// Arrange: a skipped family bigger than one JSON value may be.
	body := `{"status":"success","data":{"z":[{"help":"` + strings.Repeat("x", 2*maxValueBytes) + `"}],"a":[{"type":"counter"}]}}`

	// Act
	_, err := decodeMetadata(newBoundedReader(strings.NewReader(body), metadataBodyLimit, maxValueBytes), map[string]bool{"a": true})

	// Assert
	if !errors.Is(err, errTooLarge) {
		t.Fatalf("err = %v; want errTooLarge", err)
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
