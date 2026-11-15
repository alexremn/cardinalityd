package analyze

import (
	"cmp"
	"slices"
	"strings"

	"github.com/alexremn/cardinalityd/internal/source"
)

// Snapshot is the analysis result for every metric seen so far.
type Snapshot struct {
	// Metrics is ordered by Series descending, then Name ascending.
	Metrics []MetricStats
	// Series is the sum of Metrics[i].Series.
	Series uint64
}

// MetricStats describes one metric.
type MetricStats struct {
	Name string
	// Series is the metric's series count: the observed count, or the
	// backend-reported count when the stream was truncated or summarized.
	Series uint64
	// Observed is the number of series delivered through Analyzer.Series.
	Observed uint64
	// Complete is false when the backend truncated the stream, so label
	// statistics describe a subset of the series, or when a summary left out
	// some of the metric's labels.
	Complete bool
	// Summarized is true when the statistics came from a backend summary.
	Summarized bool
	// Labels is ordered by Distinct descending, then Name ascending.
	Labels []LabelStats
	// Owners is ordered by Series descending, then Owner ascending; nil
	// without an Owner hook.
	Owners []OwnerCount
}

// OwnerCount is the number of series attributed to one owner.
type OwnerCount struct {
	// Owner is the Owner hook's result, abbreviated like a label value when
	// it is longer than MaxValueBytes.
	Owner  string
	Series uint64
}

// LabelStats describes one label of one metric.
type LabelStats struct {
	Name string
	// Series is the number of series carrying the label.
	Series uint64
	// Distinct is the number of distinct values.
	Distinct uint64
	// DistinctExact is false when Distinct is an estimate: a sketched label
	// counts with HyperLogLog, about 0.8 % standard error. A backend summary
	// reports the count itself, so it is exact.
	DistinctExact bool
	// Exact is true when Top and the entropy were computed from the full
	// value distribution. When false, Top counts may overestimate (by at
	// most Series/16384 when sketched) and the entropy is an estimate.
	Exact bool
	// Top holds at most TopK values, ordered by Series descending, then Value
	// ascending. A value longer than MaxValueBytes appears abbreviated: its
	// first 200 bytes, "…", and 16 hex digits of its xxhash64.
	Top []source.ValueCount
	// EntropyBits is the Shannon entropy, in bits, of how the label's values
	// split the series that carry it. A sketched label combines the reliable
	// Space-Saving heavy hitters with the exact counts of a bottom-k sample of
	// the other values; on uniform, Zipf (s 1.01 to 1.3) and mixed streams of
	// up to 5M series the measured error stayed within 0.72 %. A backend
	// summary that lists only its top values is estimated by assuming the
	// remaining series spread evenly over the remaining values.
	EntropyBits float64
	// EntropyScore is EntropyBits / log2(Series), in [0,1]; 0 when Series < 2.
	// 1 means every series has its own value.
	EntropyScore float64
	// Sample holds up to SampleSize distinct values, ascending, with values
	// longer than MaxValueBytes abbreviated as in Top.
	Sample []string
}

// compareRank orders value counts by Series descending, then Value ascending.
func compareRank(a, b source.ValueCount) int {
	if a.Series != b.Series {
		return cmp.Compare(b.Series, a.Series)
	}
	return strings.Compare(a.Value, b.Value)
}

// keepTop inserts vc into top, which is in rank order and holds at most k
// entries, and returns the updated slice.
func keepTop(top []source.ValueCount, k int, vc source.ValueCount) []source.ValueCount {
	if len(top) == k && compareRank(vc, top[k-1]) >= 0 {
		return top
	}
	i, _ := slices.BinarySearchFunc(top, vc, compareRank)
	if len(top) == k {
		top = top[:k-1]
	}
	return slices.Insert(top, i, vc)
}

func sortMetrics(ms []MetricStats) {
	slices.SortFunc(ms, func(a, b MetricStats) int {
		return cmp.Or(cmp.Compare(b.Series, a.Series), strings.Compare(a.Name, b.Name))
	})
}

func sortLabels(ls []LabelStats) {
	slices.SortFunc(ls, func(a, b LabelStats) int {
		return cmp.Or(cmp.Compare(b.Distinct, a.Distinct), strings.Compare(a.Name, b.Name))
	})
}
