package analyze

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
)

func addAll(s *spaceSaving, values ...string) {
	for _, v := range values {
		s.add(v)
	}
}

func TestSpaceSaving_ExactBelowCapacity(t *testing.T) {
	s := newSpaceSaving(4)

	addAll(s, "a", "b", "a", "c", "a", "b")

	want := []ssEntry{{value: "a", count: 3}, {value: "b", count: 2}, {value: "c", count: 1}}
	assertEntries(t, s.sorted(), want)
}

func TestSpaceSaving_EvictsMinimumWithDeterministicTieBreak(t *testing.T) {
	s := newSpaceSaving(2)

	// a and b tie at count 1; the minimum is the larger value, b.
	addAll(s, "a", "b", "c")

	want := []ssEntry{{value: "c", count: 2, err: 1}, {value: "a", count: 1}}
	assertEntries(t, s.sorted(), want)
}

func TestSpaceSaving_SortedBreaksCountTiesByValue(t *testing.T) {
	s := newSpaceSaving(8)

	addAll(s, "z", "m", "a", "m", "z", "q")

	want := []ssEntry{{value: "m", count: 2}, {value: "z", count: 2}, {value: "a", count: 1}, {value: "q", count: 1}}
	assertEntries(t, s.sorted(), want)
}

func TestSpaceSaving_SeedKeepsLargestCounts(t *testing.T) {
	s := newSpaceSaving(2)

	s.seed([]source.ValueCount{{Value: "x", Series: 1}, {Value: "b", Series: 5}, {Value: "a", Series: 5}, {Value: "c", Series: 2}})

	assertEntries(t, s.sorted(), []ssEntry{{value: "a", count: 5}, {value: "b", count: 5}})
	checkInternals(t, s)

	s.add("c")

	assertEntries(t, s.sorted(), []ssEntry{{value: "c", count: 6, err: 5}, {value: "a", count: 5}})
	checkInternals(t, s)
}

// The Space-Saving guarantees, checked against brute-force counts: monitored
// values satisfy count-err <= true <= count <= true+min, unmonitored values
// have true <= min, and every value with true > N/capacity is monitored.
func TestSpaceSaving_BoundsHoldOnRandomStreams(t *testing.T) {
	for _, dist := range []string{"uniform", "zipf"} {
		for _, capacity := range []int{16, 64} {
			for _, seeded := range []bool{false, true} {
				for _, seed := range []uint64{1, 2, 3} {
					name := fmt.Sprintf("%s/cap=%d/seeded=%v/seed=%d", dist, capacity, seeded, seed)
					t.Run(name, func(t *testing.T) {
						stream := randomStream(dist, seed, 20_000, 2_000)
						s, truth := runSpaceSaving(stream, capacity, seeded)

						checkInternals(t, s)
						checkBounds(t, s, truth, len(stream))
					})
				}
			}
		}
	}
}

func randomStream(dist string, seed uint64, n int, values uint64) []string {
	r := rand.New(rand.NewPCG(seed, 0x5eed))
	zipf := rand.NewZipf(r, 1.2, 1, values-1)
	out := make([]string, n)
	for i := range out {
		if dist == "zipf" {
			out[i] = fmt.Sprint("v", zipf.Uint64())
		} else {
			out[i] = fmt.Sprint("v", r.Uint64N(values))
		}
	}
	return out
}

// runSpaceSaving feeds stream into a fresh summary. When seeded, the first
// third is counted exactly and handed over through seed, as on a switch from
// exact mode.
func runSpaceSaving(stream []string, capacity int, seeded bool) (s *spaceSaving, truth map[string]uint64) {
	s = newSpaceSaving(capacity)
	truth = map[string]uint64{}
	rest := stream
	if seeded {
		head, tail := stream[:len(stream)/3], stream[len(stream)/3:]
		for _, v := range head {
			truth[v]++
		}
		pairs := make([]source.ValueCount, 0, len(truth))
		for v, c := range truth {
			pairs = append(pairs, source.ValueCount{Value: v, Series: c})
		}
		s.seed(pairs)
		rest = tail
	}
	for _, v := range rest {
		truth[v]++
		s.add(v)
	}
	return s, truth
}

// minCount is the largest true count an unmonitored value can have: 0 until
// the summary is full, the smallest counter afterwards.
func (s *spaceSaving) minCount() uint64 {
	if len(s.heap) < s.capacity {
		return 0
	}
	return s.heap[0].count
}

func checkBounds(t *testing.T, s *spaceSaving, truth map[string]uint64, n int) {
	t.Helper()
	minCount := s.minCount()
	for v, trueCount := range truth {
		e := s.index[v]
		if e == nil {
			if trueCount > minCount {
				t.Fatalf("%q unmonitored with true count %d > min %d", v, trueCount, minCount)
			}
			if float64(trueCount) > float64(n)/float64(s.capacity) {
				t.Fatalf("%q unmonitored with true count %d > N/capacity", v, trueCount)
			}
			continue
		}
		if e.count-e.err > trueCount || trueCount > e.count || e.count > trueCount+minCount {
			t.Fatalf("%q: count %d err %d true %d min %d violates bounds", v, e.count, e.err, trueCount, minCount)
		}
	}
}

// checkInternals verifies the heap order, the heap positions and the index.
func checkInternals(t *testing.T, s *spaceSaving) {
	t.Helper()
	if len(s.index) != len(s.heap) || len(s.heap) > s.capacity {
		t.Fatalf("index %d entries, heap %d, capacity %d", len(s.index), len(s.heap), s.capacity)
	}
	for i, e := range s.heap {
		if e.pos != i || s.index[e.value] != e {
			t.Fatalf("heap[%d] = %+v is not indexed consistently", i, *e)
		}
		if i > 0 && s.heap.Less(i, (i-1)/2) {
			t.Fatalf("heap order violated at %d", i)
		}
	}
}

func assertEntries(t *testing.T, got, want []ssEntry) {
	t.Helper()
	strip := func(es []ssEntry) []ssEntry {
		out := slices.Clone(es)
		for i := range out {
			out[i].pos = 0
		}
		return out
	}
	if g, w := strip(got), strip(want); !slices.Equal(g, w) {
		t.Fatalf("entries = %+v, want %+v", g, w)
	}
}
