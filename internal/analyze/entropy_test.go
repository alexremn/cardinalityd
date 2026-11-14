package analyze

import (
	"math"
	"math/rand/v2"
	"testing"
)

const entropyTolerance = 1e-12

func TestExactEntropy(t *testing.T) {
	tests := []struct {
		name   string
		counts []uint64
		want   float64
	}{
		{name: "no counts", counts: nil, want: 0},
		{name: "only zero counts", counts: []uint64{0, 0}, want: 0},
		{name: "single value", counts: []uint64{7}, want: 0},
		{name: "two equal values", counts: []uint64{1, 1}, want: 1},
		{name: "four equal values", counts: []uint64{3, 3, 3, 3}, want: 2},
		{name: "skewed", counts: []uint64{2, 1, 1}, want: 1.5},
		{name: "zero counts are ignored", counts: []uint64{0, 1, 0, 1}, want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := exactEntropy(tt.counts)

			if math.Abs(got-tt.want) > entropyTolerance {
				t.Fatalf("exactEntropy(%v) = %v, want %v", tt.counts, got, tt.want)
			}
		})
	}
}

func TestHeadTailEntropy(t *testing.T) {
	tests := []struct {
		name     string
		head     []uint64
		n        uint64
		distinct uint64
		want     float64
	}{
		{name: "no series", head: []uint64{3}, n: 0, distinct: 3, want: 0},
		{name: "head covers everything", head: []uint64{3, 3}, n: 6, distinct: 2, want: 1},
		// True distribution [4,1,1,1,1] has entropy 2; a uniform tail matches it.
		{name: "uniform tail", head: []uint64{4}, n: 8, distinct: 5, want: 2},
		{name: "no head", head: nil, n: 8, distinct: 8, want: 3},
		// distinct <= len(head): the tail still counts as one value.
		{name: "tail distinct floors at one", head: []uint64{1}, n: 4, distinct: 1, want: -(0.25*math.Log2(0.25) + 0.75*math.Log2(0.75))},
		{name: "zero head entries are skipped", head: []uint64{4, 0}, n: 8, distinct: 5, want: 2},
		{name: "head larger than n clamps to zero", head: []uint64{5}, n: 4, distinct: 1, want: 0},
		{name: "overestimated distinct clamps to log2 n", head: nil, n: 8, distinct: 100, want: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := headTailEntropy(tt.head, tt.n, tt.distinct)

			if math.Abs(got-tt.want) > entropyTolerance {
				t.Fatalf("headTailEntropy(%v, %d, %d) = %v, want %v", tt.head, tt.n, tt.distinct, got, tt.want)
			}
		})
	}
}

func TestSketchEntropy(t *testing.T) {
	tests := []struct {
		name       string
		head, tail []uint64
		n          uint64
		want       float64
	}{
		{name: "no series", head: []uint64{3}, n: 0, want: 0},
		{name: "head covers everything", head: []uint64{3, 3}, n: 6, want: 1},
		// Eight values of one series each: S = 0, so H = log2(8) whatever
		// the sample holds.
		{name: "all singletons", tail: []uint64{1, 1}, n: 8, want: 3},
		// Four values of two series each, two of them sampled.
		{name: "uniform tail from sample", tail: []uint64{2, 2}, n: 8, want: 2},
		// [4,1,1,1,1]: head 4, sampled tail of ones.
		{name: "head plus tail", head: []uint64{4}, tail: []uint64{1}, n: 8, want: 2},
		{name: "empty sample leaves only the head", head: []uint64{4}, n: 8, want: 3 - 4.0*2/8},
		{name: "head larger than n clamps to zero", head: []uint64{5}, n: 4, want: 0},
		{name: "zero counts are ignored", head: []uint64{0, 4}, tail: []uint64{0, 1}, n: 8, want: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := sketchEntropy(tt.head, tt.tail, tt.n)

			if math.Abs(got-tt.want) > entropyTolerance {
				t.Fatalf("sketchEntropy(%v, %v, %d) = %v, want %v", tt.head, tt.tail, tt.n, got, tt.want)
			}
		})
	}
}

func TestEntropyScore(t *testing.T) {
	tests := []struct {
		name string
		bits float64
		n    uint64
		want float64
	}{
		{name: "no series", bits: 0, n: 0, want: 0},
		{name: "single series", bits: 0, n: 1, want: 0},
		{name: "every series its own value", bits: 1, n: 2, want: 1},
		{name: "half of maximum", bits: 1, n: 4, want: 0.5},
		{name: "above maximum clamps to one", bits: 3, n: 4, want: 1},
		{name: "negative clamps to zero", bits: -1, n: 4, want: 0},
		{name: "NaN maps to zero", bits: math.NaN(), n: 4, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := entropyScore(tt.bits, tt.n)

			if math.Abs(got-tt.want) > entropyTolerance {
				t.Fatalf("entropyScore(%v, %d) = %v, want %v", tt.bits, tt.n, got, tt.want)
			}
		})
	}
}

// Degenerate and adversarial inputs (inconsistent backend summaries, huge
// counts) must never produce NaN or Inf, and must stay inside [0, log2 n].
func TestEntropy_NeverNaNOrInfOrOutOfRange(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	pick := func() uint64 {
		switch r.IntN(5) {
		case 0:
			return 0
		case 1:
			return 1
		case 2:
			return math.MaxUint64 - r.Uint64N(3)
		default:
			return r.Uint64N(1000)
		}
	}
	for range 20_000 {
		head := make([]uint64, r.IntN(5))
		for i := range head {
			head[i] = pick()
		}
		n, distinct := pick(), pick()

		tail := make([]uint64, r.IntN(4))
		for i := range tail {
			tail[i] = pick()
		}

		exact := exactEntropy(head)
		estimate := headTailEntropy(head, n, distinct)
		sketched := sketchEntropy(head, tail, n)
		score := entropyScore(estimate, n)

		var total float64
		for _, c := range head {
			total += float64(c)
		}
		assertEntropyInRange(t, "exactEntropy", exact, total)
		assertEntropyInRange(t, "headTailEntropy", estimate, float64(n))
		assertEntropyInRange(t, "sketchEntropy", sketched, float64(n))
		if math.IsNaN(score) || score < 0 || score > 1 {
			t.Fatalf("entropyScore(%v, %d) = %v, want within [0,1]", estimate, n, score)
		}
	}
}

func assertEntropyInRange(t *testing.T, name string, h, n float64) {
	t.Helper()
	upper := 0.0
	if n > 1 {
		upper = math.Log2(n)
	}
	if math.IsNaN(h) || math.IsInf(h, 0) || h < 0 || h > upper {
		t.Fatalf("%s = %v, want within [0, %v]", name, h, upper)
	}
}
