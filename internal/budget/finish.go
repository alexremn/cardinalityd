package budget

import (
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/alexremn/cardinalityd/internal/output"
	"github.com/alexremn/cardinalityd/internal/report"
)

// finish assembles the result: the first violations and incomplete entries
// in order, and the counts of all of them.
func (e *evaluation) finish() Result {
	r := &e.in.Report
	if s := r.Summary; s.AnalyzedSeries < s.TotalSeries {
		e.addIncomplete(Incomplete{Kind: incompleteCoverage, Message: fmt.Sprintf(
			"the report analysed %s holding %s of %s series: the per-metric, per-label and owner rules were judged "+
				"for those only, and metrics outside the report were not checked",
			output.Plural(uint64(len(r.Metrics)), "metric"), output.Count(s.AnalyzedSeries), output.Count(s.TotalSeries))})
	}
	violations, unlistedViolations := e.violations.sorted()
	incomplete, unlistedIncomplete := e.incomplete.sorted()
	e.summary.Incomplete = e.incomplete.added
	e.summary.UnlistedViolations, e.summary.UnlistedIncomplete = unlistedViolations, unlistedIncomplete

	res := Result{
		SchemaVersion: SchemaVersion,
		Kind:          Kind,
		Tool:          report.Tool{Name: report.ToolName, Version: e.in.ToolVersion},
		EvaluatedAt:   e.in.Now.UTC().Format(time.RFC3339),
		Result:        Pass,
		Budget:        FileRef{File: e.in.BudgetFile, Version: 1},
		Report:        reportRef(r),
		Summary:       e.summary,
		Violations:    violations,
		Incomplete:    incomplete,
		Rules:         make([]RuleUse, 0, len(e.b.rules)),
		Waivers:       e.waivers.uses(),
		SkippedRules:  []string{},
		Warnings:      e.warnings(),
	}
	if e.summary.Denied > 0 {
		res.Result = Fail
	}
	if e.in.Baseline != nil {
		ref := reportRef(e.in.Baseline)
		res.Baseline = &ref
	} else {
		res.SkippedRules = e.b.BaselineRules()
	}
	for i := range e.b.rules {
		res.Rules = append(res.Rules, RuleUse{Match: e.b.rules[i].match, Matched: e.matched[i]})
	}
	return res
}

// warnings lists, in a fixed order, what makes the check less certain than
// its verdict suggests.
func (e *evaluation) warnings() []string {
	out := []string{}
	if n := len(e.in.Report.Warnings); n > 0 {
		out = append(out, fmt.Sprintf("the report has %s of its own", output.Plural(uint64(n), "warning")))
	}
	if base := e.in.Baseline; base != nil && len(base.Warnings) > 0 {
		out = append(out, fmt.Sprintf("the baseline has %s of its own", output.Plural(uint64(len(base.Warnings)), "warning")))
	}
	if base := e.in.Baseline; base != nil {
		out = append(out, e.overlapWarnings(len(e.in.Report.Metrics), len(base.Metrics))...)
	}
	if e.in.Baseline != nil && len(e.b.BaselineRules()) == 0 {
		use := "so it was not used"
		if e.b.findings != Allow {
			use = "so it only decided which findings were already there"
		}
		out = append(out, "a baseline was given, but the budget has no rule relative to a baseline "+
			"(new_metrics, new_labels or growth), "+use)
	}
	for _, owner := range e.missingOwners {
		out = append(out, fmt.Sprintf("owner %s of the budget is not in the report, so its caps were not checked", output.Quote(owner)))
	}
	if _, fallback := totalCost(&e.in.Report); fallback && e.b.totalMaxCost.set {
		out = append(out, "the report has no total cost and analysed only part of its series, "+
			"so the total cost cap was judged on the cost of the analysed series")
	}
	if e.summary.MetricsChecked == 0 {
		out = append(out, "the budget ignores every metric of the report (metrics_checked is 0), "+
			"so no per-metric or per-label rule judged anything")
	}
	if e.labelsSeen > 0 && e.labelsJudged == 0 {
		out = append(out, "defaults.ignore_labels matches every label of the metrics that were checked, "+
			"so no per-label rule judged anything")
	}
	return out
}

// overlapWarnings say when the report and the baseline share fewer than
// half of either's metrics: the baseline rules then compare little.
func (e *evaluation) overlapWarnings(head, base int) []string {
	var out []string
	if e.shared*2 < head {
		out = append(out, fmt.Sprintf("only %d of the report's %d metrics are in the baseline, "+
			"so the labels of the others could not be compared", e.shared, head))
	}
	if e.shared*2 < base {
		out = append(out, fmt.Sprintf("only %d of the baseline's %d metrics are in the report, "+
			"so the capture of the report may be incomplete", e.shared, base))
	}
	return out
}

// totalCost is the estimated cost of all the report's series. A report
// written before the total was recorded has only the cost of the analysed
// series; fallback is true when that is less than the whole.
func totalCost(r *report.Report) (cost float64, fallback bool) {
	s := r.Summary
	if s.TotalEstimatedMonthlyCostUSD == 0 && s.EstimatedMonthlyCostUSD > 0 {
		return s.EstimatedMonthlyCostUSD, s.AnalyzedSeries < s.TotalSeries
	}
	return s.TotalEstimatedMonthlyCostUSD, false
}

// about marks a number that is an estimate.
func about(exact bool) string {
	if exact {
		return ""
	}
	return "about "
}

// usdPair formats a cost and its cap so that they read differently: with
// cents, or with as many decimals as it takes.
func usdPair(actual, limit float64) (a, l string) {
	a, l = output.USD(actual), output.USD(limit)
	if a == l && actual != limit {
		a, l = "$"+strconv.FormatFloat(actual, 'f', -1, 64), "$"+strconv.FormatFloat(limit, 'f', -1, 64)
	}
	return a, l
}

// percentText formats a percentage as it is: 12.5001 → "12.5001%".
func percentText(p float64) string { return strconv.FormatFloat(p, 'f', -1, 64) + "%" }

// roundUpAbove rounds a percentage above limit up to four decimals; when
// that rounding cannot tell it from limit, p is kept whole.
func roundUpAbove(p, limit float64) float64 {
	if up := math.Ceil(p*1e4) / 1e4; up > limit {
		return up
	}
	return p
}

// percent formats a percentage with at most four decimals: 12.5 → "12.5%".
func percent(p float64) string { return strconv.FormatFloat(round(p), 'f', -1, 64) + "%" }

// round keeps numbers stable across CPU architectures, as the report does.
func round(v float64) float64 { return math.Round(v*1e4) / 1e4 }

// addMoney pins a sum of costs at the largest finite float: the JSON
// encoder refuses an infinite one.
func addMoney(a, b float64) float64 { return min(a+b, math.MaxFloat64) }

// addSaturating pins a sum at the largest count rather than wrapping.
func addSaturating(a, b uint64) uint64 {
	if sum := a + b; sum >= a {
		return sum
	}
	return math.MaxUint64
}
