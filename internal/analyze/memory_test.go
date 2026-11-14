package analyze

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"unsafe"

	"github.com/alexremn/cardinalityd/internal/source"
)

// heapGrowth builds an analyzer and returns it with the growth of the live
// heap while building it; garbage from generating the input is collected
// first.
func heapGrowth(build func() *Analyzer) (a *Analyzer, growth int64) {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	a = build()
	runtime.GC()
	runtime.ReadMemStats(&after)
	return a, int64(after.HeapAlloc) - int64(before.HeapAlloc)
}

func feedN(t *testing.T, a *Analyzer, n int, next func(i int) source.Series) {
	t.Helper()
	for i := range n {
		if err := a.Series(next(i)); err != nil {
			t.Fatalf("series %d: %v", i, err)
		}
	}
}

type calibrationShape struct {
	name  string
	build func(t *testing.T) *Analyzer
}

// calibrationShapes covers every kind of retained state.
func calibrationShapes() []calibrationShape {
	return []calibrationShape{
		{name: "many metrics", build: func(t *testing.T) *Analyzer {
			a := New(Options{})
			feedN(t, a, 50_000, func(i int) source.Series {
				return series("metric_"+strconv.Itoa(i), "instance", "10.0.0."+strconv.Itoa(i%250), "job", "api")
			})
			return a
		}},
		{name: "one metric, many label names", build: func(t *testing.T) *Analyzer {
			a := New(Options{})
			feedN(t, a, 50_000, func(i int) source.Series { return series("m", "label_"+strconv.Itoa(i), "v") })
			return a
		}},
		// 60k values leave the map just after a doubling, at its lowest load.
		{name: "one label, many short values", build: func(t *testing.T) *Analyzer {
			a := New(Options{})
			feedN(t, a, 60_000, func(i int) source.Series { return series("m", "id", fmt.Sprintf("value-%08d", i)) })
			return a
		}},
		{name: "one owner per series", build: func(t *testing.T) *Analyzer {
			a := New(Options{Owner: func(s source.Series) string { return s.Labels[0].Value }})
			feedN(t, a, 60_000, func(i int) source.Series { return series("m", "team", "team-"+strconv.Itoa(i)) })
			return a
		}},
		{name: "one label, many long values", build: func(t *testing.T) *Analyzer {
			a := New(Options{})
			feedN(t, a, 50_000, func(i int) source.Series { return series("m", "query", longValue(i)) })
			return a
		}},
		{name: "one sketched label", build: func(t *testing.T) *Analyzer {
			a := New(Options{})
			feedN(t, a, 300_000, func(i int) source.Series { return series("m", "id", fmt.Sprintf("request-%012d", i)) })
			return a
		}},
		{name: "many finished metrics", build: func(t *testing.T) *Analyzer {
			a := New(Options{})
			for m := range 5_000 {
				name := "metric_" + strconv.Itoa(m)
				feedN(t, a, 100, func(i int) source.Series {
					return series(name, "a", strconv.Itoa(i%3), "b", strconv.Itoa(i%20), "c", "x"+strconv.Itoa(i), "d", "d", "e", strconv.Itoa(i%7))
				})
				if err := a.EndMetric(source.MetricEnd{Metric: name}); err != nil {
					t.Fatalf("EndMetric: %v", err)
				}
			}
			return a
		}},
	}
}

// The estimate must track the live heap for every shape of retained state:
// never more than 30 % under, at most 2x over.
func TestMemoryEstimate_Calibration(t *testing.T) {
	for _, sh := range calibrationShapes() {
		t.Run(sh.name, func(t *testing.T) {
			a, measured := heapGrowth(func() *Analyzer { return sh.build(t) })

			ratio := float64(a.mem) / float64(measured)
			t.Logf("estimate %.2f MiB, measured %.2f MiB, ratio %.2f", mib(a.mem), mib(measured), ratio)
			if ratio < 0.7 || ratio > 2.0 {
				t.Fatalf("estimate/measured = %.2f, want within [0.7, 2.0]", ratio)
			}
		})
	}
}

// eightKBValues returns a generator of distinct 8 KB values that share their
// first 8 KB minus 20 bytes, written into one reused buffer as a zero-copy
// source would; four labels carry the same value.
func eightKBValues() func(i int) source.Series {
	buf := []byte(strings.Repeat("x", 8<<10))
	return func(i int) source.Series {
		copy(buf[len(buf)-20:], fmt.Sprintf("%020d", i))
		v := unsafe.String(&buf[0], len(buf))
		return series("sql", "a", v, "b", v, "c", v, "d", v)
	}
}

func TestMemoryLimit_StopsPathologicalStreams(t *testing.T) {
	const limit = 64 << 20
	attacks := []struct {
		name string
		next func(i int) source.Series
	}{
		{name: "unique label name per series", next: func(i int) source.Series { return series("m", "l"+strconv.Itoa(i), "v") }},
		{name: "unique metric name per series", next: func(i int) source.Series { return series("m"+strconv.Itoa(i), "l", "v") }},
		{name: "distinct 8 KB values", next: eightKBValues()},
	}
	for _, at := range attacks {
		t.Run(at.name, func(t *testing.T) {
			var err error
			a, growth := heapGrowth(func() *Analyzer {
				a := New(Options{MemoryLimit: limit})
				for i := 0; err == nil && i < 3_000_000; i++ {
					err = a.Series(at.next(i))
				}
				return a
			})

			if !errors.Is(err, ErrMemoryLimit) || !strings.Contains(err.Error(), "MiB") {
				t.Fatalf("error %v, want ErrMemoryLimit stating MiB", err)
			}
			t.Logf("stopped at estimate %.1f MiB, live heap grew %.1f MiB: %v", mib(a.mem), mib(growth), err)
			if growth > 2*limit {
				t.Fatalf("live heap grew %.1f MiB before the limit fired, want below %.1f", mib(growth), mib(2*limit))
			}
			if again := a.Series(series("other", "l", "v")); !errors.Is(again, ErrMemoryLimit) {
				t.Fatalf("Series after the limit = %v, want ErrMemoryLimit again", again)
			}
			if again := a.Summary(source.MetricSummary{Metric: "other2"}); !errors.Is(again, ErrMemoryLimit) {
				t.Fatalf("Summary after the limit = %v, want ErrMemoryLimit again", again)
			}
		})
	}
}

func TestMemoryLimit_AbbreviatedLongValuesFitAtExactLimit(t *testing.T) {
	const limit = 256 << 20
	next := eightKBValues()
	a, growth := heapGrowth(func() *Analyzer {
		a := New(Options{MemoryLimit: limit})
		feedN(t, a, DefaultExactLimit, next)
		return a
	})

	t.Logf("4 labels x %d distinct 8 KB values: estimate %.1f MiB, live heap grew %.1f MiB", DefaultExactLimit, mib(a.mem), mib(growth))
	if l := a.Snapshot().Metrics[0].Labels[0]; !l.Exact || l.Distinct != DefaultExactLimit {
		t.Fatalf("label = %d distinct (exact %v), want %d exact", l.Distinct, l.Exact, DefaultExactLimit)
	}
}

func TestMemoryLimit_Bounds(t *testing.T) {
	tests := []struct {
		name  string
		limit uint64
		want  int64
	}{
		{name: "zero means no limit", limit: 0, want: 0},
		{name: "huge limit clamps", limit: math.MaxUint64, want: math.MaxInt64},
		{name: "ordinary limit", limit: 64 << 20, want: 64 << 20},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := New(Options{MemoryLimit: tt.limit})

			if a.limit != tt.want || a.Series(series("m", "l", "v")) != nil {
				t.Fatalf("limit = %d, want %d, and a small series accepted", a.limit, tt.want)
			}
		})
	}
}

func TestMemoryLimit_ErrorNamesMetricAndLimit(t *testing.T) {
	a := New(Options{MemoryLimit: 1})

	err := a.Series(series("http_requests_total", "code", "200"))

	if !errors.Is(err, ErrMemoryLimit) || !strings.Contains(err.Error(), `"http_requests_total"`) || !strings.Contains(err.Error(), "MiB") {
		t.Fatalf("error %v, want ErrMemoryLimit naming the metric, limit and estimate", err)
	}
}

func TestMemoryEstimate_EndMetricReleasesAccumulators(t *testing.T) {
	a := New(Options{})
	base := a.mem
	feedN(t, a, 50_000, func(i int) source.Series { return series("m", "id", strconv.Itoa(i)) })
	held := a.mem

	if err := a.EndMetric(source.MetricEnd{Metric: "m"}); err != nil {
		t.Fatalf("EndMetric: %v", err)
	}

	if a.mem-base > (held-base)/10 {
		t.Fatalf("estimate after EndMetric %d bytes over base, want under a tenth of the %d held", a.mem-base, held-base)
	}
}

// The 5M-series shape of the scale check: 49 metrics of ~82k series with ten
// labels, plus one metric with a unique request_id per series. Run with
// CARDINALITYD_SCALE=1; it is too slow for -race.
func TestMemoryEstimate_ScaleShape(t *testing.T) {
	if os.Getenv("CARDINALITYD_SCALE") == "" {
		t.Skip("set CARDINALITYD_SCALE=1")
	}
	for _, endMetric := range []bool{true, false} {
		t.Run(fmt.Sprint("EndMetric=", endMetric), func(t *testing.T) {
			var peak int64
			a, growth := heapGrowth(func() *Analyzer {
				a := New(Options{MemoryLimit: 768 << 20})
				scaleShape(t, a, endMetric, func() { peak = max(peak, a.mem) })
				return a
			})
			t.Logf("peak estimate %.1f MiB, final estimate %.1f MiB, live heap %.1f MiB", mib(peak), mib(a.mem), mib(growth))
		})
	}
}

func scaleShape(t *testing.T, a *Analyzer, endMetric bool, sample func()) {
	t.Helper()
	r := rand.New(rand.NewPCG(1, 2))
	cards := []int{2, 5, 10, 30, 100, 300, 1000, 5000, 20000, 60000}
	pools := make([][]string, len(cards))
	for i, c := range cards {
		pools[i] = make([]string, c)
		for j := range pools[i] {
			pools[i][j] = fmt.Sprintf("l%d-value-%08d", i, j)
		}
	}
	names := make([]string, len(cards))
	for i := range names {
		names[i] = fmt.Sprintf("label_%02d", i)
	}
	labels := make([]source.Label, len(cards))
	for m := range 49 {
		metric := fmt.Sprintf("metric_%02d", m)
		for i := range 4_000_000 / 49 {
			for j := range labels {
				labels[j] = source.Label{Name: names[j], Value: pools[j][r.IntN(len(pools[j]))]}
			}
			if err := a.Series(source.Series{Metric: metric, Labels: labels}); err != nil {
				t.Fatal(err)
			}
			if i%10_000 == 0 {
				sample()
			}
		}
		sample()
		if endMetric {
			if err := a.EndMetric(source.MetricEnd{Metric: metric}); err != nil {
				t.Fatal(err)
			}
		}
	}
	one := []source.Label{{Name: "request_id"}}
	for i := range 1_000_000 {
		one[0].Value = fmt.Sprintf("%016x", uint64(i)*0x9e3779b97f4a7c15)
		if err := a.Series(source.Series{Metric: "requests", Labels: one}); err != nil {
			t.Fatal(err)
		}
		if i%10_000 == 0 {
			sample()
		}
	}
	sample()
}

func mib(b int64) float64 { return float64(b) / (1 << 20) }
