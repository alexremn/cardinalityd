package analyze

import (
	"errors"
	"fmt"
	"math"
)

// ErrMemoryLimit is returned (wrapped) by Series and Summary once the
// estimate passes Options.MemoryLimit.
var ErrMemoryLimit = errors.New("memory limit exceeded")

// Estimated retained bytes per item, beyond the bytes of the strings it
// keeps. They include map and slice overhead at typical load and are
// calibrated against measured heap growth (TestMemoryEstimate_Calibration).
const (
	memMetric     = 160   // metricAcc and its labels map, released at finish
	memMetricSlot = 64    // its slots in Analyzer.active and done, never released
	memLabel      = 360   // labelAcc, its value map, its slot in the metric's map
	memValue      = 60    // one exact value: map slot and count
	memSketch     = 17000 // sketch structs and a dense HyperLogLog
	memCounter    = 100   // one Space-Saving counter: entry, heap and map slot
	memSampled    = 40    // one bottom-k sample entry
	memStats      = 136   // a finished metric's MetricStats and done slot
	memLabelStats = 104   // one LabelStats
	memPair       = 24    // one ValueCount or OwnerCount
	memRef        = 16    // one string header in Sample
)

// strMem is the heap a string's bytes occupy, rounded as the allocator does
// for most sizes. Strings under 16 bytes share 16-byte tiny blocks, and a
// block stays allocated while any string in it lives, so they count a block.
func strMem(s string) int64 {
	switch n := len(s); {
	case n == 0:
		return 0
	case n < 16:
		return 16
	default:
		return int64((n + 7) &^ 7)
	}
}

// statsMem estimates what a finished metric keeps: its statistics and the
// strings they reference.
func statsMem(st *MetricStats) int64 {
	n := memStats + strMem(st.Name)
	for i := range st.Labels {
		l := &st.Labels[i]
		n += memLabelStats + strMem(l.Name)
		for _, vc := range l.Top {
			n += memPair + strMem(vc.Value)
		}
		for _, v := range l.Sample {
			n += memRef + strMem(v)
		}
	}
	for _, o := range st.Owners {
		n += memPair + strMem(o.Owner)
	}
	return n
}

// limitBytes converts Options.MemoryLimit; 0 means no limit.
func limitBytes(v uint64) int64 {
	if v > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(v)
}

// checkLimit fails, permanently, once the estimate passes the limit.
func (a *Analyzer) checkLimit(metric string) error {
	if a.limit == 0 || a.mem <= a.limit {
		return nil
	}
	return a.exceeded(metric)
}

func (a *Analyzer) exceeded(metric string) error {
	a.err = fmt.Errorf("metric %q: estimated analyzer memory %.1f MiB exceeds the limit of %.1f MiB: %w",
		metric, float64(a.mem)/(1<<20), float64(a.limit)/(1<<20), ErrMemoryLimit)
	return a.err
}
