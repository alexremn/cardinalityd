package scrape

import (
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
)

func TestSeriesKey_IsSeededPerRun(t *testing.T) {
	s := source.Series{Metric: "m", Labels: []source.Label{{Name: "a", Value: "1"}}}
	run, other := newSeriesHash(), newSeriesHash()

	first, again := seriesKey(run, s), seriesKey(run, s)

	if first != again {
		t.Error("one run hashes the same series differently")
	}
	// Equal by chance once in 2^64 runs.
	if first == seriesKey(other, s) {
		t.Error("two runs hash the same series alike: collisions could be prepared in advance")
	}
}
