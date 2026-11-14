package analyze

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"slices"
)

// evalStream is a generated label distribution for the sketch-mode entropy
// evaluation: counts[i] series carry values[i].
type evalStream struct {
	name   string
	values []string
	counts []uint64
	n      uint64
}

// valueName gives value i a name whose sort order is unrelated to i, so that
// grouped arrival (values ascending, as the Prometheus series API returns
// them) is uncorrelated with frequency.
func valueName(i uint64) string {
	z := i + 0x9e3779b97f4a7c15
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return fmt.Sprintf("%016x", z^(z>>31))
}

func newEvalStream(name string, counts []uint64) *evalStream {
	st := &evalStream{name: name, counts: counts, values: make([]string, len(counts))}
	for i, c := range counts {
		st.values[i] = valueName(uint64(i))
		st.n += c
	}
	return st
}

// uniformStream puts exactly c series on each of d values.
func uniformStream(d int, c uint64) *evalStream {
	counts := make([]uint64, d)
	for i := range counts {
		counts[i] = c
	}
	return newEvalStream(fmt.Sprintf("uniform D=%d c=%d", d, c), counts)
}

// zipfStream draws n series from Zipf(s) over 2^24 ranks; only ranks that
// occur become values.
func zipfStream(s float64, n int) *evalStream {
	r := rand.New(rand.NewPCG(uint64(s*1000), uint64(n)))
	z := rand.NewZipf(r, s, 1, 1<<24)
	byRank := map[uint64]uint64{}
	for range n {
		byRank[z.Uint64()]++
	}
	return newEvalStream(fmt.Sprintf("zipf s=%.2f N=%d", s, n), sortedCounts(byRank))
}

// twoTierStream gives 50 values half of the n series in equal parts and
// spreads the other half uniformly at random over 300_000 values.
func twoTierStream(n int) *evalStream {
	r := rand.New(rand.NewPCG(7, uint64(n)))
	byID := map[uint64]uint64{}
	for i := range uint64(50) {
		byID[i] = uint64(n) / 100
	}
	for range n / 2 {
		byID[50+r.Uint64N(300_000)]++
	}
	return newEvalStream(fmt.Sprintf("two-tier N=%d", n), sortedCounts(byID))
}

func sortedCounts(byID map[uint64]uint64) []uint64 {
	ids := slices.Sorted(func(yield func(uint64) bool) {
		for id := range byID {
			if !yield(id) {
				return
			}
		}
	})
	counts := make([]uint64, len(ids))
	for i, id := range ids {
		counts[i] = byID[id]
	}
	return counts
}

// each calls fn for every series in the given arrival order: "grouped" sends
// all series of a value consecutively, values ascending by name; "shuffled"
// sends them in a seeded random order.
func (st *evalStream) each(order string, fn func(v string)) {
	if order == "grouped" {
		ids := make([]int, len(st.values))
		for i := range ids {
			ids[i] = i
		}
		slices.SortFunc(ids, func(a, b int) int { return cmp.Compare(st.values[a], st.values[b]) })
		for _, id := range ids {
			for range st.counts[id] {
				fn(st.values[id])
			}
		}
		return
	}
	seq := make([]uint32, 0, st.n)
	for id, c := range st.counts {
		for range c {
			seq = append(seq, uint32(id))
		}
	}
	rand.New(rand.NewPCG(st.n, 42)).Shuffle(len(seq), func(i, j int) { seq[i], seq[j] = seq[j], seq[i] })
	for _, id := range seq {
		fn(st.values[id])
	}
}

// exactBits is the entropy the sketch is judged against.
func (st *evalStream) exactBits() float64 {
	counts := slices.Clone(st.counts)
	slices.Sort(counts)
	return exactEntropy(counts)
}

// evalCell is one point of the evaluation grid.
type evalCell struct {
	name   string // stream name and arrival order
	stream func() *evalStream
	order  string
}

// evalGrid returns the full grid. Zipf s=1.3 with N=1M is absent: it yields
// about 56k distinct values, below the default ExactLimit, so the label never
// leaves exact mode.
func evalGrid() []evalCell {
	type gen struct {
		name   string
		stream func() *evalStream
	}
	var gens []gen
	for _, d := range []int{100_001, 120_000, 131_072, 200_000, 500_000, 1_000_000} {
		for _, c := range []uint64{1, 5} {
			gens = append(gens, gen{fmt.Sprintf("uniform D=%d c=%d", d, c), func() *evalStream { return uniformStream(d, c) }})
		}
	}
	for _, s := range []float64{1.01, 1.1, 1.3} {
		for _, n := range []int{1_000_000, 5_000_000} {
			if s == 1.3 && n == 1_000_000 {
				continue
			}
			gens = append(gens, gen{fmt.Sprintf("zipf s=%.2f N=%d", s, n), func() *evalStream { return zipfStream(s, n) }})
		}
	}
	for _, n := range []int{1_000_000, 5_000_000} {
		gens = append(gens, gen{fmt.Sprintf("two-tier N=%d", n), func() *evalStream { return twoTierStream(n) }})
	}
	cells := make([]evalCell, 0, 2*len(gens))
	for _, g := range gens {
		for _, order := range []string{"shuffled", "grouped"} {
			cells = append(cells, evalCell{name: g.name + " " + order, stream: g.stream, order: order})
		}
	}
	return cells
}
