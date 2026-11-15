package promapi

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/alexremn/cardinalityd/internal/source"
)

// Captured from quay.io/thanos/thanos:v0.42.5 (Query over a sidecar, and
// Receive's remote-write port); lists shortened.
const (
	thanosBuildInfo = `{"status":"success","data":{"version":"0.42.5","revision":"4f05efee","branch":"HEAD",` +
		`"buildUser":"root@d3becf44eae0","buildDate":"20261027-10:39:37","goVersion":"go1.26.10"}}`
	thanosTSDB = `{"status":"success","data":{"headStats":{"numSeries":114287,"numLabelPairs":112083,"chunkCount":0,` +
		`"minTime":1794693125384,"maxTime":1794693275384},"seriesCountByMetricName":[{"name":"fixture_large_requests_total","value":100000},` +
		`{"name":"fixture_hex_spans_total","value":2000}],"labelValueCountByLabelName":[],` +
		`"memoryInBytesByLabelName":[{"name":"request_id","value":100000}],"seriesCountByLabelValuePair":[{"name":"instance=target:8080","value":114287}]}}`
	thanosTSDBStoreError = `{"status":"success","data":{"headStats":{"numSeries":0,"numLabelPairs":0,"chunkCount":0,"minTime":0,"maxTime":0},` +
		`"seriesCountByMetricName":[],"labelValueCountByLabelName":[],"memoryInBytesByLabelName":[],"seriesCountByLabelValuePair":[]},` +
		`"warnings":["receiving tsdb statistics from status client &{0x313f8349b008}: rpc error: code = InvalidArgument desc = ` +
		`failed to get tsdb status from prometheus: expected 2xx response, got 400"]}`
	thanosPartialError = `{"status":"error","errorType":"execution","error":"proxy Series(): No StoreAPIs available"}`
	receiveTSDB        = `{"status":"success","data":[{"tenant":"research","headStats":{"numSeries":114287,"chunkCount":114287},` +
		`"seriesCountByMetricName":[{"name":"fixture_large_requests_total","value":100000}]}]}`
	cortexNoTenant = "no org id\n"
)

func TestStream_IdentifiesTheBackend(t *testing.T) {
	unknownTSDB := `{"status":"success","data":{"seriesCountByMetricName":[{"name":"m","value":1}]}}`
	mimir := newMimir(t)
	mimirOff := newMimirWithoutAPI(t)
	cortex := newCortex(t)
	tests := []struct {
		name        string
		handler     handlerFunc
		prefix      string
		wantBackend string
		wantVersion string
		wantTotal   uint64
	}{
		{"Prometheus", replay(map[string]reply{"buildinfo": ok(promBuildInfo), "tsdb": ok(promTSDB)}), "", BackendPrometheus, "3.16.0", 579},
		{"Thanos Query", replay(map[string]reply{"buildinfo": ok(thanosBuildInfo), "tsdb": ok(thanosTSDB)}), "", BackendThanos, "0.42.5", 114287},
		{"VictoriaMetrics", replay(map[string]reply{"buildinfo": ok(vmBuildInfo), "tsdb": ok(vmTSDBGlobal)}), "", BackendVictoriaMetrics, "", 40003},
		{"Grafana Mimir", mimir.handle, "/prometheus", BackendMimir, "3.2.5", 305},
		{"Grafana Mimir without the cardinality API", mimirOff.handle, "/prometheus", BackendMimir, "3.2.5", 0},
		{"Cortex cannot be identified", cortex.handle, "/prometheus", "", "", 0},
		{"an unknown TSDB status shape", replay(map[string]reply{"buildinfo": ok(thanosBuildInfo), "tsdb": ok(unknownTSDB)}), "", "", "", 0},
		{"Prometheus' shape without build info could be Thanos", replay(map[string]reply{"tsdb": ok(promTSDB)}), "", "", "", 579},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFake(t, tt.prefix, tt.handler)

			// Act: --limit 0 works everywhere; the replays fail every
			// per-metric call, which does not change what was identified.
			stats, _ := newTestSource(t, f.URL+tt.prefix, withTenant("t1")).Stream(context.Background(), newSink())

			// Assert
			if stats.Backend != tt.wantBackend || stats.BackendVersion != tt.wantVersion || stats.TotalSeries != tt.wantTotal {
				t.Errorf("stats = %+v; want %q %q %d", stats, tt.wantBackend, tt.wantVersion, tt.wantTotal)
			}
		})
	}
}

func TestStream_ThanosExactRequests(t *testing.T) {
	// Arrange
	f := newFake(t, "", replay(map[string]reply{
		"buildinfo":                           ok(thanosBuildInfo),
		"tsdb":                                ok(thanosTSDB),
		"series fixture_large_requests_total": ok(seriesBody(map[string]string{"__name__": "fixture_large_requests_total", "prometheus": "a"})),
		"series fixture_hex_spans_total":      ok(seriesBody(map[string]string{"__name__": "fixture_hex_spans_total", "prometheus": "a"})),
	}))

	// Act
	stats, sink, err := streamModel(t, f, "/", func(o *Options) { o.Concurrency = 1; o.Limit = 2 })

	// Assert
	if err != nil || len(stats.Warnings) != 0 {
		t.Fatalf("Stream = %v, warnings %q", err, stats.Warnings)
	}
	wantKeys := []string{"buildinfo", "tsdb", "metadata", "series fixture_large_requests_total", "series fixture_hex_spans_total"}
	if got := f.keys(); !slices.Equal(got, wantKeys) {
		t.Errorf("calls = %q; want %q", got, wantKeys)
	}
	for _, r := range f.requests()[3:] {
		if r.Form.Get("partial_response") != "false" {
			t.Errorf("%s: form %v lacks partial_response=false", r.key(), r.Form)
		}
	}
	// Complete metrics count what the querier streamed, deduplicated: the
	// TSDB status sum (100000) is never shown for them.
	want := []source.MetricEnd{{Metric: "fixture_large_requests_total", Reported: 100000}, {Metric: "fixture_hex_spans_total", Reported: 2000}}
	if !slices.Equal(sink.ends, want) || len(sink.series) != 2 {
		t.Errorf("ends = %+v, %d series; want %+v", sink.ends, len(sink.series), want)
	}
}

func TestStream_ThanosPartialResponse(t *testing.T) {
	// Arrange: as a querier whose store is down answers: an empty success,
	// unless asked not to accept a partial response.
	f := newFake(t, "", func(w http.ResponseWriter, r *http.Request, req *request) {
		if req.Route != "/api/v1/series" {
			replay(map[string]reply{"buildinfo": ok(thanosBuildInfo), "tsdb": ok(thanosTSDB)})(w, r, req)
			return
		}
		if req.Form.Get("partial_response") == "false" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = io.WriteString(w, thanosPartialError)
			return
		}
		_, _ = io.WriteString(w, `{"status":"success","data":[]}`)
	})

	// Act
	stats, sink, err := streamModel(t, f, "", func(o *Options) { o.Concurrency = 1; o.Limit = 2 })

	// Assert: both metrics failed and say so, and keep their listed counts.
	if err == nil || !strings.Contains(err.Error(), "HTTP 422: execution: proxy Series(): No StoreAPIs available") {
		t.Fatalf("err = %v; want the store failure", err)
	}
	want := []source.MetricEnd{
		{Metric: "fixture_large_requests_total", Truncated: true, Reported: 100000},
		{Metric: "fixture_hex_spans_total", Truncated: true, Reported: 2000},
	}
	if !slices.Equal(sink.ends, want) || len(stats.Warnings) != 2 {
		t.Errorf("ends = %+v, warnings %q; want %+v", sink.ends, stats.Warnings, want)
	}
}

func TestStream_TSDBStatusWithWarningsIsFailed(t *testing.T) {
	tests := []struct {
		name    string
		metrics []string
		wantErr string
	}{
		{"without metrics", nil, "TSDB status unavailable, so the metrics must be named explicitly: TSDB status: " +
			"the response has 1 warnings, so its numbers are not used; the first: receiving tsdb statistics from status client &{0x313f8349b008}"},
		{"with metrics", []string{"up"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFake(t, "", replay(map[string]reply{
				"buildinfo": ok(thanosBuildInfo),
				"tsdb":      ok(thanosTSDBStoreError),
				"series up": ok(seriesBody(map[string]string{"__name__": "up", "job": "a"})),
			}))

			// Act
			stats, sink, err := streamModel(t, f, "", func(o *Options) { o.Metrics = tt.metrics })

			// Assert: the zeroed numbers next to the warning are not used.
			if tt.wantErr != "" {
				if err == nil || !strings.HasPrefix(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v\nwant  %s", err, tt.wantErr)
				}
				return
			}
			if err != nil || stats.TotalSeries != 0 || len(stats.Warnings) != 1 ||
				!strings.Contains(stats.Warnings[0], "analysing the named metrics with the series API: TSDB status: the response has 1 warnings") {
				t.Errorf("Stream = %+v, %v", stats, err)
			}
			if !slices.Equal(sink.log, []string{"series up", "end up"}) {
				t.Errorf("sink = %q", sink.log)
			}
		})
	}
}

func TestStream_ThanosReceiveIsRefused(t *testing.T) {
	for _, metrics := range [][]string{nil, {"up"}} {
		// Arrange: Receive's remote-write port serves the status and nothing else.
		f := newFake(t, "", replay(map[string]reply{"tsdb": ok(receiveTSDB)}))

		// Act
		_, sink, err := streamModel(t, f, "", func(o *Options) { o.Metrics = metrics })

		// Assert
		if err == nil || !strings.Contains(err.Error(), "Thanos Receive has no query API and is not supported: point the tool at Thanos Query instead") {
			t.Errorf("metrics %q: err = %v", metrics, err)
		}
		if got := f.keys(); !slices.Equal(got, []string{"buildinfo", "tsdb"}) || sink.calls != 0 {
			t.Errorf("calls = %q, sink calls %d", got, sink.calls)
		}
	}
}

func TestStream_TenantErrorFromAnyBackend(t *testing.T) {
	// Arrange: a backend that wants a tenant before anything else.
	f := newFake(t, "", replay(map[string]reply{"buildinfo": {http.StatusUnauthorized, cortexNoTenant}, "tsdb": {http.StatusUnauthorized, cortexNoTenant}}))

	// Act
	_, _, err := streamModel(t, f, "", func(o *Options) { o.Metrics = []string{"up"} })

	// Assert
	want := `TSDB status: GET /api/v1/status/tsdb: HTTP 401: the backend needs a tenant: pass --header "X-Scope-OrgID: <tenant>"`
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v\nwant  %s", err, want)
	}
}

func TestStream_BaseURLWithTrailingSlashes(t *testing.T) {
	for base, wantPrefix := range map[string]string{"/": "", "//": "", "/prom/": "/prom", "/prom//": "/prom", "//prom": "/prom"} {
		t.Run(base, func(t *testing.T) {
			// Arrange: a doubled slash would be redirected, and redirects are refused.
			f := promFake(t, wantPrefix, map[string]string{"prometheus_http_requests_total": promSeriesTruncated})

			// Act
			_, _, err := streamModel(t, f, base, func(o *Options) { o.Limit = 1 })

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range f.requests() {
				if strings.Contains(r.EscapedPath, "//") || !strings.HasPrefix(r.EscapedPath, wantPrefix+"/api/v1/") {
					t.Errorf("path %q; want it under %q without //", r.EscapedPath, wantPrefix)
				}
			}
			if len(f.requests()) != 4 {
				t.Errorf("calls = %q", f.keys())
			}
		})
	}
}

func TestStream_HostileTSDBWarningIsSanitised(t *testing.T) {
	// Arrange
	hostile := strings.Repeat("\x1b]0;pwned\x07\r\n", 500)
	body := `{"status":"success","data":{"headStats":{"numSeries":0}},"warnings":[` + jsonString(hostile) + `,"second"]}`
	f := newFake(t, "", replay(map[string]reply{"tsdb": ok(body)}))

	// Act
	_, _, err := streamModel(t, f, "", nil)

	// Assert
	if err == nil || strings.IndexFunc(err.Error(), unicode.IsControl) >= 0 || len(err.Error()) > maxErrorText+200 {
		t.Fatalf("err = %.200q (%d bytes); want bounded text without control characters", err, len(err.Error()))
	}
	if !strings.Contains(err.Error(), "the response has 2 warnings") {
		t.Errorf("err = %.200q", err)
	}
}

func TestStream_UnreachableBackend(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	tlsOnly := httptest.NewTLSServer(http.NotFoundHandler())
	defer tlsOnly.Close()
	for _, tt := range []struct{ name, base, cause string }{
		{"connection refused", closed.URL, "connection refused"},
		{"TLS failure", tlsOnly.URL, "certificate"},
	} {
		for _, metrics := range [][]string{nil, {"up"}} {
			t.Run(fmt.Sprintf("%s, metrics %q", tt.name, metrics), func(t *testing.T) {
				// Act
				_, err := newTestSource(t, tt.base, func(o *Options) { o.Metrics = metrics }).Stream(context.Background(), newSink())

				// Assert: about reaching the backend, not about naming metrics.
				if err == nil || !strings.HasPrefix(err.Error(), "cannot reach the backend: ") ||
					!strings.Contains(err.Error(), tt.cause) || strings.Contains(err.Error(), "named") {
					t.Fatalf("err = %v; want the transport failure", err)
				}
			})
		}
	}
}

func TestStream_KeepsWhatBuildInfoSaid(t *testing.T) {
	cortexBuildInfo := `{"status":"success","data":{"version":"1.21.1","revision":"abc","branch":"HEAD"}}`
	tests := []struct {
		name    string
		tsdb    reply
		metrics []string
		wantErr bool
	}{
		{"no TSDB status, named metrics", reply{http.StatusNotFound, promNotFound}, []string{"up"}, false},
		{"no TSDB status, a limit", reply{http.StatusNotFound, promNotFound}, nil, true},
		{"failed TSDB status, named metrics", reply{http.StatusInternalServerError, "oops"}, []string{"up"}, false},
		{"failed TSDB status, no metrics", reply{http.StatusInternalServerError, "oops"}, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFake(t, "", replay(map[string]reply{
				"buildinfo": ok(cortexBuildInfo), "tsdb": tt.tsdb, "series up": ok(seriesBody(numbered("up", 1)...)),
			}))

			// Act
			stats, err := newTestSource(t, f.URL, func(o *Options) { o.Metrics = tt.metrics; o.Limit = 5 }).Stream(context.Background(), newSink())

			// Assert
			if (err != nil) != tt.wantErr || stats.Backend != "" || stats.BackendVersion != "1.21.1" {
				t.Errorf("Stream = %+v, %v; want version 1.21.1 kept, no backend name", stats, err)
			}
		})
	}
}
