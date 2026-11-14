package analyze

import (
	"math"
	"os"
	"runtime"
	"testing"
)

// measuredError is the signed relative error, in percent, of the sketch-mode
// entropy per grid cell, measured when the estimator was chosen. The test
// fails when a cell drifts beyond max(1.5x, +0.5 points) of it.
var measuredError = map[string]float64{
	"uniform D=100001 c=1 shuffled":  0,
	"uniform D=100001 c=1 grouped":   0,
	"uniform D=100001 c=5 shuffled":  0,
	"uniform D=100001 c=5 grouped":   0,
	"uniform D=120000 c=1 shuffled":  0,
	"uniform D=120000 c=1 grouped":   0,
	"uniform D=120000 c=5 shuffled":  0,
	"uniform D=120000 c=5 grouped":   0,
	"uniform D=131072 c=1 shuffled":  0,
	"uniform D=131072 c=1 grouped":   0,
	"uniform D=131072 c=5 shuffled":  0,
	"uniform D=131072 c=5 grouped":   0,
	"uniform D=200000 c=1 shuffled":  0,
	"uniform D=200000 c=1 grouped":   0,
	"uniform D=200000 c=5 shuffled":  0,
	"uniform D=200000 c=5 grouped":   0,
	"uniform D=500000 c=1 shuffled":  0,
	"uniform D=500000 c=1 grouped":   0,
	"uniform D=500000 c=5 shuffled":  0,
	"uniform D=500000 c=5 grouped":   0,
	"uniform D=1000000 c=1 shuffled": 0,
	"uniform D=1000000 c=1 grouped":  0,
	"uniform D=1000000 c=5 shuffled": 0,
	"uniform D=1000000 c=5 grouped":  0,
	"zipf s=1.01 N=1000000 shuffled": -0.341,
	"zipf s=1.01 N=1000000 grouped":  -0.341,
	"zipf s=1.01 N=5000000 shuffled": 0.718,
	"zipf s=1.01 N=5000000 grouped":  0.718,
	"zipf s=1.10 N=1000000 shuffled": -0.137,
	"zipf s=1.10 N=1000000 grouped":  -0.137,
	"zipf s=1.10 N=5000000 shuffled": -0.469,
	"zipf s=1.10 N=5000000 grouped":  -0.469,
	"zipf s=1.30 N=5000000 shuffled": 0.156,
	"zipf s=1.30 N=5000000 grouped":  0.156,
	"two-tier N=1000000 shuffled":    -0.019,
	"two-tier N=1000000 grouped":     -0.019,
	"two-tier N=5000000 shuffled":    -0.024,
	"two-tier N=5000000 grouped":     -0.024,
}

// defaultCells run on every test run; one per stream family and arrival
// order, small enough for -race. CARDINALITYD_ENTROPY_FULL=1 runs the grid.
var defaultCells = map[string]bool{
	"uniform D=131072 c=5 shuffled":  true,
	"uniform D=200000 c=1 grouped":   true,
	"zipf s=1.10 N=1000000 shuffled": true,
	"zipf s=1.01 N=1000000 grouped":  true,
	"two-tier N=1000000 grouped":     true,
}

func TestSketchEntropy_WithinMeasuredError(t *testing.T) {
	full := os.Getenv("CARDINALITYD_ENTROPY_FULL") != ""
	for _, cell := range evalGrid() {
		if !full && !defaultCells[cell.name] {
			continue
		}
		t.Run(cell.name, func(t *testing.T) {
			measured, ok := measuredError[cell.name]
			if !ok {
				t.Fatal("no measured error recorded for this cell")
			}
			st := cell.stream()
			cfg := newConfig(Options{})
			l := newLabelAcc()

			st.each(cell.order, func(v string) { l.add(v, cfg) })
			got := l.stats("id", cfg)

			if got.Exact {
				t.Fatal("label stayed exact; the cell does not exercise sketch mode")
			}
			errPct := 100 * (got.EntropyBits/st.exactBits() - 1)
			tolerance := max(1.5*math.Abs(measured), math.Abs(measured)+0.5)
			t.Logf("entropy error %+.3f%% (measured %+.3f%%, tolerance %.2f%%)", errPct, measured, tolerance)
			if math.Abs(errPct) > tolerance {
				t.Fatalf("entropy error %+.3f%% exceeds %.2f%%", errPct, tolerance)
			}
		})
	}
}

// One sketch-mode label holding 1M distinct values must stay within ~3 MB:
// the exact map is gone after the switch, leaving the HyperLogLog, the
// Space-Saving counters and the sample.
func TestSketchLabel_MemoryPerLabel(t *testing.T) {
	const limit = 3 << 20
	cfg := newConfig(Options{})
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)

	l := newLabelAcc()
	for i := range uint64(1_000_000) {
		l.add(valueName(i), cfg)
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(l)

	retained := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	t.Logf("one sketch-mode label of 1M distinct values retains %.2f MiB", float64(retained)/(1<<20))
	if l.sketch == nil || retained > limit {
		t.Fatalf("retained %d bytes (sketch mode: %v), want sketch mode within %d", retained, l.sketch != nil, limit)
	}
}
