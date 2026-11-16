// Package diff compares two reports, a base and a head, and renders what
// changed between them.
//
// The JSON form of Result is a public contract described by
// schema/diff.v1.schema.json. Adding a field keeps SchemaVersion; removing,
// renaming or retyping one bumps it.
package diff

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/alexremn/cardinalityd/internal/output"
	"github.com/alexremn/cardinalityd/internal/report"
)

// SchemaVersion identifies the JSON contract of Result
// (schema/diff.v1.schema.json).
const SchemaVersion = "1"

// Kind tells a diff result from a report, which has no kind.
const Kind = "diff"

// Status values.
const (
	Added   = "added"
	Removed = "removed"
	Changed = "changed"
)

// Result is what changed from a base report to a head report.
type Result struct {
	SchemaVersion    string      `json:"schema_version"`
	Kind             string      `json:"kind"`
	Tool             report.Tool `json:"tool"`
	Base             Side        `json:"base"`
	Head             Side        `json:"head"`
	Summary          Summary     `json:"summary"`
	Metrics          []Metric    `json:"metrics"` // added, removed and changed only
	FindingsAdded    []Finding   `json:"findings_added"`
	FindingsResolved []Finding   `json:"findings_resolved"`
	Warnings         []string    `json:"warnings"`
}

// Side identifies one of the two reports.
type Side struct {
	GeneratedAt             string        `json:"generated_at"`
	Source                  report.Source `json:"source"`
	TotalSeries             uint64        `json:"total_series"`
	AnalyzedSeries          uint64        `json:"analyzed_series"`
	AnalyzedMetrics         int           `json:"analyzed_metrics"`
	Findings                int           `json:"findings"`
	EstimatedMonthlyCostUSD float64       `json:"estimated_monthly_cost_usd"`
}

// Summary counts the changes. Deltas are head minus base.
type Summary struct {
	TotalSeriesDelta             int64   `json:"total_series_delta"`
	AnalyzedSeriesDelta          int64   `json:"analyzed_series_delta"`
	EstimatedMonthlyCostUSDDelta float64 `json:"estimated_monthly_cost_usd_delta"`
	MetricsAdded                 int     `json:"metrics_added"`
	MetricsRemoved               int     `json:"metrics_removed"`
	MetricsChanged               int     `json:"metrics_changed"`
	MetricsUnchanged             int     `json:"metrics_unchanged"`
	LabelsAdded                  int     `json:"labels_added"`   // on metrics present in both reports
	LabelsRemoved                int     `json:"labels_removed"` // on metrics present in both reports
	FindingsAdded                int     `json:"findings_added"`
	FindingsResolved             int     `json:"findings_resolved"`
}

// Metric is a metric that was added, removed or changed.
type Metric struct {
	Name        string `json:"name"`
	Status      string `json:"status"`
	BaseSeries  uint64 `json:"base_series"` // 0 when added
	HeadSeries  uint64 `json:"head_series"` // 0 when removed
	SeriesDelta int64  `json:"series_delta"`
	// Complete is false when the metric is incomplete in either report: the
	// numbers then compare partial data.
	Complete bool    `json:"complete"`
	Labels   []Label `json:"labels"` // added, removed and changed only
}

// Label is a label of a metric that was added, removed or changed.
type Label struct {
	Name                string `json:"name"`
	Status              string `json:"status"`
	BaseDistinctValues  uint64 `json:"base_distinct_values"`
	HeadDistinctValues  uint64 `json:"head_distinct_values"`
	DistinctValuesDelta int64  `json:"distinct_values_delta"`
	// DistinctValuesExact is false when either count is an estimate.
	DistinctValuesExact bool `json:"distinct_values_exact"`
}

// Finding identifies a finding by metric, label and heuristic name.
type Finding struct {
	Metric         string  `json:"metric"`
	Label          string  `json:"label"`
	Name           string  `json:"name"`
	Confidence     float64 `json:"confidence"`
	DistinctValues uint64  `json:"distinct_values"`
}

// Compare returns what changed from base to head. It is a pure function.
// It expects the unique metric and label names report.Read ensures.
func Compare(toolVersion string, base, head report.Report) Result {
	metrics, unchanged := compareMetrics(base.Metrics, head.Metrics)
	r := Result{
		SchemaVersion:    SchemaVersion,
		Kind:             Kind,
		Tool:             report.Tool{Name: report.ToolName, Version: toolVersion},
		Base:             side(base),
		Head:             side(head),
		Metrics:          metrics,
		FindingsAdded:    findingsOnlyIn(head.Findings, base.Findings),
		FindingsResolved: findingsOnlyIn(base.Findings, head.Findings),
		Warnings:         warnings(base, head),
	}
	r.Summary = Summary{
		TotalSeriesDelta:             delta(base.Summary.TotalSeries, head.Summary.TotalSeries),
		AnalyzedSeriesDelta:          delta(base.Summary.AnalyzedSeries, head.Summary.AnalyzedSeries),
		EstimatedMonthlyCostUSDDelta: money(head.Summary.EstimatedMonthlyCostUSD - base.Summary.EstimatedMonthlyCostUSD),
		MetricsUnchanged:             unchanged,
		FindingsAdded:                len(r.FindingsAdded),
		FindingsResolved:             len(r.FindingsResolved),
	}
	countChanges(&r.Summary, metrics)
	return r
}

// countChanges counts the metrics by status and, on the metrics both
// reports have, the labels added and removed.
func countChanges(s *Summary, metrics []Metric) {
	for i := range metrics {
		m := &metrics[i]
		switch m.Status {
		case Added:
			s.MetricsAdded++
			continue
		case Removed:
			s.MetricsRemoved++
			continue
		}
		s.MetricsChanged++
		for _, l := range m.Labels {
			switch l.Status {
			case Added:
				s.LabelsAdded++
			case Removed:
				s.LabelsRemoved++
			}
		}
	}
}

func side(r report.Report) Side {
	return Side{
		GeneratedAt:             r.GeneratedAt,
		Source:                  r.Source,
		TotalSeries:             r.Summary.TotalSeries,
		AnalyzedSeries:          r.Summary.AnalyzedSeries,
		AnalyzedMetrics:         r.Summary.AnalyzedMetrics,
		Findings:                r.Summary.Findings,
		EstimatedMonthlyCostUSD: r.Summary.EstimatedMonthlyCostUSD,
	}
}

// compareMetrics returns the metrics that changed, the largest change in
// series first, and how many did not change.
func compareMetrics(base, head []report.Metric) (changed []Metric, unchanged int) {
	onlyBase := make(map[string]*report.Metric, len(base))
	for i := range base {
		onlyBase[base[i].Name] = &base[i]
	}
	changed = []Metric{}
	for i := range head {
		b := onlyBase[head[i].Name]
		delete(onlyBase, head[i].Name)
		if m := compareMetric(b, &head[i]); m.Status != "" {
			changed = append(changed, m)
		} else {
			unchanged++
		}
	}
	for _, b := range onlyBase {
		changed = append(changed, compareMetric(b, nil))
	}
	slices.SortFunc(changed, func(a, b Metric) int {
		return cmp.Or(cmp.Compare(distance(b.BaseSeries, b.HeadSeries), distance(a.BaseSeries, a.HeadSeries)),
			strings.Compare(a.Name, b.Name))
	})
	return changed, unchanged
}

// compareMetric compares a metric that base (b) or head (h) or both have;
// the status is empty when nothing changed.
func compareMetric(b, h *report.Metric) Metric {
	m := Metric{Complete: true}
	var baseLabels, headLabels []report.Label
	if b != nil {
		m.Name, m.BaseSeries, m.Complete, baseLabels = b.Name, b.Series, b.Complete, b.Labels
	}
	if h != nil {
		m.Name, m.HeadSeries, m.Complete, headLabels = h.Name, h.Series, m.Complete && h.Complete, h.Labels
	}
	m.SeriesDelta = delta(m.BaseSeries, m.HeadSeries)
	m.Labels = compareLabels(baseLabels, headLabels)
	m.Status = status(b != nil, h != nil, m.BaseSeries != m.HeadSeries || len(m.Labels) > 0)
	return m
}

// compareLabels returns the labels that changed, ordered by name.
func compareLabels(base, head []report.Label) []Label {
	onlyBase := make(map[string]*report.Label, len(base))
	for i := range base {
		onlyBase[base[i].Name] = &base[i]
	}
	out := []Label{}
	for i := range head {
		b := onlyBase[head[i].Name]
		delete(onlyBase, head[i].Name)
		if l := compareLabel(b, &head[i]); l.Status != "" {
			out = append(out, l)
		}
	}
	for _, b := range onlyBase {
		out = append(out, compareLabel(b, nil))
	}
	slices.SortFunc(out, func(a, b Label) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func compareLabel(b, h *report.Label) Label {
	l := Label{DistinctValuesExact: true}
	if b != nil {
		l.Name, l.BaseDistinctValues, l.DistinctValuesExact = b.Name, b.DistinctValues, b.DistinctValuesExact
	}
	if h != nil {
		l.Name, l.HeadDistinctValues = h.Name, h.DistinctValues
		l.DistinctValuesExact = l.DistinctValuesExact && h.DistinctValuesExact
	}
	l.DistinctValuesDelta = delta(l.BaseDistinctValues, l.HeadDistinctValues)
	l.Status = status(b != nil, h != nil, l.BaseDistinctValues != l.HeadDistinctValues)
	return l
}

// status names the change of something base or head or both have; empty
// when both have it and it did not change.
func status(inBase, inHead, differs bool) string {
	switch {
	case !inBase:
		return Added
	case !inHead:
		return Removed
	case differs:
		return Changed
	}
	return ""
}

type findingKey struct{ metric, label, name string }

// findingsOnlyIn returns the findings of a that b lacks, ordered as a report
// orders its findings.
func findingsOnlyIn(a, b []report.Finding) []Finding {
	inB := make(map[findingKey]struct{}, len(b))
	for i := range b {
		inB[findingKey{b[i].Metric, b[i].Label, b[i].Name}] = struct{}{}
	}
	out := []Finding{}
	for i := range a {
		f := &a[i]
		if _, ok := inB[findingKey{f.Metric, f.Label, f.Name}]; !ok {
			out = append(out, Finding{Metric: f.Metric, Label: f.Label, Name: f.Name, Confidence: f.Confidence, DistinctValues: f.DistinctValues})
		}
	}
	slices.SortFunc(out, func(x, y Finding) int {
		return cmp.Or(
			cmp.Compare(y.Confidence, x.Confidence),
			cmp.Compare(y.DistinctValues, x.DistinctValues),
			strings.Compare(x.Metric, y.Metric),
			strings.Compare(x.Label, y.Label),
			strings.Compare(x.Name, y.Name),
		)
	})
	return out
}

// warnings lists, in a fixed order, what makes the comparison less exact
// than its numbers suggest.
func warnings(base, head report.Report) []string {
	out := []string{}
	if base.Source.Type != head.Source.Type {
		out = append(out, "base and head were read from different kinds of source, so their series counts may not be comparable")
	}
	if p, q := base.Pricing, head.Pricing; p.Provider != q.Provider || p.Currency != q.Currency || p.DataVersion != q.DataVersion {
		out = append(out, "base and head were priced differently (provider, currency or price data version), "+
			"so the cost delta also reflects the change in prices")
	}
	sides := []struct {
		name string
		r    *report.Report
	}{{"base", &base}, {"head", &head}}
	for _, s := range sides {
		// A --limit run on prom-api analyses only the largest metrics.
		if sum := s.r.Summary; sum.AnalyzedSeries < sum.TotalSeries {
			out = append(out, fmt.Sprintf("%s analysed %s of the %s series its source knows, "+
				"so a metric missing from %[1]s may only have been outside the analysed part",
				s.name, output.Count(sum.AnalyzedSeries), output.Count(sum.TotalSeries)))
		}
	}
	for _, s := range sides {
		if incomplete := incompleteMetrics(s.r.Metrics); incomplete > 0 {
			out = append(out, fmt.Sprintf("%s has %s, whose numbers describe only part of the series",
				s.name, output.Plural(incomplete, "incomplete metric")))
		}
	}
	return out
}

// delta is to minus from, saturating at the int64 limits.
func delta(from, to uint64) int64 {
	if to >= from {
		return int64(min(to-from, math.MaxInt64))
	}
	if d := from - to; d <= math.MaxInt64 {
		return -int64(d)
	}
	return math.MinInt64
}

// distance is how far apart two counts are, without the int64 limits.
func distance(a, b uint64) uint64 { return max(a, b) - min(a, b) }

// money rounds a cost delta to a hundredth of a cent, as a report rounds
// its costs, and turns -0 into 0. A delta beyond any real bill, where
// scaling would overflow, is kept as it is.
func money(v float64) float64 {
	r := math.Round(v*1e4) / 1e4
	switch {
	case math.IsInf(r, 0):
		return v
	case r == 0:
		return 0
	}
	return r
}

func incompleteMetrics(metrics []report.Metric) uint64 {
	var n uint64
	for i := range metrics {
		if !metrics[i].Complete {
			n++
		}
	}
	return n
}
