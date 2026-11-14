package analyze

import (
	"cmp"
	"slices"
	"strings"
)

// bottomK keeps the k distinct values with the smallest (hash, value) pairs,
// with their counts. That set depends only on which distinct values were
// offered, never on their order or repetition, so samples are reproducible
// and uniform over distinct values. A value is admitted on its first offer
// or never (the k-th smallest pair only decreases), so every kept count is
// exact.
type bottomK struct {
	k       int
	entries []sampled // ascending by (hash, value)
}

type sampled struct {
	hash  uint64
	value string
	count uint64
}

// newBottomK returns a sampler for k >= 1 values.
func newBottomK(k int) *bottomK {
	return &bottomK{k: k}
}

// offer counts n series for v, whose hash is h, and returns the change in
// retained bytes. v is cloned only if it is admitted.
func (b *bottomK) offer(v string, h, n uint64) int64 {
	size := len(b.entries)
	if size == b.k {
		last := &b.entries[size-1]
		if h > last.hash || (h == last.hash && v > last.value) {
			return 0
		}
	}
	i, found := slices.BinarySearchFunc(b.entries, sampled{hash: h, value: v}, compareSampled)
	if found {
		b.entries[i].count += n
		return 0
	}
	var delta int64 = memSampled
	if size == b.k {
		delta = -strMem(b.entries[size-1].value)
		b.entries = b.entries[:size-1]
	}
	owned := strings.Clone(v)
	b.entries = slices.Insert(b.entries, i, sampled{hash: h, value: owned, count: n})
	return delta + strMem(owned)
}

// mem estimates the bytes the sampler retains.
func (b *bottomK) mem() int64 {
	var n int64
	for i := range b.entries {
		n += memSampled + strMem(b.entries[i].value)
	}
	return n
}

// seed fills an empty sampler from candidates, which it reorders. Their
// values must already be owned by the caller.
func (b *bottomK) seed(candidates []sampled) {
	slices.SortFunc(candidates, compareSampled)
	b.entries = slices.Clone(candidates[:min(b.k, len(candidates))])
}

// values returns the k values with the smallest hashes, ascending by value.
func (b *bottomK) values(k int) []string {
	kept := b.entries[:min(k, len(b.entries))]
	out := make([]string, len(kept))
	for i := range kept {
		out[i] = kept[i].value
	}
	slices.Sort(out)
	return out
}

func compareSampled(a, b sampled) int {
	return cmp.Or(cmp.Compare(a.hash, b.hash), strings.Compare(a.value, b.value))
}
