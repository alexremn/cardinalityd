package analyze

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"unsafe"

	"github.com/cespare/xxhash/v2"
)

func offerAll(b *bottomK, values []string) {
	for _, v := range values {
		b.offer(v, xxhash.Sum64String(v), 1)
	}
}

// bruteBottomK is the oracle: sort every distinct value by (hash, value), keep
// k, return them ascending by value.
func bruteBottomK(values []string, k int) []string {
	distinct := slices.Compact(slices.Sorted(slices.Values(values)))
	slices.SortFunc(distinct, func(a, b string) int {
		return cmp.Or(cmp.Compare(xxhash.Sum64String(a), xxhash.Sum64String(b)), strings.Compare(a, b))
	})
	kept := distinct[:min(k, len(distinct))]
	slices.Sort(kept)
	return kept
}

func TestBottomK_MatchesBruteForce(t *testing.T) {
	for _, seed := range []uint64{1, 2, 3, 4, 5} {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, 99))
			values := make([]string, 5000)
			for i := range values {
				values[i] = fmt.Sprintf("v%d", r.IntN(2000))
			}
			b := newBottomK(64)

			offerAll(b, values)

			if got, want := b.values(b.k), bruteBottomK(values, 64); !slices.Equal(got, want) {
				t.Fatalf("values() = %v, want %v", got, want)
			}
		})
	}
}

func TestBottomK_FewerThanKDistinctReturnsAllAscending(t *testing.T) {
	b := newBottomK(10)

	offerAll(b, []string{"c", "a", "b", "a", "c"})

	if got, want := b.values(b.k), []string{"a", "b", "c"}; !slices.Equal(got, want) {
		t.Fatalf("values() = %v, want %v", got, want)
	}
}

func TestBottomK_RepeatedOffersAreIdempotent(t *testing.T) {
	once, repeated := newBottomK(8), newBottomK(8)
	values := make([]string, 100)
	for i := range values {
		values[i] = fmt.Sprint("value-", i)
	}

	offerAll(once, values)
	for range 5 {
		offerAll(repeated, values)
	}

	if got, want := repeated.values(8), once.values(8); !slices.Equal(got, want) {
		t.Fatalf("repeated offers = %v, want %v", got, want)
	}
}

func TestBottomK_OrderIndependent(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 7))
	values := make([]string, 3000)
	for i := range values {
		values[i] = fmt.Sprint("x", r.IntN(500))
	}
	reference := newBottomK(32)
	offerAll(reference, values)

	for i := range 10 {
		shuffled := slices.Clone(values)
		r.Shuffle(len(shuffled), func(a, b int) { shuffled[a], shuffled[b] = shuffled[b], shuffled[a] })
		b := newBottomK(32)

		offerAll(b, shuffled)

		if got, want := b.values(b.k), reference.values(32); !slices.Equal(got, want) {
			t.Fatalf("permutation %d: values() = %v, want %v", i, got, want)
		}
	}
}

func TestBottomK_HashTiesBrokenByValue(t *testing.T) {
	b := newBottomK(2)

	for _, v := range []string{"d", "c", "b", "a"} {
		b.offer(v, 42, 1)
	}
	b.offer("z", 1, 1)

	if got, want := b.values(b.k), []string{"a", "z"}; !slices.Equal(got, want) {
		t.Fatalf("values() = %v, want %v", got, want)
	}
}

func TestBottomK_ClonesStoredValues(t *testing.T) {
	buf := []byte("abc")
	b := newBottomK(4)

	b.offer(unsafe.String(&buf[0], len(buf)), 1, 1)
	copy(buf, "xyz")

	if got, want := b.values(b.k), []string{"abc"}; !slices.Equal(got, want) {
		t.Fatalf("values() = %v, want %v (caller buffer retained)", got, want)
	}
}

func TestBottomK_KeptCountsAreExact(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 3))
	values := make([]string, 20_000)
	truth := map[string]uint64{}
	for i := range values {
		values[i] = fmt.Sprint("v", r.IntN(3000))
		truth[values[i]]++
	}
	b := newBottomK(100)

	offerAll(b, values)

	for _, e := range b.entries {
		if e.count != truth[e.value] {
			t.Fatalf("count of %q = %d, want %d", e.value, e.count, truth[e.value])
		}
	}
}

func TestBottomK_SeedEqualsOffers(t *testing.T) {
	counts := map[string]uint64{}
	for i := range 500 {
		counts[fmt.Sprint("v", i)] = uint64(i%7 + 1)
	}
	offered, seeded := newBottomK(64), newBottomK(64)
	candidates := make([]sampled, 0, len(counts))
	for v, c := range counts {
		offered.offer(v, xxhash.Sum64String(v), c)
		candidates = append(candidates, sampled{hash: xxhash.Sum64String(v), value: v, count: c})
	}

	seeded.seed(candidates)

	if !slices.Equal(seeded.entries, offered.entries) || cap(seeded.entries) >= len(candidates) {
		t.Fatalf("seeded entries differ from offered ones (or retain the candidates' backing array)")
	}
}

func TestBottomK_ValuesReturnsSmallestHashesFirst(t *testing.T) {
	b := newBottomK(4)
	for i, v := range []string{"d", "c", "b", "a"} {
		b.offer(v, uint64(i), 1)
	}

	if got, want := b.values(2), []string{"c", "d"}; !slices.Equal(got, want) {
		t.Fatalf("values(2) = %v, want %v", got, want)
	}
}
