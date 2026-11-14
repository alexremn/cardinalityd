package promapi

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
)

func TestStream_MimirDiscoveryFailures(t *testing.T) {
	tests := []struct {
		name     string
		base     string
		tenant   string
		metrics  []string
		wrap     func(w http.ResponseWriter, req *request) bool
		wantErr  string
		wantWarn string
	}{
		{name: "no tenant", base: "/prometheus",
			wantErr: `GET /prometheus/api/v1/cardinality/label_values: HTTP 401: the backend needs a tenant: pass --header "X-Scope-OrgID: <tenant>"`},
		{name: "no tenant with named metrics", base: "/prometheus", metrics: []string{"up"},
			wantErr: `HTTP 401: the backend needs a tenant: pass --header "X-Scope-OrgID: <tenant>"`},
		{name: "base URL without the prefix", base: "", tenant: "t1",
			wantErr: "GET /api/v1/cardinality/label_values: HTTP 404 Not Found (Grafana Mimir serves the Prometheus API under /prometheus"},
		{name: "ranking failing", base: "/prometheus", tenant: "t1", wrap: failing(http.StatusServiceUnavailable, "card values __name__"),
			wantErr: "GET /prometheus/api/v1/cardinality/label_values: HTTP 503 Service Unavailable"},
		{name: "ranking failing with named metrics", base: "/prometheus", tenant: "t1", metrics: []string{"up"},
			wrap: failing(http.StatusServiceUnavailable, "card values __name__"),
			wantWarn: "Grafana Mimir's cardinality API failed, analysing the named metrics with the series API: " +
				"GET /prometheus/api/v1/cardinality/label_values: HTTP 503 Service Unavailable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := serve(t, newMimir(t), tt.wrap)
			mod := func(o *Options) { o.Metrics = tt.metrics }
			if tt.tenant != "" {
				mod = both(withTenant(tt.tenant), mod)
			}

			// Act
			stats, sink, err := streamModel(t, f, tt.base, mod)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v; want %q", err, tt.wantErr)
				}
				if stats.Backend != BackendMimir || sink.calls != 0 {
					t.Errorf("stats = %+v, sink calls %d", stats, sink.calls)
				}
				return
			}
			if err != nil || !slices.Equal(stats.Warnings, []string{tt.wantWarn}) {
				t.Fatalf("Stream = %v, warnings %q; want %q", err, stats.Warnings, tt.wantWarn)
			}
			if !slices.Equal(sink.log, []string{"series up", "end up"}) {
				t.Errorf("sink calls = %q; want the series strategy", sink.log)
			}
		})
	}
}

func TestMimirTopN(t *testing.T) {
	for topK, want := range map[int]int{0: 100, 10: 100, 150: 150, 500: 500, 501: 500, 100000: 500} {
		if got := mimirTopN(topK); got != want {
			t.Errorf("mimirTopN(%d) = %d; want %d", topK, got, want)
		}
	}
}

func TestCardinalityTop_CapsAndCleansAHostileList(t *testing.T) {
	list := []cardinalityValue{{"b", 1}, {"", 9}, {"a", 1}, {"b", 7}, {"c", 3}}

	got := cardinalityTop(list, 4)

	want := []source.ValueCount{{Value: "a", Series: 1}, {Value: "b", Series: 1}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("cardinalityTop = %+v; want %+v", got, want)
	}
}

func TestStream_MimirBoundsServerLabelNames(t *testing.T) {
	// Arrange: a label name far longer than any warning may quote.
	long := strings.Repeat("l\x1b", 2000)
	b := newMimir(t)
	b.metrics = map[string][]map[string]string{"m": {{long: "v"}}}
	b.omit = long
	f := serve(t, b, nil)

	// Act
	stats, _, err := streamModel(t, f, "/prometheus", withTenant("t1"))

	// Assert
	if err != nil || len(stats.Warnings) != 1 {
		t.Fatalf("Stream = %v, warnings %q", err, stats.Warnings)
	}
	if w := stats.Warnings[0]; len(w) > 2*maxServerText+200 || strings.ContainsRune(w, '\x1b') {
		t.Errorf("warning is %d bytes or carries control characters: %.120q", len(w), w)
	}
}
