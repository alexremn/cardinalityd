package budget

import (
	"cmp"
	"strings"

	"github.com/alexremn/cardinalityd/internal/report"
)

// SchemaVersion identifies the JSON contract of Result
// (schema/check.v1.schema.json).
const SchemaVersion = "1"

// Kind tells a check result from a report, which has no kind.
const Kind = "check"

// The verdicts of a check.
const (
	Pass = "pass"
	Fail = "fail"
)

// Kinds of incomplete entries.
const (
	incompleteMetric   = "metric"
	incompleteCoverage = "coverage"
	incompleteBaseline = "baseline"
)

// Statuses of a waiver.
const (
	waiverApplied = "applied"
	waiverUnused  = "unused"
	waiverExpired = "expired"
)

// ruleOrder is the order rules are documented in and violations sorted by.
var ruleOrder = []string{
	ruleMaxSeries, ruleMaxLabelValues, ruleLabelNotAllowed, ruleFinding, ruleNewMetric, ruleNewLabel,
	ruleTotalMaxSeries, ruleTotalMaxCost, ruleOwnerMaxSeries, ruleOwnerMaxCost, ruleGrowthMaxIncrease, ruleGrowthMaxPercent,
}

// ruleRank is the position of each rule in ruleOrder.
var ruleRank = func() map[string]int {
	rank := make(map[string]int, len(ruleOrder))
	for i, r := range ruleOrder {
		rank[r] = i
	}
	return rank
}()

// Result is the outcome of checking a report against a budget.
type Result struct {
	SchemaVersion string       `json:"schema_version"`
	Kind          string       `json:"kind"`
	Tool          report.Tool  `json:"tool"`
	EvaluatedAt   string       `json:"evaluated_at"`
	Result        string       `json:"result"`
	Budget        FileRef      `json:"budget"`
	Report        ReportRef    `json:"report"`
	Baseline      *ReportRef   `json:"baseline,omitempty"`
	Summary       Summary      `json:"summary"`
	Violations    []Violation  `json:"violations"`
	Incomplete    []Incomplete `json:"incomplete"`
	Rules         []RuleUse    `json:"rules"`
	Waivers       []WaiverUse  `json:"waivers"`
	SkippedRules  []string     `json:"skipped_rules"`
	Warnings      []string     `json:"warnings"`
}

// FileRef identifies the budget file.
type FileRef struct {
	File    string `json:"file"`
	Version int    `json:"version"`
}

// ReportRef identifies a report. It is this contract's own type, so that the
// check and the diff schemas can change independently.
type ReportRef struct {
	GeneratedAt     string        `json:"generated_at"`
	Source          report.Source `json:"source"`
	TotalSeries     uint64        `json:"total_series"`
	AnalyzedSeries  uint64        `json:"analyzed_series"`
	AnalyzedMetrics int           `json:"analyzed_metrics"`
}

// Summary counts what the check found.
type Summary struct {
	MetricsChecked int `json:"metrics_checked"`
	MetricsIgnored int `json:"metrics_ignored"`
	// Denied counts the violations of level deny that are not waived: these
	// fail the check.
	Denied              int `json:"denied"`
	Warned              int `json:"warned"`
	Waived              int `json:"waived"`
	Incomplete          int `json:"incomplete"`
	PreexistingFindings int `json:"preexisting_findings"`
	// UnlistedViolations and UnlistedIncomplete count what the result does
	// not list: it lists at most 10,000 violations and 10,000 incomplete
	// entries, those first that count against the check. The other counts
	// include them.
	UnlistedViolations int `json:"unlisted_violations"`
	UnlistedIncomplete int `json:"unlisted_incomplete"`
}

// Violation is one rule a report breaks.
type Violation struct {
	Rule   string `json:"rule"`
	Level  string `json:"level"`
	Metric string `json:"metric,omitempty"`
	Label  string `json:"label,omitempty"`
	Owner  string `json:"owner,omitempty"`
	// Finding and Confidence are set for the rule finding only.
	Finding    string   `json:"finding,omitempty"`
	Confidence *float64 `json:"confidence,omitempty"`
	// Actual and Limit are set for the cap rules only, in the rule's unit.
	Actual       *float64 `json:"actual,omitempty"`
	Limit        *float64 `json:"limit,omitempty"`
	Message      string   `json:"message"`
	Waived       bool     `json:"waived"`
	WaiverReason string   `json:"waiver_reason,omitempty"`
	// seq is the order the violation was found in, the last key of the sort.
	seq int
}

// Incomplete is something the check could not judge.
type Incomplete struct {
	Kind    string `json:"kind"`
	Rule    string `json:"rule,omitempty"`
	Metric  string `json:"metric,omitempty"`
	Label   string `json:"label,omitempty"`
	Message string `json:"message"`
	// seq is the order the entry was found in, the last key of the sort.
	seq int
}

// RuleUse is one metrics rule of the budget and how many metrics of the
// report it governs.
type RuleUse struct {
	Match   string `json:"match"`
	Matched int    `json:"matched"`
}

// WaiverUse is one waiver of the budget and what it matched.
type WaiverUse struct {
	Metric  string `json:"metric"`
	Label   string `json:"label,omitempty"`
	Reason  string `json:"reason"`
	Expires string `json:"expires,omitempty"`
	Status  string `json:"status"`
	// Matched counts the violations and the pre-existing findings the waiver
	// matches, whether or not an earlier waiver accepts them. A pre-existing
	// finding is no violation, but its waiver is what lets a run without a
	// baseline pass.
	Matched int `json:"matched"`
}

// compareViolations orders not waived before waived, deny before warn, then
// by rule, metric, label, owner and finding, and last by the order they were
// found in, so that the order is total.
func compareViolations(a, b *Violation) int {
	return cmp.Or(
		compareBool(a.Waived, b.Waived),
		compareBool(a.Level == Warn, b.Level == Warn),
		cmp.Compare(ruleRank[a.Rule], ruleRank[b.Rule]),
		strings.Compare(a.Metric, b.Metric),
		strings.Compare(a.Label, b.Label),
		strings.Compare(a.Owner, b.Owner),
		strings.Compare(a.Finding, b.Finding),
		cmp.Compare(a.seq, b.seq),
	)
}

// compareIncomplete puts the coverage entry first, then orders by kind,
// metric, label and rule, and last by the order the entries were found in.
func compareIncomplete(a, b *Incomplete) int {
	return cmp.Or(
		compareBool(a.Kind != incompleteCoverage, b.Kind != incompleteCoverage),
		strings.Compare(a.Kind, b.Kind),
		strings.Compare(a.Metric, b.Metric),
		strings.Compare(a.Label, b.Label),
		strings.Compare(a.Rule, b.Rule),
		cmp.Compare(a.seq, b.seq),
	)
}

// compareBool orders false before true.
func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

func reportRef(r *report.Report) ReportRef {
	return ReportRef{
		GeneratedAt:     r.GeneratedAt,
		Source:          r.Source,
		TotalSeries:     r.Summary.TotalSeries,
		AnalyzedSeries:  r.Summary.AnalyzedSeries,
		AnalyzedMetrics: r.Summary.AnalyzedMetrics,
	}
}
