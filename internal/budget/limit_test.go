package budget

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alexremn/cardinalityd/internal/output"
	"github.com/alexremn/cardinalityd/internal/report"
)

func TestBounded_KeepsTheFirstItemsOfTheOrder(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for _, tt := range []struct{ n, limit int }{{0, 3}, {2, 3}, {3, 3}, {4, 3}, {1000, 10}, {1000, 1}, {5000, 999}} {
		all := make([]int, tt.n)
		b := bounded[int]{limit: tt.limit, compare: func(x, y *int) int { return cmp.Compare(*x, *y) }}
		for i := range all {
			all[i] = r.IntN(50)
			b.add(all[i])
		}

		got, dropped := b.sorted()

		slices.Sort(all)
		want := all[:min(tt.n, tt.limit)]
		if !slices.Equal(got, want) || dropped != tt.n-len(want) {
			t.Errorf("n=%d limit=%d: kept %v (%d dropped), want %v", tt.n, tt.limit, got, dropped, want)
		}
	}
}

// overCaps is a report of n metrics of 2 series each, against a budget
// whose cap is 1: n violations.
func overCaps(t *testing.T, n int) Result {
	t.Helper()
	metrics := make([]report.Metric, 0, n)
	for i := range n {
		metrics = append(metrics, metric(fmt.Sprintf("m%05d", i), 2))
	}
	return evaluate(t, "version: 1\ndefaults: {max_series: 1, new_labels: allow}", reportOf(metrics...), nil)
}

func TestEvaluate_ListsAtMostTheLimit(t *testing.T) {
	for _, n := range []int{maxListedViolations - 1, maxListedViolations, maxListedViolations + 1} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			r := overCaps(t, n)

			listed := min(n, maxListedViolations)
			if len(r.Violations) != listed || r.Summary.UnlistedViolations != n-listed || r.Summary.Denied != n || r.Result != Fail {
				t.Errorf("%d listed, summary %+v, result %s; want %d listed and the exact counts", len(r.Violations), r.Summary, r.Result, listed)
			}
			if last := r.Violations[len(r.Violations)-1].Metric; last != fmt.Sprintf("m%05d", listed-1) {
				t.Errorf("the last listed violation is on %s: not the first %d in order", last, listed)
			}
		})
	}
}

func TestEvaluate_ListsWhatCountsFirst(t *testing.T) {
	metrics := make([]report.Metric, 0, maxListedViolations+1)
	findings := make([]report.Finding, 0, 5)
	for i := range maxListedViolations + 1 {
		metrics = append(metrics, metric(fmt.Sprintf("m%05d", i), 2, label("l", 1)))
	}
	for i := range 5 {
		findings = append(findings, finding("m00000", "l", "uuid", 0.9), finding(fmt.Sprintf("m%05d", i), "l", "hex-id", 0.8))
	}
	head := withFindings(reportOf(metrics...), findings...)
	src := "version: 1\ndefaults: {max_series: 1, findings: warn, new_labels: allow}"

	first := evaluate(t, src, head, nil)
	second := evaluate(t, src, head, nil)

	if len(first.Violations) != maxListedViolations || first.Summary.UnlistedViolations != 11 || first.Summary.Warned != 10 {
		t.Fatalf("%d listed, summary %+v", len(first.Violations), first.Summary)
	}
	if slices.ContainsFunc(first.Violations, func(v Violation) bool { return v.Level == Warn }) {
		t.Error("a warned violation is listed while denied ones are not")
	}
	if encode(t, first.Violations) != encode(t, second.Violations) {
		t.Error("two evaluations of the same input list different violations")
	}
}

func TestEvaluate_ListsAtMostTheLimitOfIncompleteEntries(t *testing.T) {
	metrics := make([]report.Metric, 0, maxListedIncomplete+1)
	for i := range maxListedIncomplete + 1 {
		m := metric(fmt.Sprintf("m%05d", i), 1)
		m.Complete = false
		metrics = append(metrics, m)
	}
	head := reportOf(metrics...)
	head.Summary.TotalSeries++

	r := evaluate(t, quiet, head, nil)

	if len(r.Incomplete) != maxListedIncomplete || r.Summary.UnlistedIncomplete != 2 || r.Summary.Incomplete != maxListedIncomplete+2 {
		t.Errorf("%d listed, summary %+v", len(r.Incomplete), r.Summary)
	}
	if r.Incomplete[0].Kind != incompleteCoverage {
		t.Errorf("the coverage entry is not listed first: %+v", r.Incomplete[0])
	}
	table := render(t, func(b *bytes.Buffer) error { return WriteTable(b, r, 0) })
	if !strings.Contains(table, "… 2 more incomplete entries not shown; `--format json` lists 10,000 of all 10,002 incomplete entries") {
		t.Errorf("the table does not say what the JSON lists:\n%s", table[len(table)-300:])
	}
}

func TestRenderers_SayWhatTheJSONLists(t *testing.T) {
	r := overCaps(t, maxListedViolations+1)

	for name, out := range map[string]string{
		"table":    render(t, func(b *bytes.Buffer) error { return WriteTable(b, r, 50) }),
		"markdown": render(t, func(b *bytes.Buffer) error { return WriteMarkdown(b, r, 50) }),
		"github":   render(t, func(b *bytes.Buffer) error { return WriteGitHub(b, r, 50) }),
	} {
		if !strings.Contains(out, "… 9,951 more violations not shown; `--format json` lists 10,000 of all 10,001 violations") {
			t.Errorf("%s does not say what the JSON lists:\n%s", name, out[len(out)-300:])
		}
	}
	if err := validateErr(t, encode(t, r)); err != nil {
		t.Errorf("a result over the limit violates the schema: %v", err)
	}
}

// TestEvaluate_BoundsAHugeResult is the case of a 64 MiB report: 8 metrics
// of 200,000 labels each, every label over its cap.
func TestEvaluate_BoundsAHugeResult(t *testing.T) {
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

	start := time.Now()
	r, err := Evaluate(context.Background(), Input{Now: now, Budget: b, Report: head})
	elapsed := time.Since(start)

	if err != nil {
		t.Fatal(err)
	}
	var doc bytes.Buffer
	if err := output.WriteJSON(&doc, r); err != nil {
		t.Fatal(err)
	}
	growth := peak()
	t.Logf("%d violations, %d listed: %v, JSON %d MiB, heap grew by at most %d MiB during the evaluation",
		r.Summary.Denied, len(r.Violations), elapsed, doc.Len()>>20, growth>>20)
	if r.Summary.Denied != metricCount*labelCount || r.Summary.UnlistedViolations != metricCount*labelCount-maxListedViolations {
		t.Errorf("summary = %+v", r.Summary)
	}
	if doc.Len() > 32<<20 {
		t.Errorf("the JSON is %d MiB: the list is not bounded", doc.Len()>>20)
	}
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
