package budget

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/alexremn/cardinalityd/internal/output"
)

// tally is the counts that follow the verdict in every format.
func tally(r *Result) string {
	s := r.Summary
	out := fmt.Sprintf("%d denied, %d warned, %d waived, %d incomplete", s.Denied, s.Warned, s.Waived, s.Incomplete)
	if len(r.SkippedRules) > 0 {
		out += "; baseline rules skipped"
	}
	return out
}

// split returns the violations that count, the warned ones and the waived
// ones, each in result order.
func split(violations []Violation) (denied, warned, waived []Violation) {
	for i := range violations {
		switch v := &violations[i]; {
		case v.Waived:
			waived = append(waived, *v)
		case v.Level == Deny:
			denied = append(denied, *v)
		default:
			warned = append(warned, *v)
		}
	}
	return denied, warned, waived
}

// listing is how much of a list of the result its JSON holds: listed of
// all, equal unless the result lists fewer violations or incomplete entries
// than it found. The zero value stands for a list the JSON holds whole.
type listing struct{ listed, all int }

func violationListing(r *Result) listing {
	return listing{len(r.Violations), len(r.Violations) + r.Summary.UnlistedViolations}
}

func incompleteListing(r *Result) listing {
	return listing{len(r.Incomplete), len(r.Incomplete) + r.Summary.UnlistedIncomplete}
}

// hiddenLine says how many items of a list a view left out, in the words of
// output.NotShown; empty when it left out none. When the JSON lists fewer
// than all items too, it says how many it lists, so that the line stays true.
func hiddenLine(hidden int, noun string, json listing) string {
	if hidden <= 0 {
		return ""
	}
	line := "… " + plural(hidden, "more "+noun) + " not shown; `--format json` "
	if json.listed >= json.all {
		return line + "has all of them"
	}
	return line + fmt.Sprintf("lists %s of all %s", output.Count(uint64(json.listed)), plural(json.all, noun)) //nolint:gosec // G115: a length
}

// plural writes a count with its noun: "1 incomplete entry", "2 incomplete
// entries", "3 violations".
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	if stem, ok := strings.CutSuffix(noun, "y"); ok {
		noun = stem + "ie"
	}
	return output.Count(uint64(n)) + " " + noun + "s" //nolint:gosec // G115: counts are not negative
}

// notApplied returns the waivers that are expired or unused.
func notApplied(waivers []WaiverUse) []WaiverUse {
	var out []WaiverUse
	for _, w := range waivers {
		if w.Status != waiverApplied {
			out = append(out, w)
		}
	}
	return out
}

// unmatched returns the matches of the rules that govern no metric.
func unmatched(rules []RuleUse) []string {
	var out []string
	for _, u := range rules {
		if u.Matched == 0 {
			out = append(out, u.Match)
		}
	}
	return out
}

// coverageOf describes how much of its source a report analysed.
func coverageOf(ref *ReportRef) string {
	metrics := ref.AnalyzedMetrics
	if metrics < 0 { // a report is input from outside
		metrics = 0
	}
	return fmt.Sprintf("%s of %s series analysed in %s", output.Count(ref.AnalyzedSeries), output.Count(ref.TotalSeries),
		output.Plural(uint64(metrics), "metric"))
}

// amounts formats a violation's actual value and limit in the rule's unit,
// so that they read differently.
func amounts(v *Violation) (actual, limit string) {
	if (v.Rule == ruleTotalMaxCost || v.Rule == ruleOwnerMaxCost) && v.Actual != nil && v.Limit != nil {
		return usdPair(*v.Actual, *v.Limit)
	}
	return quantity(v.Rule, v.Actual), quantity(v.Rule, v.Limit)
}

// quantity formats an actual or limit value in its rule's unit.
func quantity(rule string, v *float64) string {
	switch {
	case v == nil:
		return ""
	case rule == ruleTotalMaxCost || rule == ruleOwnerMaxCost:
		return output.USD(*v)
	case rule == ruleGrowthMaxPercent:
		return percentText(*v)
	case *v < math.MaxUint64:
		return output.Count(uint64(*v))
	}
	return strconv.FormatFloat(*v, 'f', 0, 64)
}

// waiverSubject names what a waiver is for.
func waiverSubject(w *WaiverUse) string {
	if w.Label == "" {
		return "metric " + output.Quote(w.Metric)
	}
	return "metric " + output.Quote(w.Metric) + ", label " + output.Quote(w.Label)
}
