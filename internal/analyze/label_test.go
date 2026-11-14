package analyze

import (
	"fmt"
	"math"
	"slices"
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
)

func feed(l *labelAcc, cfg *config, values ...string) {
	for _, v := range values {
		l.add(v, cfg)
	}
}

func TestLabel_ExactStatsRankTopWithTieOrder(t *testing.T) {
	cfg := newConfig(Options{TopK: 3, SampleSize: 10})
	l := newLabelAcc()

	feed(l, cfg, "b", "d", "a", "b", "c", "d", "a", "d")
	got := l.stats("code", cfg)

	wantTop := []source.ValueCount{{Value: "d", Series: 3}, {Value: "a", Series: 2}, {Value: "b", Series: 2}}
	if got.Name != "code" || got.Series != 8 || got.Distinct != 4 || !got.Exact {
		t.Fatalf("stats = %+v, want name code, 8 series, 4 distinct, exact", got)
	}
	if !slices.Equal(got.Top, wantTop) {
		t.Fatalf("Top = %v, want %v", got.Top, wantTop)
	}
	if want := exactEntropy([]uint64{1, 2, 2, 3}); math.Abs(got.EntropyBits-want) > entropyTolerance {
		t.Fatalf("EntropyBits = %v, want %v", got.EntropyBits, want)
	}
	if want := got.EntropyBits / 3; math.Abs(got.EntropyScore-want) > entropyTolerance {
		t.Fatalf("EntropyScore = %v, want %v", got.EntropyScore, want)
	}
	if want := []string{"a", "b", "c", "d"}; !slices.Equal(got.Sample, want) {
		t.Fatalf("Sample = %v, want %v", got.Sample, want)
	}
}

func TestLabel_StaysExactAtExactLimit(t *testing.T) {
	cfg := newConfig(Options{ExactLimit: 5})
	l := newLabelAcc()

	feed(l, cfg, distinctValues(5)...)
	feed(l, cfg, distinctValues(5)...)
	got := l.stats("id", cfg)

	if !got.Exact || got.Distinct != 5 || got.Series != 10 {
		t.Fatalf("stats = %+v, want exact with 5 distinct over 10 series", got)
	}
}

func TestLabel_OneMoreDistinctSwitchesToSketchKeepingCounts(t *testing.T) {
	cfg := newConfig(Options{ExactLimit: 5, TopK: 10})
	l := newLabelAcc()
	feed(l, cfg, "v0", "v0", "v0", "v1", "v1", "v2", "v3", "v4")

	feed(l, cfg, "v5")
	got := l.stats("id", cfg)

	if got.DistinctExact {
		t.Error("DistinctExact = true for a sketched label: its count is a HyperLogLog estimate")
	}
	if got.Exact || l.sketch == nil || l.exact.index != nil {
		t.Fatalf("Exact = %v, sketch %v, exact map %v: want switched to sketch", got.Exact, l.sketch != nil, l.exact.index != nil)
	}
	wantTop := []source.ValueCount{
		{Value: "v0", Series: 3}, {Value: "v1", Series: 2},
		{Value: "v2", Series: 1}, {Value: "v3", Series: 1}, {Value: "v4", Series: 1}, {Value: "v5", Series: 1},
	}
	if !slices.Equal(got.Top, wantTop) {
		t.Fatalf("Top = %v, want %v", got.Top, wantTop)
	}
	if got.Distinct != 6 || got.Series != 9 {
		t.Fatalf("Distinct = %d, Series = %d, want 6 and 9", got.Distinct, got.Series)
	}
}

func TestLabel_SketchDistinctIsClampedToKnownBounds(t *testing.T) {
	cfg := newConfig(Options{ExactLimit: 10})
	tests := []struct {
		name   string
		values []string
	}{
		{name: "just above the limit", values: distinctValues(11)},
		{name: "many values", values: distinctValues(5_000)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := newLabelAcc()

			feed(l, cfg, tt.values...)
			got := l.stats("id", cfg)

			if got.Distinct < 11 || got.Distinct > uint64(len(tt.values)) {
				t.Fatalf("Distinct = %d, want within [11, %d]", got.Distinct, len(tt.values))
			}
		})
	}
}

func TestLabel_SketchEntropyTakesUnreliableValuesFromSample(t *testing.T) {
	cfg := newConfig(Options{ExactLimit: 2})
	cfg.capacity = 2
	l := newLabelAcc()

	// With two counters, c, d and e evict each other: only a's guaranteed
	// count (6) exceeds N/capacity = 5. The other values come from the
	// sample, whose counts are exact, so the estimate is exact here.
	feed(l, cfg, "a", "a", "a", "a", "a", "a", "b", "c", "d", "e")
	got := l.stats("id", cfg)

	if want := exactEntropy([]uint64{6, 1, 1, 1, 1}); math.Abs(got.EntropyBits-want) > entropyTolerance {
		t.Fatalf("EntropyBits = %v, want %v", got.EntropyBits, want)
	}
	if want := []source.ValueCount{{Value: "a", Series: 6}, {Value: "e", Series: 4}}; !slices.Equal(got.Top, want) {
		t.Fatalf("Top = %v, want %v (Space-Saving counts)", got.Top, want)
	}
}

func TestLabel_SketchEntropyIsExactWhenCountersAreReliable(t *testing.T) {
	cfg := newConfig(Options{ExactLimit: 2, TopK: 1})
	l := newLabelAcc()

	feed(l, cfg, "a", "a", "a", "b", "c")
	got := l.stats("id", cfg)

	// All counters are exact (err 0) and cover every series, so the estimate
	// equals the exact entropy of [3,1,1].
	if want := exactEntropy([]uint64{3, 1, 1}); math.Abs(got.EntropyBits-want) > entropyTolerance {
		t.Fatalf("EntropyBits = %v, want %v", got.EntropyBits, want)
	}
	if want := []source.ValueCount{{Value: "a", Series: 3}}; !slices.Equal(got.Top, want) {
		t.Fatalf("Top = %v, want %v", got.Top, want)
	}
}

func distinctValues(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprint("v", i)
	}
	return out
}
