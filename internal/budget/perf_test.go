package budget

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/alexremn/cardinalityd/internal/report"
)

// perfLimit leaves room for the race detector on a loaded machine; the
// quadratic versions of these loops take far longer.
const perfLimit = 10 * time.Second

func timeEvaluate(t *testing.T, b *Budget, r report.Report) (Result, time.Duration) {
	t.Helper()
	start := time.Now()
	res, err := Evaluate(context.Background(), Input{Now: now, Budget: b, Report: r})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	return res, elapsed
}

func TestEvaluate_FindsRulesWithoutScanningThem(t *testing.T) {
	const n = maxRules
	var src strings.Builder
	src.WriteString(quiet + "metrics:\n  - {match: \"zz_*\", max_series: 1}\n")
	metrics := make([]report.Metric, 0, n)
	for i := range n - 1 {
		fmt.Fprintf(&src, "  - {match: m%d, max_series: %d}\n", i, i+1)
		metrics = append(metrics, metric(fmt.Sprintf("m%d", i), uint64(i+1), label("l", 1)))
	}
	metrics = append(metrics, metric("zz_last", 2))
	b := mustLoad(t, src.String())

	res, elapsed := timeEvaluate(t, b, reportOf(metrics...))

	t.Logf("%d literal rules against %d metrics: %v (ceiling %v)", n, n, elapsed, perfLimit)
	if elapsed > perfLimit {
		t.Errorf("took %v, want well under %v", elapsed, perfLimit)
	}
	if res.Summary.MetricsChecked != n || len(res.Violations) != 1 || res.Violations[0].Metric != "zz_last" {
		t.Errorf("summary = %+v, violations = %q", res.Summary, brief(res))
	}
	for i, u := range res.Rules {
		if u.Matched != 1 {
			t.Fatalf("rule %d matched %d metrics, want 1", i, u.Matched)
		}
	}
}

func TestEvaluate_MatchesWaiversWithoutScanningThem(t *testing.T) {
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

	res, elapsed := timeEvaluate(t, b, withFindings(reportOf(metrics...), findings...))

	t.Logf("%d waivers against %d violations: %v (ceiling %v)", n, n, elapsed, perfLimit)
	if elapsed > perfLimit {
		t.Errorf("took %v, want well under %v", elapsed, perfLimit)
	}
	if res.Summary.Waived != n || res.Summary.Denied != 0 {
		t.Errorf("summary = %+v", res.Summary)
	}
	for i, w := range res.Waivers {
		if w.Status != waiverApplied || w.Matched != 1 {
			t.Fatalf("waiver %d = %+v", i, w)
		}
	}
}

func TestEvaluate_LooksUpEachNameOnce(t *testing.T) {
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
	// The baseline has the same findings, so that every finding reaches the
	// rule lookup and none becomes a violation.
	r := withFindings(reportOf(metrics...), findings...)

	start := time.Now()
	e, err := judge(context.Background(), Input{Now: now, Budget: b, Report: r, Baseline: &r})
	if err != nil {
		t.Fatal(err)
	}
	res := e.finish()
	elapsed := time.Since(start)

	if len(e.ruleIndex) != metricCount || len(e.ignoredLabel) != findingsPerMetric {
		t.Errorf("%d rule lookups and %d ignore_labels decisions, want %d and %d: one per distinct name",
			len(e.ruleIndex), len(e.ignoredLabel), metricCount, findingsPerMetric)
	}
	t.Logf("%d wildcard rules that match nothing against %d metrics and %d findings: %v (ceiling %v)",
		maxWildcardRules, metricCount, len(findings), elapsed, perfLimit)
	if elapsed > perfLimit {
		t.Errorf("took %v, want well under %v", elapsed, perfLimit)
	}
	if res.Summary.MetricsChecked != metricCount || len(res.Violations) != 0 || res.Summary.PreexistingFindings != len(findings) {
		t.Errorf("summary = %+v, %d violations", res.Summary, len(res.Violations))
	}
}

// TestEvaluate_MatchesEachNameOnce checks what the timed tests rely on,
// without a clock: the rules are looked up once per distinct metric name,
// and ignore_labels once per distinct label name, however often the
// report's metrics, findings and baseline repeat them.
func TestEvaluate_MatchesEachNameOnce(t *testing.T) {
	b := mustLoad(t, "version: 1\ndefaults: {ignore_labels: [\"job\", \"k8s_*\"]}\nmetrics: [{match: \"a*\"}, {match: \"b*\"}, {match: c}]")
	head := withFindings(reportOf(
		metric("a1", 1, label("job", 1), label("x", 1)),
		metric("b1", 1, label("job", 1), label("y", 1)),
		metric("c", 1, label("x", 1)),
	), finding("a1", "x", "uuid", 0.9), finding("a1", "x", "hex-id", 0.9), finding("ghost", "z", "uuid", 0.9), finding("c", "x", "uuid", 0.9))
	base := withFindings(reportOf(metric("a1", 1, label("job", 1)), metric("b1", 1), metric("gone", 1)), finding("a1", "job", "uuid", 0.9))

	e, err := judge(context.Background(), Input{Now: now, Budget: b, Report: head, Baseline: &base})

	if err != nil {
		t.Fatal(err)
	}
	// Metrics a1, b1, c of the report, ghost of a finding, gone of the
	// baseline (removed, so judged by no rule but still looked up).
	if got := len(e.ruleIndex); got != 5 {
		t.Errorf("%d rule lookups, want one per distinct metric name (5): %v", got, e.ruleIndex)
	}
	// Labels job, x, y of the metrics and z of a finding.
	if got := len(e.ignoredLabel); got != 4 {
		t.Errorf("%d ignore_labels decisions, want one per distinct label name (4): %v", got, e.ignoredLabel)
	}
}
