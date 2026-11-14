package analyze

import (
	"cmp"
	"slices"
	"strings"

	"github.com/axiomhq/hyperloglog"
	"github.com/cespare/xxhash/v2"

	"github.com/alexremn/cardinalityd/internal/source"
)

// labelAcc accumulates one label of one metric: exactly until it has seen
// more than exactLimit distinct values, with sketches afterwards.
type labelAcc struct {
	present uint64      // series carrying the label
	bytes   int64       // estimated bytes of the exact values or the sketch
	exact   valueCounts // empty once sketch is set
	sketch  *sketch
}

func newLabelAcc() *labelAcc {
	return &labelAcc{exact: newValueCounts()}
}

// add counts one series carrying v, which is already a counting key, and
// returns the change in retained bytes. It never retains v.
func (l *labelAcc) add(v string, cfg *config) int64 {
	l.present++
	var delta int64
	switch {
	case l.sketch != nil:
		delta = l.sketch.add(v)
	case l.exact.inc(v):
		return 0
	case len(l.exact.counts) < cfg.exactLimit:
		delta = l.exact.put(v)
	default:
		l.sketch = newSketch(&l.exact, cfg)
		l.exact = valueCounts{}
		delta = l.sketch.mem() + l.sketch.add(v) - l.bytes
	}
	l.bytes += delta
	return delta
}

func (l *labelAcc) stats(name string, cfg *config) LabelStats {
	var st LabelStats
	if l.sketch != nil {
		st = l.sketch.stats(l.present, cfg)
	} else {
		st = l.exact.stats(cfg)
	}
	st.Name = name
	st.Series = l.present
	st.EntropyScore = entropyScore(st.EntropyBits, l.present)
	return st
}

// valueCounts counts series per value. The map is only ever read with a
// caller's string: assigning to an existing string key makes the runtime
// store the caller's string header in place of the key, which would retain
// the source's buffer. Counts therefore live in a slice indexed by the map.
type valueCounts struct {
	index  map[string]int
	counts []uint64
}

func newValueCounts() valueCounts {
	return valueCounts{index: make(map[string]int)}
}

// inc counts one more series for v and reports whether v was already known.
func (c *valueCounts) inc(v string) bool {
	i, ok := c.index[v]
	if ok {
		c.counts[i]++
	}
	return ok
}

// put starts counting v, which must not be known yet, at one series, and
// returns the bytes this retains.
func (c *valueCounts) put(v string) int64 {
	owned := strings.Clone(v)
	c.index[owned] = len(c.counts)
	c.counts = append(c.counts, 1)
	return memValue + strMem(owned)
}

func (c *valueCounts) stats(cfg *config) LabelStats {
	top := make([]source.ValueCount, 0, min(cfg.topK, len(c.counts)))
	sample := newBottomK(cfg.sampleSize)
	for v, i := range c.index {
		top = keepTop(top, cfg.topK, source.ValueCount{Value: v, Series: c.counts[i]})
		sample.offer(v, xxhash.Sum64String(v), c.counts[i])
	}
	counts := slices.Clone(c.counts)
	slices.Sort(counts)
	return LabelStats{
		Distinct:      uint64(len(counts)),
		DistinctExact: true,
		Exact:         true,
		Top:           top,
		EntropyBits:   exactEntropy(counts),
		Sample:        sample.values(cfg.sampleSize),
	}
}

// ownerCounts returns the counts by Series descending, then Owner ascending.
func (c *valueCounts) ownerCounts() []OwnerCount {
	out := make([]OwnerCount, 0, len(c.counts))
	for owner, i := range c.index {
		out = append(out, OwnerCount{Owner: owner, Series: c.counts[i]})
	}
	slices.SortFunc(out, func(a, b OwnerCount) int {
		return cmp.Or(cmp.Compare(b.Series, a.Series), strings.Compare(a.Owner, b.Owner))
	})
	return out
}

// sketch replaces valueCounts for a high-cardinality label.
type sketch struct {
	distinct *hyperloglog.Sketch
	top      *spaceSaving
	sample   *bottomK // exact counts of a uniform sample of distinct values
	// floor is the number of distinct values known for certain: the exact
	// ones plus the value that triggered the switch.
	floor uint64
}

// newSketch takes over the exact counts. They are fed in rank order rather
// than map order, so the sketches' internal state never depends on map
// iteration.
func newSketch(from *valueCounts, cfg *config) *sketch {
	s := &sketch{
		distinct: hyperloglog.New14(),
		top:      newSpaceSaving(cfg.capacity),
		sample:   newBottomK(cfg.sketchSample),
		floor:    uint64(len(from.counts)) + 1,
	}
	pairs := make([]source.ValueCount, 0, len(from.counts))
	for v, i := range from.index {
		pairs = append(pairs, source.ValueCount{Value: v, Series: from.counts[i]})
	}
	slices.SortFunc(pairs, compareRank)
	candidates := make([]sampled, len(pairs))
	for i, p := range pairs {
		h := xxhash.Sum64String(p.Value)
		s.distinct.InsertHash(h)
		candidates[i] = sampled{hash: h, value: p.Value, count: p.Series}
	}
	s.sample.seed(candidates)
	s.top.seed(pairs)
	return s
}

// add counts one series for v and returns the change in retained bytes.
func (s *sketch) add(v string) int64 {
	h := xxhash.Sum64String(v)
	s.distinct.InsertHash(h)
	return s.top.add(v) + s.sample.offer(v, h, 1)
}

// mem estimates the bytes the sketch retains. The HyperLogLog is dense once
// a label has passed any realistic ExactLimit, so it counts at its full size.
func (s *sketch) mem() int64 {
	return memSketch + s.top.mem() + s.sample.mem()
}

func (s *sketch) stats(present uint64, cfg *config) LabelStats {
	// Every distinct value carries at least one series.
	distinct := min(max(s.distinct.Estimate(), s.floor), present)
	entries := s.top.sorted()
	top := make([]source.ValueCount, 0, min(cfg.topK, len(entries)))
	for i := range min(cfg.topK, len(entries)) {
		top = append(top, source.ValueCount{Value: entries[i].value, Series: entries[i].count})
	}
	return LabelStats{
		Distinct:    distinct,
		Top:         top,
		EntropyBits: s.entropy(entries, present, cfg.capacity),
		Sample:      s.sample.values(cfg.sampleSize),
	}
}

// entropy splits the values into a head of counters whose guaranteed count
// exceeds n/capacity, the level above which Space-Saving guarantees
// detection, and everything else, represented by the sample's exact counts.
// Below that level a counter is a partial observation, and treating it as
// head biases the estimate.
func (s *sketch) entropy(entries []ssEntry, n uint64, capacity int) float64 {
	threshold := float64(n) / float64(capacity)
	reliable := func(e *ssEntry) bool { return float64(e.count-e.err) > threshold }
	head := make([]uint64, 0, len(entries))
	for i := range entries {
		if reliable(&entries[i]) {
			head = append(head, entries[i].count-entries[i].err)
		}
	}
	tail := make([]uint64, 0, len(s.sample.entries))
	for i := range s.sample.entries {
		x := &s.sample.entries[i]
		if e := s.top.index[x.value]; e != nil && reliable(e) {
			continue
		}
		tail = append(tail, x.count)
	}
	return sketchEntropy(head, tail, n)
}
