package budget

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/report"
)

// The tests in this file prove the cost of an evaluation by counting the
// work it does, never by the clock: what they show must not depend on the
// machine. scale_test.go measures the time of the large inputs.

// literalRules is a budget of n literal rules m0…m(n-1), after one wildcard
// rule that matches only zz_last.
func literalRules(t *testing.T, n int) *Budget {
	t.Helper()
	var src strings.Builder
	src.WriteString(quiet + "metrics:\n  - {match: \"zz_*\", max_series: 1}\n")
	for i := range n {
		fmt.Fprintf(&src, "  - {match: m%d, max_series: %d}\n", i, i+1)
	}
	return mustLoad(t, src.String())
}

func judged(t *testing.T, in Input) *evaluation {
	t.Helper()
	in.Now = now
	e, err := judge(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// TestEvaluate_FindsRulesWithoutScanningThem: a literal rule is found by its
// name, so the wildcard patterns matched do not grow with the number of
// literal rules.
func TestEvaluate_FindsRulesWithoutScanningThem(t *testing.T) {
	const metricCount = 200
	metrics := make([]report.Metric, 0, metricCount+1)
	for i := range metricCount {
		metrics = append(metrics, metric(fmt.Sprintf("m%d", i), uint64(i+1), label("l", 1)))
	}
	metrics = append(metrics, metric("zz_last", 2))
	head := reportOf(metrics...)

	few := judged(t, Input{Budget: literalRules(t, metricCount), Report: head})
	many := judged(t, Input{Budget: literalRules(t, 10*metricCount), Report: head})

	// Each name is matched against the one wildcard rule, which comes first.
	for name, e := range map[string]*evaluation{"200 literal rules": few, "2,000 literal rules": many} {
		if e.patternMatches != metricCount+1 || len(e.ruleIndex) != metricCount+1 {
			t.Errorf("%s: %d patterns matched for %d names, want one each", name, e.patternMatches, len(e.ruleIndex))
		}
	}
	res := few.finish()
	if res.Summary.MetricsChecked != metricCount+1 || len(res.Violations) != 1 || res.Violations[0].Metric != "zz_last" {
		t.Errorf("summary = %+v, violations = %q", res.Summary, brief(res))
	}
	for i, u := range res.Rules {
		if u.Matched != 1 {
			t.Fatalf("rule %d matched %d metrics, want 1", i, u.Matched)
		}
	}
}

// TestEvaluate_MatchesWaiversWithoutScanningThem: a violation is matched to
// its waivers by key, so the lookups do not grow with the number of
// waivers.
func TestEvaluate_MatchesWaiversWithoutScanningThem(t *testing.T) {
	const violationCount = 100
	waivers := func(n int) *Budget {
		var src strings.Builder
		src.WriteString(quiet + "waivers:\n")
		for i := range n {
			fmt.Fprintf(&src, "  - {metric: m%d, label: id, reason: r%d}\n", i, i)
		}
		return mustLoad(t, src.String())
	}
	metrics := make([]report.Metric, 0, violationCount)
	findings := make([]report.Finding, 0, violationCount)
	for i := range violationCount {
		name := fmt.Sprintf("m%d", i)
		metrics = append(metrics, metric(name, 1, label("id", 1)))
		findings = append(findings, finding(name, "id", "uuid", 0.9))
	}
	head := withFindings(reportOf(metrics...), findings...)

	few := judged(t, Input{Budget: waivers(violationCount), Report: head})
	many := judged(t, Input{Budget: waivers(20 * violationCount), Report: head})

	for name, e := range map[string]*evaluation{"100 waivers": few, "2,000 waivers": many} {
		if e.waivers.lookups != violationCount {
			t.Errorf("%s: %d waiver lookups for %d violations, want one each", name, e.waivers.lookups, violationCount)
		}
	}
	res := few.finish()
	if res.Summary.Waived != violationCount || res.Summary.Denied != 0 {
		t.Errorf("summary = %+v", res.Summary)
	}
	for i, w := range res.Waivers {
		if w.Status != waiverApplied || w.Matched != 1 {
			t.Fatalf("waiver %d = %+v", i, w)
		}
	}
}

// TestEvaluate_LooksUpEachNameOnce: with wildcard rules only, each distinct
// metric name is matched against them once, however often the findings and
// the baseline repeat it, and each distinct label name against
// ignore_labels once.
func TestEvaluate_LooksUpEachNameOnce(t *testing.T) {
	const ruleCount, metricCount, findingsPerMetric = 50, 500, 10
	var src strings.Builder
	src.WriteString("version: 1\nmetrics:\n")
	for i := range ruleCount {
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

	e := judged(t, Input{Budget: b, Report: r, Baseline: &r})

	if len(e.ruleIndex) != metricCount || e.patternMatches != metricCount*ruleCount || len(e.ignoredLabel) != findingsPerMetric {
		t.Errorf("%d names looked up, %d patterns matched, %d ignore_labels decisions; want %d, %d and %d",
			len(e.ruleIndex), e.patternMatches, len(e.ignoredLabel), metricCount, metricCount*ruleCount, findingsPerMetric)
	}
	if res := e.finish(); len(res.Violations) != 0 || res.Summary.PreexistingFindings != len(findings) {
		t.Errorf("summary = %+v, %d violations", res.Summary, len(res.Violations))
	}
}

// TestEvaluate_MatchesEachNameOnce checks the same on a small mixed input:
// the rules are looked up once per distinct metric name, and ignore_labels
// once per distinct label name, however often the report's metrics,
// findings and baseline repeat them.
func TestEvaluate_MatchesEachNameOnce(t *testing.T) {
	b := mustLoad(t, "version: 1\ndefaults: {ignore_labels: [\"job\", \"k8s_*\"]}\nmetrics: [{match: \"a*\"}, {match: \"b*\"}, {match: c}]")
	head := withFindings(reportOf(
		metric("a1", 1, label("job", 1), label("x", 1)),
		metric("b1", 1, label("job", 1), label("y", 1)),
		metric("c", 1, label("x", 1)),
	), finding("a1", "x", "uuid", 0.9), finding("a1", "x", "hex-id", 0.9), finding("ghost", "z", "uuid", 0.9), finding("c", "x", "uuid", 0.9))
	base := withFindings(reportOf(metric("a1", 1, label("job", 1)), metric("b1", 1), metric("gone", 1)), finding("a1", "job", "uuid", 0.9))

	e := judged(t, Input{Budget: b, Report: head, Baseline: &base})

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
