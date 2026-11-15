package otlp

import (
	"context"
	"errors"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// seriesInput holds n distinct series, each exported twice.
func seriesInput(n int) string {
	points := make([]string, 0, n)
	for i := range n {
		points = append(points, point(attr("id", str(strconv.Itoa(i)))))
	}
	export := doc([]string{attr("service.name", str("api"))}, noScope, metricOf("m", "gauge", points...))
	return export + "\n" + export
}

func streamCapped(t *testing.T, input string, maxSeries uint64) (*recorder, error) {
	t.Helper()
	src, err := New(Options{Target: "-", Stdin: strings.NewReader(input), MaxSeries: maxSeries})
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	_, err = src.Stream(context.Background(), rec)
	return rec, err
}

func TestStream_SeriesCap(t *testing.T) {
	tests := []struct {
		name      string
		series    int
		maxSeries uint64
		ok        bool
	}{
		{"exactly at the cap, every series repeated", 3, 3, true},
		{"one more than the cap", 4, 3, false},
		{"no cap", 50, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec, err := streamCapped(t, seriesInput(tt.series), tt.maxSeries)

			if tt.ok {
				if err != nil || len(rec.series) != tt.series {
					t.Errorf("error = %v, series = %d; want all %d", err, len(rec.series), tt.series)
				}
				return
			}
			if !errors.Is(err, ErrSeriesLimit) || !strings.Contains(err.Error(), "more than 3 distinct series") {
				t.Errorf("error = %v, want the limit of 3 distinct series", err)
			}
			if len(rec.series) != int(tt.maxSeries) {
				t.Errorf("%d series delivered before the limit, want %d", len(rec.series), tt.maxSeries)
			}
		})
	}
}

// TestBytesPerSeries_CoversTheDuplicateSet measures what the set that
// delivers each series once costs per entry while it grows, as it does
// during a stream, and holds BytesPerSeries above it.
func TestBytesPerSeries_CoversTheDuplicateSet(t *testing.T) {
	b := newBuilder(&recorder{}, 0)
	before := liveHeap()
	worst, worstAt := 0.0, 0
	// Steps of about 6% from 64Ki to 2Mi entries cover several growth cycles
	// of the map; smaller sets cost too little to matter.
	for n, next := 0, 1<<16; n < 1<<21; n++ {
		b.seen[uint64(n)*0x9E3779B97F4A7C15] = struct{}{}
		if n+1 == next {
			if per := float64(liveHeap()-before) / float64(n+1); per > worst {
				worst, worstAt = per, n+1
			}
			next += next / 16
		}
	}
	runtime.KeepAlive(b)

	t.Logf("at most %.1f bytes per distinct series (at %d), allowance %d", worst, worstAt, BytesPerSeries)
	if worst > BytesPerSeries {
		t.Errorf("the set costs %.1f bytes per series at %d entries, more than BytesPerSeries = %d", worst, worstAt, BytesPerSeries)
	}
}

func liveHeap() uint64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

func TestSeriesKey_IsSeededPerRun(t *testing.T) {
	label := tagged{name: "a", value: "1"}
	run, other := newBuilder(&recorder{}, 0), newBuilder(&recorder{}, 0)
	key := func(b *builder) uint64 { return b.metricHash("m") + b.labelHash(label) }

	first, again := key(run), key(run)

	if first != again {
		t.Error("one run hashes the same series differently")
	}
	// Equal by chance once in 2^64 runs.
	if first == key(other) {
		t.Error("two runs hash the same series alike: collisions could be prepared in advance")
	}
}
