package budget

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/output"
	"github.com/alexremn/cardinalityd/internal/report"
)

func TestEvaluate_Incomplete(t *testing.T) {
	head := reportOf(metric("m", 10, label("l", 10), label("new", 2)), metric("n", 5))
	head.Metrics[0].Complete = false
	head.Summary.TotalSeries = 100
	partialBase := reportOf(metric("m", 10, label("l", 10)))
	partialBase.Summary.TotalSeries = 50
	incompleteMetricBase := reportOf(metric("m", 10, label("l", 10)), metric("n", 5))
	incompleteMetricBase.Metrics[0].Complete = false
	src := "version: 1\ndefaults: {max_series: 5, new_metrics: deny}\n"

	t.Run("without a baseline", func(t *testing.T) {
		r := evaluate(t, src, head, nil)

		got := incompleteBrief(r)
		if !slices.Equal(got, []string{"coverage", "metric m"}) {
			t.Errorf("incomplete = %q", got)
		}
		if !slices.Equal(brief(r), []string{"max_series deny m"}) {
			t.Errorf("an incomplete metric's violations are reported as usual: %q", brief(r))
		}
		if msg := r.Incomplete[0].Message; !strings.Contains(msg, "2 metrics holding 15 of 100 series") || !strings.Contains(msg, "not checked") {
			t.Errorf("coverage message = %q", msg)
		}
	})
	t.Run("a new metric against a partial baseline", func(t *testing.T) {
		r := evaluate(t, src, head, &partialBase)

		if got := incompleteBrief(r); !slices.Equal(got, []string{"coverage", "baseline new_metric n", "metric m"}) {
			t.Errorf("incomplete = %q", got)
		}
		if slices.ContainsFunc(r.Violations, func(v Violation) bool { return v.Rule == ruleNewMetric }) {
			t.Errorf("a metric outside a partial baseline is not a violation: %q", brief(r))
		}
	})
	t.Run("a new label on a metric incomplete in the baseline", func(t *testing.T) {
		r := evaluate(t, src, head, &incompleteMetricBase)

		if got := incompleteBrief(r); !slices.Equal(got, []string{"coverage", "baseline new_label m/new", "metric m"}) {
			t.Errorf("incomplete = %q", got)
		}
		if slices.ContainsFunc(r.Violations, func(v Violation) bool { return v.Rule == ruleNewLabel }) {
			t.Errorf("a label of a metric incomplete in the baseline is not a violation: %q", brief(r))
		}
	})
}

func incompleteBrief(r Result) []string {
	out := make([]string, 0, len(r.Incomplete))
	for _, e := range r.Incomplete {
		out = append(out, strings.Join(strings.Fields(e.Kind+" "+e.Rule+" "+strings.Trim(e.Metric+"/"+e.Label, "/")), " "))
	}
	return out
}

func TestEvaluate_Warnings(t *testing.T) {
	head := reportOf(metric("m", 10))
	head.Warnings = []string{"one", "two"}
	base := reportOf(metric("m", 10))
	base.Warnings = []string{"three"}
	owned := reportOf(metric("m", 10))
	owned.Owners = []report.Owner{{Owner: "payments", Series: 10}}
	partialOldReport := reportOf(metric("m", 10))
	partialOldReport.Summary.TotalSeries, partialOldReport.Summary.EstimatedMonthlyCostUSD = 20, 5
	tests := []struct {
		name string
		src  string
		head report.Report
		base *report.Report
		want []string
	}{
		{"report and baseline warnings", "version: 1", head, &base, []string{"the report has 2 warnings of its own", "the baseline has 1 warning of its own"}},
		{"a baseline that barely overlaps", "version: 1\ndefaults: {new_labels: warn}",
			reportOf(metric("m", 1), metric("a", 1), metric("b", 1)), ptr(reportOf(metric("m", 1), metric("x", 1), metric("y", 1), metric("z", 1))),
			[]string{"only 1 of the report's 3 metrics are in the baseline, so the labels of the others could not be compared",
				"only 1 of the baseline's 4 metrics are in the report, so the capture of the report may be incomplete"}},
		{"one metric on each side, shared", "version: 1\ndefaults: {new_labels: warn}", reportOf(metric("m", 1)), ptr(reportOf(metric("m", 1))), nil},
		{"one of three metrics in a baseline of three", "version: 1\ndefaults: {new_labels: warn}",
			reportOf(metric("m", 1), metric("a", 1), metric("b", 1)), ptr(reportOf(metric("m", 1), metric("x", 1), metric("y", 1))),
			[]string{"only 1 of the report's 3 metrics are in the baseline, so the labels of the others could not be compared",
				"only 1 of the baseline's 3 metrics are in the report, so the capture of the report may be incomplete"}},
		{"a baseline that overlaps by half", "version: 1", reportOf(metric("m", 1), metric("a", 1)), ptr(reportOf(metric("m", 1), metric("x", 1))), nil},
		{"a budget that ignores every metric", "version: 1\ndefaults: {new_labels: allow}\nmetrics: [{match: \"*\", ignore: true}]", reportOf(metric("m", 1)), nil,
			[]string{"the budget ignores every metric of the report (metrics_checked is 0), so no per-metric or per-label rule judged anything"}},
		{"ignore_labels that matches every label", "version: 1\ndefaults: {new_labels: allow, ignore_labels: [\"*\"]}",
			reportOf(metric("m", 1, label("l", 1)), metric("n", 1)), nil,
			[]string{"defaults.ignore_labels matches every label of the metrics that were checked, so no per-label rule judged anything"}},
		{"ignore_labels with metrics without labels", "version: 1\ndefaults: {new_labels: allow, ignore_labels: [\"*\"]}", reportOf(metric("m", 1)), nil, nil},
		{"a baseline nothing needs", quiet, reportOf(metric("m", 10)), &base,
			[]string{"the baseline has 1 warning of its own", "a baseline was given, but the budget has no rule relative to a baseline " +
				"(new_metrics, new_labels or growth), so it only decided which findings were already there"}},
		{"a baseline nothing uses", "version: 1\ndefaults: {new_labels: allow, findings: allow}", reportOf(metric("m", 10)), ptr(reportOf(metric("m", 10))),
			[]string{"a baseline was given, but the budget has no rule relative to a baseline (new_metrics, new_labels or growth), so it was not used"}},
		{"an owner the report lacks", quiet + "owners: [{owner: payments, max_series: 5}, {owner: search, max_series: 5}]", owned, nil,
			[]string{`owner "search" of the budget is not in the report, so its caps were not checked`}},
		{"no total cost in a partial report", quiet + "pricing: selfhosted\ntotal: {max_monthly_cost_usd: 10}", partialOldReport, nil,
			[]string{"the report has no total cost and analysed only part of its series, so the total cost cap was judged on the cost of the analysed series"}},
		{"no total cost without a cost cap", quiet, partialOldReport, nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := evaluate(t, tt.src, tt.head, tt.base).Warnings

			if !slices.Equal(got, append([]string{}, tt.want...)) {
				t.Errorf("warnings =\n%q\nwant\n%q", got, tt.want)
			}
		})
	}
}

func TestEvaluate_TotalCostOfAnOldReport(t *testing.T) {
	old := reportOf(metric("m", 10))
	old.Summary.EstimatedMonthlyCostUSD = 12

	r := evaluate(t, quiet+"pricing: selfhosted\ntotal: {max_monthly_cost_usd: 10}", old, nil)

	if got := brief(r); !slices.Equal(got, []string{"total_max_monthly_cost_usd deny"}) || *r.Violations[0].Actual != 12 || len(r.Warnings) != 0 {
		t.Errorf("violations = %q, warnings = %q: a complete old report's analysed cost is its total cost", got, r.Warnings)
	}
}

func TestEvaluate_RefusesInputsThatCannotBeJudged(t *testing.T) {
	otlp := reportOf(metric("m", 1))
	otlp.Source.Type = "otlp"
	datadog := reportOf(metric("m", 1))
	datadog.Pricing.Provider = "datadog"
	tests := []struct {
		name string
		src  string
		head report.Report
		base *report.Report
		want []string
	}{
		{"a report without metrics", "version: 1", reportOf(), nil, []string{"the report has no metrics", "nothing to check"}},
		{"an empty baseline", "version: 1", reportOf(metric("m", 1)), ptr(reportOf()), []string{"the baseline has no metrics", "--no-baseline"}},
		{"a baseline of another source", "version: 1", reportOf(metric("m", 1)), &otlp,
			[]string{`different kinds of source ("otlp" and "scrape")`, "same kind"}},
		{"other prices", "version: 1\npricing: selfhosted\ntotal: {max_monthly_cost_usd: 1}", datadog, nil,
			[]string{`"selfhosted"`, `"datadog"`, `build the report with the pricing provider "selfhosted"`}},
		{"other prices for an owner cap", "version: 1\npricing: selfhosted\nowners: [{owner: a, max_monthly_cost_usd: 1}]", datadog, nil, []string{`"datadog"`}},
		{"a baseline with no metric of the report", "version: 1", reportOf(metric("m", 1)), ptr(reportOf(metric("other", 1))),
			[]string{"no metric in common", "do not describe the same", "capture failed", "--no-baseline"}},
		{"owners without owners", "version: 1\nowners: [{owner: a, max_series: 1}]", reportOf(metric("m", 1)), nil,
			[]string{"no owners", "--teams", "VictoriaMetrics and Mimir's cardinality API"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Evaluate(context.Background(), Input{Now: now, Budget: mustLoad(t, tt.src), Report: tt.head, Baseline: tt.base})

			if err == nil {
				t.Fatalf("Evaluate() passed, want an error containing %q", tt.want)
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not contain %q", err, w)
				}
			}
		})
	}
}

func TestEvaluate_PricingOnlyMattersWithACostCap(t *testing.T) {
	datadog := reportOf(metric("m", 1))
	datadog.Pricing.Provider = "datadog"

	if r := evaluate(t, quiet+"pricing: selfhosted\ntotal: {max_series: 5}", datadog, nil); r.Result != Pass {
		t.Errorf("result = %s", r.Result)
	}
}

func TestEvaluate_SkippedRulesAndReferences(t *testing.T) {
	head := reportOf(metric("m", 1))
	src := "version: 1\ndefaults: {new_metrics: warn}\ngrowth: {max_series_increase: 5}\n"

	without := evaluate(t, src, head, nil)
	with := evaluate(t, src, head, ptr(reportOf(metric("m", 1))))

	if strings.Join(without.SkippedRules, " ") != "new_metric new_label growth_max_series_increase" || without.Baseline != nil {
		t.Errorf("without a baseline: skipped = %q, baseline = %+v", without.SkippedRules, without.Baseline)
	}
	if with.SkippedRules == nil || len(with.SkippedRules) != 0 || with.Baseline == nil || with.Baseline.TotalSeries != 1 {
		t.Errorf("with a baseline: skipped = %#v, baseline = %+v", with.SkippedRules, with.Baseline)
	}
	r := without
	if r.SchemaVersion != "1" || r.Kind != "check" || r.Tool.Version != "test" || r.EvaluatedAt != "2026-11-14T12:00:00Z" ||
		r.Budget != (FileRef{File: "budget.yaml", Version: 1}) || r.Report.GeneratedAt != "2026-11-14T11:00:00Z" || r.Report.AnalyzedMetrics != 1 {
		t.Errorf("result header = %+v", r)
	}
	if r.Violations == nil || r.Incomplete == nil || r.Rules == nil || r.Waivers == nil || r.Warnings == nil {
		t.Errorf("a list is nil: %+v", r)
	}
}

func TestEvaluate_StopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := Evaluate(ctx, Input{Now: now, Budget: mustLoad(t, quiet), Report: reportOf(metric("m", 1))})

	if !errors.Is(err, context.Canceled) {
		t.Errorf("Evaluate() error = %v, want context.Canceled", err)
	}
}

func TestEvaluate_SumsAnOwnerListedTwice(t *testing.T) {
	head := reportOf(metric("m", 10))
	head.Owners = []report.Owner{{Owner: "a", Series: 5}, {Owner: "a", Series: 5}}

	if got := brief(evaluate(t, quiet+"owners: [{owner: a, max_series: 9}]", head, nil)); !slices.Equal(got, []string{"owner_max_series deny a"}) {
		t.Errorf("violations = %q", got)
	}
}

// countingContext counts how often the evaluation asks whether it should
// stop.
type countingContext struct {
	context.Context
	n *int
}

func (c countingContext) Err() error {
	*c.n++
	return nil
}

func TestEvaluate_ChecksTheContextInEveryLoop(t *testing.T) {
	const large = 3 * ctxCheckEvery
	findings := func(n int) []report.Finding {
		out := make([]report.Finding, 0, n)
		for i := range n {
			out = append(out, finding("m", fmt.Sprintf("l%d", i), "uuid", 0.9))
		}
		return out
	}
	metrics := func(n int) []report.Metric {
		out := make([]report.Metric, 0, n)
		out = append(out, metric("m", 1))
		for i := range n - 1 {
			out = append(out, metric(fmt.Sprintf("x%d", i), 1))
		}
		return out
	}
	owners := func(n int) []report.Owner {
		out := make([]report.Owner, 0, n)
		for i := range n {
			out = append(out, report.Owner{Owner: fmt.Sprintf("o%d", i), Series: 1})
		}
		return out
	}
	tests := []struct {
		name  string
		input func(n int) Input
	}{
		{"the report's metrics", func(n int) Input { return Input{Report: reportOf(metrics(n)...)} }},
		{"the report's findings", func(n int) Input { return Input{Report: withFindings(reportOf(metric("m", 1)), findings(n)...)} }},
		{"the baseline's findings", func(n int) Input {
			return Input{Report: reportOf(metric("m", 1)), Baseline: ptr(withFindings(reportOf(metric("m", 1)), findings(n)...))}
		}},
		{"the baseline's metrics", func(n int) Input {
			return Input{Report: reportOf(metric("m", 1)), Baseline: ptr(reportOf(metrics(n)...))}
		}},
		{"the report's owners", func(n int) Input {
			r := reportOf(metric("m", 1))
			r.Owners = owners(n)
			return Input{Report: r, Budget: mustLoad(t, quiet+"owners: [{owner: o0, max_series: 5}]")}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := func(n int) int {
				in := tt.input(n)
				if in.Budget == nil {
					in.Budget = mustLoad(t, quiet)
				}
				count := 0
				in.Now = now
				if _, err := Evaluate(countingContext{Context: context.Background(), n: &count}, in); err != nil {
					t.Fatal(err)
				}
				return count
			}

			small, big := calls(1), calls(large)

			if big < small+2 {
				t.Errorf("the context was asked %d times for 1 item and %d times for %d: this loop does not check it", small, big, large)
			}
		})
	}
}

func TestEvaluate_CostsStayFinite(t *testing.T) {
	head := reportOf(metric("m", 10))
	head.Owners = []report.Owner{{Owner: "a", Series: 5, EstimatedMonthlyCostUSD: 1e308}, {Owner: "a", Series: 5, EstimatedMonthlyCostUSD: 1e308}}

	r := evaluate(t, quiet+"pricing: selfhosted\nowners: [{owner: a, max_monthly_cost_usd: 1}]", head, nil)

	if len(r.Violations) != 1 || math.IsInf(*r.Violations[0].Actual, 0) {
		t.Fatalf("violations = %+v", r.Violations)
	}
	if err := output.WriteJSON(io.Discard, r); err != nil {
		t.Errorf("the result cannot be written as JSON: %v", err)
	}
}

func TestEvaluate_ActualNeverReadsAsTheLimit(t *testing.T) {
	head := reportOf(metric("m", 2_812_501))
	head.Summary.TotalEstimatedMonthlyCostUSD = 100.004
	head.Owners = []report.Owner{{Owner: "a", Series: 1, EstimatedMonthlyCostUSD: 0.004}}
	base := reportOf(metric("m", 2_500_000))
	src := "version: 1\ndefaults: {new_labels: allow}\npricing: selfhosted\ntotal: {max_monthly_cost_usd: 100}\n" +
		"owners: [{owner: a, max_monthly_cost_usd: 0.001}]\ngrowth: {max_series_increase_percent: 12.5}\n"

	r := evaluate(t, src, head, &base)

	want := map[string]string{
		ruleTotalMaxCost:     "the estimated total cost is $100.004 a month, more than the cap of $100",
		ruleOwnerMaxCost:     `owner "a" costs an estimated $0.004 a month, more than the cap of $0.001`,
		ruleGrowthMaxPercent: "an increase of 12.5001%, more than the cap of 12.5%",
	}
	if len(r.Violations) != len(want) {
		t.Fatalf("violations = %q", brief(r))
	}
	for _, v := range r.Violations {
		if *v.Actual <= *v.Limit || !strings.Contains(v.Message, want[v.Rule]) {
			t.Errorf("%s: actual %v, limit %v, message %q; want a larger actual and %q", v.Rule, *v.Actual, *v.Limit, v.Message, want[v.Rule])
		}
	}
	markdown := new(strings.Builder)
	if err := WriteMarkdown(markdown, r, 0); err != nil {
		t.Fatal(err)
	}
	for _, row := range []string{"| $100.004 | $100 |", "| $0.004 | $0.001 |", "| 12.5001% | 12.5% |"} {
		if !strings.Contains(markdown.String(), row) {
			t.Errorf("markdown lacks %q:\n%s", row, markdown)
		}
	}
}

// cancelAfter is a context that reports itself cancelled once Err has
// been asked n times.
type cancelAfter struct {
	context.Context
	n *int
}

func (c cancelAfter) Err() error {
	if *c.n <= 0 {
		return context.Canceled
	}
	*c.n--
	return nil
}

func TestEvaluate_StopsWhereverItIsCancelled(t *testing.T) {
	head := withFindings(reportOf(metric("m", 1, label("l", 1)), metric("n", 1)), finding("m", "l", "uuid", 0.9))
	head.Owners = []report.Owner{{Owner: "a", Series: 2}}
	base := withFindings(reportOf(metric("m", 1)), finding("m", "x", "uuid", 0.9))
	in := Input{Now: now, Budget: mustLoad(t, "version: 1\nowners: [{owner: a, max_series: 5}]"), Report: head, Baseline: &base}
	checks := 0
	if _, err := Evaluate(countingContext{Context: context.Background(), n: &checks}, in); err != nil {
		t.Fatal(err)
	}

	for allowed := range checks {
		left := allowed
		if _, err := Evaluate(cancelAfter{Context: context.Background(), n: &left}, in); !errors.Is(err, context.Canceled) {
			t.Errorf("cancelled after %d of %d checks: error = %v", allowed, checks, err)
		}
	}
}

func TestEvaluate_SaturatesAnOwnersSeries(t *testing.T) {
	head := reportOf(metric("m", 10))
	head.Owners = []report.Owner{{Owner: "a", Series: math.MaxUint64}, {Owner: "a", Series: math.MaxUint64}}

	r := evaluate(t, quiet+"owners: [{owner: a, max_series: 1}]", head, nil)

	if len(r.Violations) != 1 || *r.Violations[0].Actual != math.MaxUint64 {
		t.Errorf("violations = %+v", r.Violations)
	}
}

func TestRoundUpAbove_KeepsAValueRoundingCannotTellFromTheLimit(t *testing.T) {
	if got := roundUpAbove(12.50004, 12.5); got != 12.5001 {
		t.Errorf("roundUpAbove(12.50004, 12.5) = %v", got)
	}
	p := math.Nextafter(7e28, math.Inf(1))
	if got := roundUpAbove(p, 7e28); got != p {
		t.Errorf("roundUpAbove(%v, 7e28) = %v, want %v", p, got, p)
	}
}

func TestEvaluate_PreexistingFindingsCountForTheirWaivers(t *testing.T) {
	head := withFindings(reportOf(metric("m", 1, label("l", 1), label("x", 1))), finding("m", "l", "uuid", 0.9))
	src := quiet + "waivers:\n" +
		"  - {metric: m, label: l, reason: accepted}\n" +
		"  - {metric: m, label: x, reason: matches nothing}\n" +
		"  - {metric: m, label: l, reason: old, expires: 2026-01-01}\n"

	r := evaluate(t, src, head, &head)

	got := make([]string, 0, len(r.Waivers))
	for _, w := range r.Waivers {
		got = append(got, fmt.Sprintf("%s:%d", w.Status, w.Matched))
	}
	if strings.Join(got, " ") != "applied:1 unused:0 expired:1" || len(r.Violations) != 0 || r.Summary.PreexistingFindings != 1 {
		t.Errorf("waivers %s, %d violations, summary %+v: a waiver of a pre-existing finding is in use, and the finding is no violation",
			got, len(r.Violations), r.Summary)
	}
}
