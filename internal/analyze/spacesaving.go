package analyze

import (
	"cmp"
	"container/heap"
	"slices"
	"strings"

	"github.com/alexremn/cardinalityd/internal/source"
)

// spaceSaving is the Space-Saving top-k summary (Metwally et al., 2005). For
// a monitored value, count-err <= true count <= count; an unmonitored value
// has a true count of at most the smallest counter.
type spaceSaving struct {
	capacity int
	index    map[string]*ssEntry
	heap     ssHeap
}

type ssEntry struct {
	value string
	count uint64
	err   uint64 // overestimation bound inherited from the evicted counter
	pos   int    // position in the heap
}

func newSpaceSaving(capacity int) *spaceSaving {
	return &spaceSaving{capacity: capacity, index: make(map[string]*ssEntry)}
}

// add counts one occurrence of v and returns the change in retained bytes.
// v is cloned only when it starts being monitored.
func (s *spaceSaving) add(v string) int64 {
	if e := s.index[v]; e != nil {
		e.count++
		heap.Fix(&s.heap, e.pos)
		return 0
	}
	owned := strings.Clone(v)
	if len(s.heap) < s.capacity {
		e := &ssEntry{value: owned, count: 1}
		s.index[owned] = e
		heap.Push(&s.heap, e)
		return memCounter + strMem(owned)
	}
	m := s.heap[0]
	delta := strMem(owned) - strMem(m.value)
	delete(s.index, m.value)
	m.value, m.err, m.count = owned, m.count, m.count+1
	s.index[owned] = m
	heap.Fix(&s.heap, 0)
	return delta
}

// seed loads exact counts into an empty summary, keeping the capacity largest
// in rank order. Every value it drops has a count no larger than the smallest
// kept, so the summary's guarantees hold from the start. It reorders pairs and
// keeps their Value strings, which must already be owned by the caller.
func (s *spaceSaving) seed(pairs []source.ValueCount) {
	slices.SortFunc(pairs, compareRank)
	kept := pairs[:min(len(pairs), s.capacity)]
	entries := make([]ssEntry, len(kept))
	s.heap = make(ssHeap, len(kept))
	for i, p := range kept {
		entries[i] = ssEntry{value: p.Value, count: p.Series, pos: i}
		s.heap[i] = &entries[i]
		s.index[p.Value] = &entries[i]
	}
	heap.Init(&s.heap)
}

// mem estimates the bytes the counters retain.
func (s *spaceSaving) mem() int64 {
	var n int64
	for _, e := range s.heap {
		n += memCounter + strMem(e.value)
	}
	return n
}

// sorted returns a copy of the counters by count descending, then value
// ascending.
func (s *spaceSaving) sorted() []ssEntry {
	out := make([]ssEntry, len(s.heap))
	for i, e := range s.heap {
		out[i] = *e
	}
	slices.SortFunc(out, func(a, b ssEntry) int {
		return cmp.Or(cmp.Compare(b.count, a.count), strings.Compare(a.value, b.value))
	})
	return out
}

// ssHeap is a min-heap in the total order (count asc, value desc): among equal
// counts the value that ranks last in the output is evicted first, which
// keeps evictions deterministic.
type ssHeap []*ssEntry

func (h ssHeap) Len() int { return len(h) }

func (h ssHeap) Less(i, j int) bool {
	if h[i].count != h[j].count {
		return h[i].count < h[j].count
	}
	return h[i].value > h[j].value
}

func (h ssHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].pos = i
	h[j].pos = j
}

func (h *ssHeap) Push(x any) {
	e := x.(*ssEntry)
	e.pos = len(*h)
	*h = append(*h, e)
}

func (h *ssHeap) Pop() any {
	old := *h
	e := old[len(old)-1]
	old[len(old)-1] = nil
	*h = old[:len(old)-1]
	return e
}
