package analyze

import (
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"sort"
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
)

// labelShape describes one generated label: its value-space size and the
// probability that a series carries it.
type labelShape struct {
	name     string
	values   uint64
	presence float64
}

var oracleShapes = []labelShape{
	{name: "code", values: 4, presence: 1},
	{name: "instance", values: 60, presence: 0.9},
	{name: "path", values: 700, presence: 0.6},
	{name: "user", values: 3000, presence: 0.3},
}

// genStream generates series for metrics m0..m(metrics-1). Values are drawn
// uniformly or from a Zipf distribution over each label's value space.
func genStream(seed uint64, dist string, metrics, n int, shapes []labelShape) []source.Series {
	r := rand.New(rand.NewPCG(seed, 0xa11ce))
	draw := make([]func() uint64, len(shapes))
	for i, sh := range shapes {
		if dist == "zipf" {
			z := rand.NewZipf(r, 1.1, 1, sh.values-1)
			draw[i] = z.Uint64
		} else {
			draw[i] = func() uint64 { return r.Uint64N(sh.values) }
		}
	}
	out := make([]source.Series, n)
	for i := range out {
		s := source.Series{Metric: fmt.Sprint("m", r.IntN(metrics))}
		for j, sh := range shapes {
			if r.Float64() < sh.presence {
				s.Labels = append(s.Labels, source.Label{Name: sh.name, Value: fmt.Sprint(sh.name, "-", draw[j]())})
			}
		}
		out[i] = s
	}
	return out
}

// truth is the brute-force count of every (metric, label, value).
type truth map[string]*truthMetric

type truthMetric struct {
	series uint64
	labels map[string]map[string]uint64
}

func countTruth(stream []source.Series) truth {
	tr := truth{}
	for _, s := range stream {
		m := tr[s.Metric]
		if m == nil {
			m = &truthMetric{labels: map[string]map[string]uint64{}}
			tr[s.Metric] = m
		}
		m.series++
		for _, l := range s.Labels {
			if m.labels[l.Name] == nil {
				m.labels[l.Name] = map[string]uint64{}
			}
			m.labels[l.Name][l.Value]++
		}
	}
	return tr
}

// oracleLabel computes the exact expected statistics with no shared code
// beyond the bottom-k oracle.
func oracleLabel(name string, counts map[string]uint64, topK, sampleSize int) LabelStats {
	all := make([]source.ValueCount, 0, len(counts))
	values := make([]string, 0, len(counts))
	var n uint64
	for v, c := range counts {
		all = append(all, source.ValueCount{Value: v, Series: c})
		values = append(values, v)
		n += c
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Series != all[j].Series {
			return all[i].Series > all[j].Series
		}
		return all[i].Value < all[j].Value
	})
	var h float64
	for _, vc := range all {
		p := float64(vc.Series) / float64(n)
		h -= p * math.Log2(p)
	}
	score := 0.0
	if n >= 2 {
		score = h / math.Log2(float64(n))
	}
	return LabelStats{
		Name: name, Series: n, Distinct: uint64(len(counts)), DistinctExact: true, Exact: true,
		Top:         all[:min(topK, len(all))],
		EntropyBits: h, EntropyScore: score,
		Sample: bruteBottomK(values, sampleSize),
	}
}

func analyzeStream(t *testing.T, opts Options, stream []source.Series) Snapshot {
	t.Helper()
	a := New(opts)
	mustSeries(t, a, stream...)
	return a.Snapshot()
}

func TestOracle_ExactModeMatchesBruteForce(t *testing.T) {
	const topK, sampleSize = 5, 16
	for _, dist := range []string{"uniform", "zipf"} {
		for _, seed := range []uint64{1, 2, 3, 4} {
			t.Run(fmt.Sprintf("%s/seed=%d", dist, seed), func(t *testing.T) {
				stream := genStream(seed, dist, 5, 20_000, oracleShapes)
				tr := countTruth(stream)

				snap := analyzeStream(t, Options{TopK: topK, SampleSize: sampleSize}, stream)

				var total uint64
				for i, m := range snap.Metrics {
					total += m.Series
					if i > 0 && (snap.Metrics[i-1].Series < m.Series ||
						snap.Metrics[i-1].Series == m.Series && snap.Metrics[i-1].Name > m.Name) {
						t.Fatalf("metrics out of order at %d", i)
					}
					checkMetricAgainstTruth(t, &m, tr[m.Name], topK, sampleSize)
				}
				if len(snap.Metrics) != len(tr) || total != uint64(len(stream)) || snap.Series != total {
					t.Fatalf("%d metrics totalling %d (Series %d), want %d totalling %d", len(snap.Metrics), total, snap.Series, len(tr), len(stream))
				}
			})
		}
	}
}

func checkMetricAgainstTruth(t *testing.T, m *MetricStats, tm *truthMetric, topK, sampleSize int) {
	t.Helper()
	if tm == nil || m.Series != tm.series || m.Observed != tm.series || !m.Complete || len(m.Labels) != len(tm.labels) {
		t.Fatalf("metric %s = %d series, %d labels; want truth %+v", m.Name, m.Series, len(m.Labels), tm)
	}
	for i, got := range m.Labels {
		if i > 0 && (m.Labels[i-1].Distinct < got.Distinct ||
			m.Labels[i-1].Distinct == got.Distinct && m.Labels[i-1].Name > got.Name) {
			t.Fatalf("metric %s: labels out of order at %d", m.Name, i)
		}
		want := oracleLabel(got.Name, tm.labels[got.Name], topK, sampleSize)
		if math.Abs(got.EntropyBits-want.EntropyBits) > 1e-9 || math.Abs(got.EntropyScore-want.EntropyScore) > 1e-9 {
			t.Fatalf("%s/%s entropy = %v (score %v), want %v (score %v)", m.Name, got.Name, got.EntropyBits, got.EntropyScore, want.EntropyBits, want.EntropyScore)
		}
		got.EntropyBits, got.EntropyScore = want.EntropyBits, want.EntropyScore
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s/%s = %+v, want %+v", m.Name, got.Name, got, want)
		}
	}
}

// Sketch mode against brute force: ExactLimit 500 with well over 20k
// distinct values in one label.
func TestOracle_SketchModeWithinBounds(t *testing.T) {
	const exactLimit, topK, sampleSize = 500, 10, 64
	streams := []struct {
		dist   string
		n      int
		values uint64
	}{
		{dist: "uniform", n: 100_000, values: 40_000},
		{dist: "zipf", n: 200_000, values: 1 << 20},
	}
	for _, st := range streams {
		for _, seed := range []uint64{1, 2, 3} {
			t.Run(fmt.Sprintf("%s/seed=%d", st.dist, seed), func(t *testing.T) {
				stream := genStream(seed, st.dist, 1, st.n, []labelShape{{name: "id", values: st.values, presence: 1}})
				counts := countTruth(stream)["m0"].labels["id"]
				if len(counts) < 20_000 {
					t.Fatalf("stream has %d distinct values, want >= 20000", len(counts))
				}
				want := oracleLabel("id", counts, topK, sampleSize)

				snap := analyzeStream(t, Options{ExactLimit: exactLimit, TopK: topK, SampleSize: sampleSize}, stream)
				got := snap.Metrics[0].Labels[0]

				if got.Exact || got.Series != want.Series {
					t.Fatalf("Exact = %v, Series = %d; want false, %d", got.Exact, got.Series, want.Series)
				}
				if relErr := math.Abs(float64(got.Distinct)-float64(want.Distinct)) / float64(want.Distinct); relErr > 0.03 {
					t.Fatalf("Distinct = %d, truth %d: relative error %.4f > 0.03", got.Distinct, want.Distinct, relErr)
				}
				if relErr := math.Abs(got.EntropyBits-want.EntropyBits) / want.EntropyBits; relErr > 0.05 {
					t.Fatalf("EntropyBits = %.4f, truth %.4f: relative error %.4f > 0.05", got.EntropyBits, want.EntropyBits, relErr)
				}
				if !slices.Equal(got.Sample, want.Sample) {
					t.Fatalf("Sample = %v, want %v", got.Sample, want.Sample)
				}
				checkHeavyHitters(t, got.Top, counts, topK, float64(st.n)/float64(newConfig(Options{TopK: topK}).capacity))
				t.Logf("distinct %d/%d, entropy %.4f/%.4f bits", got.Distinct, want.Distinct, got.EntropyBits, want.EntropyBits)
			})
		}
	}
}

// checkHeavyHitters asserts that reported counts overestimate by at most
// bound (N/capacity) and that a value must be reported when fewer than topK
// other values could possibly outrank it.
func checkHeavyHitters(t *testing.T, top []source.ValueCount, counts map[string]uint64, topK int, bound float64) {
	t.Helper()
	reported := map[string]bool{}
	for _, vc := range top {
		reported[vc.Value] = true
		trueCount := counts[vc.Value]
		if vc.Series < trueCount || float64(vc.Series) > float64(trueCount)+bound {
			t.Fatalf("Top %q = %d, true %d: outside [true, true+%.1f]", vc.Value, vc.Series, trueCount, bound)
		}
	}
	for v, c := range counts {
		if float64(c) <= bound || reported[v] {
			continue
		}
		rivals := 0
		for u, cu := range counts {
			if u != v && float64(cu) >= float64(c)-bound {
				rivals++
			}
		}
		if rivals < topK {
			t.Fatalf("heavy hitter %q (true %d, %d possible rivals) missing from Top %v", v, c, rivals, top)
		}
	}
}

func TestDeterminism_SameStreamGivesEqualSnapshots(t *testing.T) {
	shapes := append(slices.Clone(oracleShapes), labelShape{name: "uuid", values: 1 << 30, presence: 1})
	stream := genStream(11, "zipf", 3, 30_000, shapes)
	opts := Options{ExactLimit: 500}

	first, second := analyzeStream(t, opts, stream), analyzeStream(t, opts, stream)

	if !reflect.DeepEqual(first, second) {
		t.Fatal("two runs over the same stream differ")
	}
}

func TestDeterminism_PermutedStream(t *testing.T) {
	shapes := append(slices.Clone(oracleShapes), labelShape{name: "uuid", values: 1 << 30, presence: 1})
	stream := genStream(12, "uniform", 3, 30_000, shapes)
	permuted := slices.Clone(stream)
	rand.New(rand.NewPCG(5, 5)).Shuffle(len(permuted), func(i, j int) { permuted[i], permuted[j] = permuted[j], permuted[i] })

	t.Run("exact mode is fully equal", func(t *testing.T) {
		opts := Options{}

		if !reflect.DeepEqual(analyzeStream(t, opts, stream), analyzeStream(t, opts, permuted)) {
			t.Fatal("permuted stream gives a different snapshot in exact mode")
		}
	})
	t.Run("sketch mode samples are equal", func(t *testing.T) {
		opts := Options{ExactLimit: 500}

		a, b := analyzeStream(t, opts, stream), analyzeStream(t, opts, permuted)

		samples := map[string][]string{}
		for _, m := range b.Metrics {
			for _, l := range m.Labels {
				samples[m.Name+"/"+l.Name] = l.Sample
			}
		}
		sketched := 0
		for _, m := range a.Metrics {
			for _, l := range m.Labels {
				if !l.Exact {
					sketched++
				}
				if other, ok := samples[m.Name+"/"+l.Name]; !ok || !slices.Equal(other, l.Sample) {
					t.Fatalf("%s/%s: permuted sample differs", m.Name, l.Name)
				}
			}
		}
		if sketched == 0 {
			t.Fatal("no label switched to sketch mode; the test exercises nothing")
		}
	})
}
