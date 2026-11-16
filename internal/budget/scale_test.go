//go:build scale

package budget

import (
	"bytes"
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alexremn/cardinalityd/internal/output"
	"github.com/alexremn/cardinalityd/internal/report"
)

// The large inputs of the budget, run by make scale: a measurement run, not
// the commit gate, so its ceilings may depend on the machine. The default
// test run proves the same bounds by counting work (perf_test.go).
const (
	// scaleTime is the ceiling of one evaluation or load; quadratic
	// versions of these loops take minutes.
	scaleTime = 30 * time.Second
	// scaleHeap is the ceiling of the heap an evaluation may add.
	scaleHeap = 512 << 20
)

// timed runs f and fails the test when it takes longer than scaleTime.
func timed(t *testing.T, what string, f func()) {
	t.Helper()
	start := time.Now()
	f()
	elapsed := time.Since(start)
	t.Logf("%s: %v", what, elapsed)
	if elapsed > scaleTime {
		t.Errorf("%s took %v, more than %v", what, elapsed, scaleTime)
	}
}

func TestScaleEvaluateFindsRules(t *testing.T) {
	const n = maxRules - 1
	b := literalRules(t, n)
	metrics := make([]report.Metric, 0, n+1)
	for i := range n {
		metrics = append(metrics, metric(fmt.Sprintf("m%d", i), uint64(i+1), label("l", 1)))
	}
	metrics = append(metrics, metric("zz_last", 2))
	var e *evaluation

	timed(t, fmt.Sprintf("%d literal rules against %d metrics", n+1, n+1), func() {
		e = judged(t, Input{Budget: b, Report: reportOf(metrics...)})
	})

	if e.patternMatches != n+1 {
		t.Errorf("%d patterns matched, want one per name", e.patternMatches)
	}
}

func TestScaleEvaluateMatchesWaivers(t *testing.T) {
	const n = maxWaivers
	var src strings.Builder
	src.WriteString(quiet + "waivers:\n")
	metrics := make([]report.Metric, 0, n)
	findings := make([]report.Finding, 0, n)
	for i := range n {
		name := fmt.Sprintf("m%d", i)
		fmt.Fprintf(&src, "  - {metric: %s, label: id, reason: r%d}\n", name, i)
		metrics = append(metrics, metric(name, 1, label("id", 1)))
		findings = append(findings, finding(name, "id", "uuid", 0.9))
	}
	b := mustLoad(t, src.String())
	var res Result

	timed(t, fmt.Sprintf("%d waivers against %d violations", n, n), func() {
		res = judged(t, Input{Budget: b, Report: withFindings(reportOf(metrics...), findings...)}).finish()
	})

	if res.Summary.Waived != n || res.Summary.Denied != 0 {
		t.Errorf("summary = %+v", res.Summary)
	}
}

func TestScaleEvaluateWildcardRules(t *testing.T) {
	const metricCount, findingsPerMetric = 50_000, 10
	var src strings.Builder
	src.WriteString("version: 1\nmetrics:\n")
	for i := range maxWildcardRules {
		fmt.Fprintf(&src, "  - {match: \"nothing_%d_*\"}\n", i)
	}
	b := mustLoad(t, src.String())
	metrics := make([]report.Metric, 0, metricCount)
	findings := make([]report.Finding, 0, metricCount*findingsPerMetric)
	for i := range metricCount {
		name := fmt.Sprintf("m%d", i)
		metrics = append(metrics, metric(name, 1))
		for j := range findingsPerMetric {
			findings = append(findings, finding(name, fmt.Sprintf("id_%d", j), "uuid", 0.9))
		}
	}
	r := withFindings(reportOf(metrics...), findings...)
	var e *evaluation

	timed(t, fmt.Sprintf("%d wildcard rules that match nothing against %d metrics and %d findings",
		maxWildcardRules, metricCount, len(findings)), func() {
		e = judged(t, Input{Budget: b, Report: r, Baseline: &r})
		e.finish()
	})

	if len(e.ruleIndex) != metricCount || e.patternMatches != metricCount*maxWildcardRules {
		t.Errorf("%d names looked up, %d patterns matched", len(e.ruleIndex), e.patternMatches)
	}
}

// TestScaleEvaluateBoundsAHugeResult is the case of a 64 MiB report: 8
// metrics of 200,000 labels each, every label over its cap.
func TestScaleEvaluateBoundsAHugeResult(t *testing.T) {
	const metricCount, labelCount = 8, 200_000
	metrics := make([]report.Metric, 0, metricCount)
	for i := range metricCount {
		m := metric(fmt.Sprintf("metric_%d_%s", i, strings.Repeat("n", 1000)), 2)
		m.Labels = make([]report.Label, 0, labelCount)
		for j := range labelCount {
			m.Labels = append(m.Labels, report.Label{Name: fmt.Sprintf("l%d", j), DistinctValues: 2, DistinctValuesExact: true})
		}
		metrics = append(metrics, m)
	}
	head := reportOf(metrics...)
	b := mustLoad(t, "version: 1\ndefaults: {max_label_values: 1, new_labels: allow}")
	peak := watchHeap(t)
	var r Result

	timed(t, fmt.Sprintf("%d violations", metricCount*labelCount), func() {
		var err error
		if r, err = Evaluate(context.Background(), Input{Now: now, Budget: b, Report: head}); err != nil {
			t.Fatal(err)
		}
	})

	var doc bytes.Buffer
	if err := output.WriteJSON(&doc, r); err != nil {
		t.Fatal(err)
	}
	growth := peak()
	t.Logf("%d listed, JSON %d MiB, heap grew by at most %d MiB", len(r.Violations), doc.Len()>>20, growth>>20)
	if r.Summary.Denied != metricCount*labelCount || r.Summary.UnlistedViolations != metricCount*labelCount-maxListedViolations {
		t.Errorf("summary = %+v", r.Summary)
	}
	if doc.Len() > 32<<20 || growth > scaleHeap {
		t.Errorf("JSON of %d MiB, heap growth of %d MiB: the result is not bounded", doc.Len()>>20, growth>>20)
	}
}

func TestScaleInitBoundsAHostileReport(t *testing.T) {
	r := hostileForInit(100_000)
	var doc string
	var warnings []string

	timed(t, "budget init of 25 metrics with * and 100,000 heuristic names on one label", func() {
		doc, warnings = mustInit(t, r, 20)
	})

	assertBoundedInit(t, r, doc, warnings)
}

func TestScaleInitRefusesMoreMetricsThanRules(t *testing.T) {
	many := make([]report.Metric, maxRules+1)
	for i := range many {
		many[i] = metric(fmt.Sprintf("m%d", i), 1)
	}

	_, _, err := Init(reportOf(many...), 20)

	if err == nil || !strings.Contains(err.Error(), "20,000") || !strings.Contains(err.Error(), "fewer metrics") {
		t.Errorf("Init() error = %v", err)
	}
}

// TestScaleLoadLimits checks the sides of the limits that the default run
// leaves out because they hold 10,000 entries or more.
func TestScaleLoadLimits(t *testing.T) {
	for _, tt := range limitCases() {
		t.Run(tt.name, func(t *testing.T) {
			if tt.atInScale {
				timed(t, tt.name+" at the limit", func() { assertAtLimit(t, &tt) })
			}
			if tt.overInScale {
				timed(t, tt.name+" over the limit", func() { assertOverLimit(t, &tt) })
			}
		})
	}
}

func TestScaleLoadSizeLimit(t *testing.T) {
	timed(t, "a budget file of exactly 8 MiB", func() {
		if _, err := Load(strings.NewReader(padded(maxFileBytes))); err != nil {
			t.Errorf("a file of exactly 8 MiB: %v", err)
		}
	})
}

// TestScaleLoadWorstCase loads the costliest budget the limits allow: 8 MiB
// of max_values mappings of 1,000 labels each.
func TestScaleLoadWorstCase(t *testing.T) {
	var src strings.Builder
	src.WriteString("version: 1\nmetrics:\n")
	for r := 0; src.Len() < maxFileBytes-20_000; r++ {
		fmt.Fprintf(&src, "- match: r%d\n  labels: {max_values: {", r)
		for k := range maxMappingKeys {
			fmt.Fprintf(&src, "%x: 1,", k)
		}
		src.WriteString("}}\n")
	}

	timed(t, fmt.Sprintf("a budget of %d MiB of 1,000-label max_values", src.Len()>>20), func() {
		if _, err := Load(strings.NewReader(src.String())); err != nil {
			t.Errorf("Load() error = %v", err)
		}
	})
}

// watchHeap samples the heap until the returned function is called, which
// returns by how much it grew beyond its size at the start.
func watchHeap(t *testing.T) func() uint64 {
	t.Helper()
	runtime.GC()
	var start runtime.MemStats
	runtime.ReadMemStats(&start)
	var (
		mu   sync.Mutex
		peak uint64
		done = make(chan struct{})
		wg   sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			mu.Lock()
			peak = max(peak, m.HeapAlloc)
			mu.Unlock()
			select {
			case <-done:
				return
			case <-tick.C:
			}
		}
	}()
	return func() uint64 {
		close(done)
		wg.Wait()
		return max(peak, start.HeapAlloc) - start.HeapAlloc
	}
}
