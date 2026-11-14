package promapi

import (
	"context"
	"slices"
	"testing"
)

func TestTSDBLimit(t *testing.T) {
	tests := []struct {
		name string
		opts Options
		want int
	}{
		{"all metrics", Options{}, 10000},
		{"top 20", Options{Limit: 20}, 20},
		{"exactly the maximum", Options{Limit: 10000}, 10000},
		{"above the maximum", Options{Limit: 20000}, 10000},
		{"named metrics need detection only", Options{Limit: 50, Metrics: []string{"a"}}, 10},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tsdbLimit(&tt.opts); got != tt.want {
				t.Errorf("tsdbLimit = %d; want %d", got, tt.want)
			}
		})
	}
}

func TestStream_TSDBQueryUsesBothLimitParameters(t *testing.T) {
	f := promFake(t, "", nil)
	s := newTestSource(t, f.URL, func(o *Options) { o.Limit = 20000 })

	_, _ = s.Stream(context.Background(), newSink())

	reqs := f.requests()
	if len(reqs) < 2 || reqs[1].Query.Encode() != "limit=10000&topN=10000" {
		t.Fatalf("tsdb query = %v", reqs[1].Query)
	}
}

func TestSelectTargets(t *testing.T) {
	counts := []nameCount{
		{"b", 5}, {"a", 5}, {"", 100}, {"c", 9}, {"d", 1}, {"c", 2}, {"e", 0},
	}
	tests := []struct {
		name string
		opts Options
		want []target
	}{
		{"all, by count desc then name, empty and duplicate names skipped", Options{},
			[]target{{"c", 9}, {"a", 5}, {"b", 5}, {"d", 1}, {"e", 0}}},
		{"top two breaks the tie by name", Options{Limit: 2}, []target{{"c", 9}, {"a", 5}}},
		{"limit above the list", Options{Limit: 50}, []target{{"c", 9}, {"a", 5}, {"b", 5}, {"d", 1}, {"e", 0}}},
		{"named metrics keep their order and look up the count", Options{Limit: 1, Metrics: []string{"d", "zzz", "c"}},
			[]target{{"d", 1}, {"zzz", 0}, {"c", 9}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := selectTargets(&tt.opts, counts, tsdbLimit(&tt.opts))

			// Assert
			if !slices.Equal(got, tt.want) {
				t.Errorf("selectTargets = %v; want %v", got, tt.want)
			}
		})
	}
}

func TestSelectTargets_CapsAHostileList(t *testing.T) {
	counts := make([]nameCount, 20000)
	for i := range counts {
		counts[i] = nameCount{Name: "m" + string(rune('a'+i%26)) + string(rune(i)), Value: uint64(i)}
	}

	got := selectTargets(&Options{}, counts, maxTSDBLimit)

	if len(got) != maxTSDBLimit {
		t.Fatalf("selected %d metrics; want at most %d", len(got), maxTSDBLimit)
	}
}

func TestDetect(t *testing.T) {
	total := uint64(7)
	tests := []struct {
		name        string
		st          tsdbStatus
		version     string
		wantBackend string
		wantTotal   uint64
	}{
		{"head stats", tsdbStatus{HeadStats: &headStats{NumSeries: 3}, TotalSeries: &total}, "3.16.0", BackendPrometheus, 3},
		{"head stats without a version", tsdbStatus{HeadStats: &headStats{NumSeries: 3}}, "", BackendPrometheus, 3},
		{"head stats and major version 0", tsdbStatus{HeadStats: &headStats{NumSeries: 3}}, "0.42.5", BackendThanos, 3},
		{"a version starting with 0 but not major 0", tsdbStatus{HeadStats: &headStats{NumSeries: 3}}, "03.1", BackendPrometheus, 3},
		{"total series", tsdbStatus{TotalSeries: &total}, "2.24.0", BackendVictoriaMetrics, 7},
		{"total series with version 0", tsdbStatus{TotalSeries: &total}, "0.1", BackendVictoriaMetrics, 7},
		{"neither", tsdbStatus{}, "0.42.5", "", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			backend, got := detect(&tt.st, tt.version)
			if backend != tt.wantBackend || got != tt.wantTotal {
				t.Errorf("detect = %q, %d; want %q, %d", backend, got, tt.wantBackend, tt.wantTotal)
			}
		})
	}
}
