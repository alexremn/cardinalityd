package analyze

import "math"

// The entropy over n series with value counts c_i is H = log2(n) − S/n,
// where S = Σ c_i·log2(c_i). The estimators below differ in how they obtain S.

// exactEntropy returns the Shannon entropy, in bits, of the distribution in
// which value i carries counts[i] series. Floating-point addition is not
// associative, so callers pass counts in an order that does not depend on map
// iteration; that keeps the result bit-for-bit reproducible.
func exactEntropy(counts []uint64) float64 {
	s, n := weightedLog(counts)
	if n == 0 {
		return 0
	}
	return clampEntropy(math.Log2(n)-s/n, n)
}

// sketchEntropy estimates the entropy over n series from head, the counts of
// values known reliably, and tail, the exact counts of a uniform sample of
// all other values. The head adds its own share of S; the rest of S is the
// remaining mass times the sample's mass-weighted mean of log2(c), so no
// distinct-count estimate enters.
func sketchEntropy(head, tail []uint64, n uint64) float64 {
	if n == 0 {
		return 0
	}
	total := float64(n)
	s, headMass := weightedLog(head)
	if tailS, tailMass := weightedLog(tail); tailMass > 0 {
		s += max(total-headMass, 0) * tailS / tailMass
	}
	return clampEntropy(math.Log2(total)-s/total, total)
}

// headTailEntropy estimates the entropy over n series and distinct values when
// only the largest counts (head) are known: the remaining series are assumed
// to spread evenly over the remaining values. A uniform tail maximises the
// tail's entropy, so for skewed tails this is an overestimate.
func headTailEntropy(head []uint64, n, distinct uint64) float64 {
	if n == 0 {
		return 0
	}
	total := float64(n)
	var h, mass float64
	var used uint64
	for _, g := range head {
		if g == 0 {
			continue
		}
		used++
		f := float64(g)
		mass += f
		p := f / total
		h -= p * math.Log2(p)
	}
	tail := total - min(mass, total)
	if tail > 0 {
		values := 1.0
		if distinct > used {
			values = float64(distinct - used)
		}
		h -= tail / total * math.Log2(tail/values/total)
	}
	return clampEntropy(h, total)
}

// weightedLog returns Σ c·log2(c) and Σ c over the non-zero counts.
func weightedLog(counts []uint64) (s, mass float64) {
	for _, c := range counts {
		if c == 0 {
			continue
		}
		f := float64(c)
		s += f * math.Log2(f)
		mass += f
	}
	return s, mass
}

// clampEntropy bounds h to [0, log2(n)] for n >= 1; NaN becomes 0.
func clampEntropy(h, n float64) float64 {
	if math.IsNaN(h) || h < 0 {
		return 0
	}
	return min(h, math.Log2(n))
}

// entropyScore normalises bits by the maximum entropy log2(n) into [0,1].
func entropyScore(bits float64, n uint64) float64 {
	if n < 2 || math.IsNaN(bits) || bits < 0 {
		return 0
	}
	return min(bits/math.Log2(float64(n)), 1)
}
