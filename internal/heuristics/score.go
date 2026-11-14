package heuristics

import (
	"math"
	"strconv"
)

const (
	// podWeakMinDistinct is the volume at which weak pod suffixes count:
	// ordinary words such as "api-https" have the same shape.
	podWeakMinDistinct = 5
	// volumeConclusive is the distinct count at which a shape match alone is
	// conclusive.
	volumeConclusive = 50
	// numericMinDistinct is the volume at which numbers count when neither
	// the label name nor the values mark them as identifiers.
	numericMinDistinct = 1000
	// indexMinBound: numbers below it always look like indexes.
	indexMinBound = 16
)

// score returns how specific a match of h is to unbounded values, and how
// much the label's volume, name and values support it.
func score(h string, t *tally, in Input) (specificity, evidence float64) {
	vol := volume(in.Distinct)
	switch h {
	case UUID:
		return 0.95, vol
	case Timestamp:
		return 0.90, vol
	case IPAddress, HexID, PathWithID:
		return 0.85, vol
	case PodSuffix:
		specificity = 0.70 + 0.20*float64(t.strong)/float64(len(t.matched))
		if t.strong == 0 && in.Distinct < podWeakMinDistinct {
			return specificity, 0
		}
		return specificity, vol
	case NumericID:
		if !isIDLike(in.Label) {
			return 0.60, numericVolume(in.Distinct)
		}
		if isIndexLike(t.matched, in.Distinct) {
			return 0.75, numericVolume(in.Distinct)
		}
		return 0.75, vol
	}
	return 0, 0
}

// volume is how much the distinct count supports a shape match: two
// UUID-shaped values are suspicious, fifty are conclusive. distinct >= 2.
func volume(distinct uint64) float64 {
	return min(1, 0.65+0.35*math.Log10(float64(distinct))/math.Log10(volumeConclusive))
}

// numericVolume is the evidence for numbers that may be counts or indexes:
// they need volume before they count.
func numericVolume(distinct uint64) float64 {
	if distinct < numericMinDistinct {
		return 0
	}
	return min(1, 0.85+0.05*math.Log10(float64(distinct)/numericMinDistinct))
}

// isIndexLike reports whether every value is below max(16, 2×distinct): a
// dense small range such as shard, GPU or CPU numbers.
func isIndexLike(values []string, distinct uint64) bool {
	for _, v := range values {
		n, err := strconv.ParseUint(v, 10, 64)
		// n/2 >= distinct is n >= 2×distinct without overflow.
		if err != nil || (n >= indexMinBound && n/2 >= distinct) {
			return false
		}
	}
	return true
}
