// Package report builds the versioned, machine-readable result of an analysis
// and renders its human views.
//
// The JSON form of Report is a public contract described by
// schema/report.v1.schema.json. Adding a field keeps SchemaVersion; removing,
// renaming or retyping one bumps it.
package report

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/alexremn/cardinalityd/internal/analyze"
	"github.com/alexremn/cardinalityd/internal/fix"
	"github.com/alexremn/cardinalityd/internal/heuristics"
	"github.com/alexremn/cardinalityd/internal/source"
)

// SchemaVersion identifies the JSON contract.
const SchemaVersion = "1"

// ToolName is the name reported in the JSON document.
const ToolName = "cardinalityd"

// Report is the result of one analysis run.
type Report struct {
	SchemaVersion string    `json:"schema_version"`
	Tool          Tool      `json:"tool"`
	GeneratedAt   string    `json:"generated_at"`
	Source        Source    `json:"source"`
	Pricing       Pricing   `json:"pricing"`
	Summary       Summary   `json:"summary"`
	Metrics       []Metric  `json:"metrics"`
	Findings      []Finding `json:"findings"`
	Owners        []Owner   `json:"owners,omitempty"`
	Warnings      []string  `json:"warnings"`
}

// Tool identifies the program that produced the report.
type Tool struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Source describes where the series came from.
type Source struct {
	Type           string `json:"type"`
	Target         string `json:"target"`
	Backend        string `json:"backend,omitempty"`
	BackendVersion string `json:"backend_version,omitempty"`
}

// Describe returns the source as one line: its type, its target and, when
// known, the backend and its version.
func (s Source) Describe() string {
	text := s.Type + " " + s.Target
	if s.Backend != "" {
		text += " (" + strings.TrimSpace(s.Backend+" "+s.BackendVersion) + ")"
	}
	return text
}

// Pricing describes the price data behind the cost estimates.
type Pricing struct {
	Provider    string `json:"provider"`
	Unit        string `json:"unit"`
	Currency    string `json:"currency"`
	DataVersion int    `json:"data_version"`
	DataUpdated string `json:"data_updated"`
}

// Summary holds the run-wide totals.
type Summary struct {
	// TotalSeries is every series the source knows about; AnalyzedSeries is
	// the part covered by Metrics.
	TotalSeries             uint64  `json:"total_series"`
	AnalyzedSeries          uint64  `json:"analyzed_series"`
	AnalyzedMetrics         int     `json:"analyzed_metrics"`
	Findings                int     `json:"findings"`
	EstimatedMonthlyCostUSD float64 `json:"estimated_monthly_cost_usd"`
	// TotalEstimatedMonthlyCostUSD prices TotalSeries, where
	// EstimatedMonthlyCostUSD prices AnalyzedSeries: a cost cap must be
	// judged on all series, and an API run analyses only the largest metrics.
	// Zero in reports of v0.1.0, which lack the field.
	TotalEstimatedMonthlyCostUSD float64 `json:"total_estimated_monthly_cost_usd"`
}

// Metric is the analysis of one metric name.
type Metric struct {
	Name string `json:"name"`
	// Type is one of the source.Type constants, or empty when the source does
	// not know it.
	Type string `json:"type,omitempty"`
	// Series is the metric's series count; Share is its part of
	// Summary.TotalSeries.
	Series uint64  `json:"series"`
	Share  float64 `json:"share"`
	// Complete is false when the backend truncated the metric's series, so
	// the label statistics describe a subset of them, or when a backend
	// summary left out some of its labels.
	Complete                bool          `json:"complete"`
	EstimatedMonthlyCostUSD float64       `json:"estimated_monthly_cost_usd"`
	Labels                  []Label       `json:"labels"`
	Owners                  []OwnerSeries `json:"owners,omitempty"`
}

// Label is the analysis of one label of a metric.
type Label struct {
	Name string `json:"name"`
	// Series is the number of the metric's series that carry the label.
	Series         uint64 `json:"series"`
	DistinctValues uint64 `json:"distinct_values"`
	// DistinctValuesExact is false when DistinctValues is an estimate.
	DistinctValuesExact bool `json:"distinct_values_exact"`
	// DistributionExact is false when TopValues and the entropy were not
	// computed from the label's full value distribution.
	DistributionExact bool `json:"distribution_exact"`
	// EntropyBits is the Shannon entropy of the label's value distribution;
	// EntropyScore normalises it to [0,1], where 1 means one value per series.
	EntropyBits  float64 `json:"entropy_bits"`
	EntropyScore float64 `json:"entropy_score"`
	TopValues    []Value `json:"top_values"`
}

// Value is one label value with its series contribution.
type Value struct {
	Value  string `json:"value"`
	Series uint64 `json:"series"`
	// Share is Series divided by the series that carry the label.
	Share float64 `json:"share"`
}

// Finding flags a label whose values look unbounded.
type Finding struct {
	Metric         string  `json:"metric"`
	Label          string  `json:"label"`
	Name           string  `json:"name"`
	Confidence     float64 `json:"confidence"`
	MatchRatio     float64 `json:"match_ratio"`
	DistinctValues uint64  `json:"distinct_values"`
	// DistinctValuesExact is false when DistinctValues is an estimate.
	DistinctValuesExact bool     `json:"distinct_values_exact"`
	Examples            []string `json:"examples"`
	Reason              string   `json:"reason"`
	SuggestedFix        Fix      `json:"suggested_fix"`
}

// Fix is the remediation proposed for a finding.
type Fix struct {
	Action         string       `json:"action"`
	Recommendation string       `json:"recommendation"`
	Options        []fix.Option `json:"options"`
}

// OwnerSeries is the part of one metric attributed to an owner.
type OwnerSeries struct {
	Owner  string `json:"owner"`
	Series uint64 `json:"series"`
}

// Owner is the part of the analyzed series attributed to an owner.
type Owner struct {
	Owner                   string  `json:"owner"`
	Series                  uint64  `json:"series"`
	Share                   float64 `json:"share"`
	EstimatedMonthlyCostUSD float64 `json:"estimated_monthly_cost_usd"`
}

// Estimator prices a number of billable units.
type Estimator interface {
	Name() string
	Unit() string
	MonthlyUSD(units uint64) float64
}

// Input is everything Build needs.
type Input struct {
	ToolVersion string
	Now         time.Time
	SourceType  string
	// Target must already be free of credentials.
	Target         string
	Stats          source.Stats
	Snapshot       analyze.Snapshot
	Estimator      Estimator
	Currency       string
	PricingVersion int
	PricingUpdated string
	Heuristics     heuristics.Options
	// NoRelabel leaves every finding's options empty: the series were not
	// scraped by Prometheus, so relabel rules would name the wrong things.
	NoRelabel bool
	// Warnings are appended after the source's own.
	Warnings []string
}

// Build assembles the report. It is a pure function of its input.
func Build(in Input) Report {
	stats := in.Snapshot.Metrics
	var analyzed uint64
	for i := range stats {
		analyzed = addSaturating(analyzed, stats[i].Series)
	}
	// A backend's own total can lag behind what was just streamed; shares
	// must never exceed 1.
	total := max(in.Stats.TotalSeries, in.Snapshot.Series, analyzed)

	r := Report{
		SchemaVersion: SchemaVersion,
		Tool:          Tool{Name: ToolName, Version: in.ToolVersion},
		GeneratedAt:   in.Now.UTC().Format(time.RFC3339),
		Source: Source{
			Type:           in.SourceType,
			Target:         in.Target,
			Backend:        in.Stats.Backend,
			BackendVersion: in.Stats.BackendVersion,
		},
		Pricing: Pricing{
			Provider:    in.Estimator.Name(),
			Unit:        in.Estimator.Unit(),
			Currency:    in.Currency,
			DataVersion: in.PricingVersion,
			DataUpdated: in.PricingUpdated,
		},
		Metrics:  make([]Metric, 0, len(stats)),
		Findings: []Finding{},
		Warnings: append(nonNil(in.Stats.Warnings), in.Warnings...),
	}

	owners := map[string]uint64{}
	hasOwners := false
	for i := range stats {
		m := &stats[i]
		r.Metrics = append(r.Metrics, buildMetric(m, in.Stats.MetricTypes[m.Name], total, in.Estimator))
		r.Findings = append(r.Findings, buildFindings(m, in.Heuristics, in.NoRelabel)...)
		if m.Owners != nil {
			hasOwners = true
		}
		for _, o := range m.Owners {
			owners[o.Owner] += o.Series
		}
	}
	sortFindings(r.Findings)
	if hasOwners {
		r.Owners = buildOwners(owners, analyzed, in.Estimator)
	}
	r.Summary = Summary{
		TotalSeries:                  total,
		AnalyzedSeries:               analyzed,
		AnalyzedMetrics:              len(r.Metrics),
		Findings:                     len(r.Findings),
		EstimatedMonthlyCostUSD:      money(in.Estimator.MonthlyUSD(analyzed)),
		TotalEstimatedMonthlyCostUSD: money(in.Estimator.MonthlyUSD(total)),
	}
	return r
}

func buildMetric(m *analyze.MetricStats, typ string, total uint64, est Estimator) Metric {
	out := Metric{
		Name:                    m.Name,
		Type:                    typ,
		Series:                  m.Series,
		Share:                   ratio(m.Series, total),
		Complete:                m.Complete,
		EstimatedMonthlyCostUSD: money(est.MonthlyUSD(m.Series)),
		Labels:                  make([]Label, 0, len(m.Labels)),
	}
	for i := range m.Labels {
		l := &m.Labels[i]
		label := Label{
			Name:                l.Name,
			Series:              l.Series,
			DistinctValues:      l.Distinct,
			DistinctValuesExact: l.DistinctExact,
			DistributionExact:   l.Exact,
			EntropyBits:         round(l.EntropyBits, 4),
			EntropyScore:        round(l.EntropyScore, 4),
			TopValues:           make([]Value, 0, len(l.Top)),
		}
		for _, v := range l.Top {
			label.TopValues = append(label.TopValues, Value{
				Value:  v.Value,
				Series: v.Series,
				Share:  ratio(v.Series, l.Series),
			})
		}
		out.Labels = append(out.Labels, label)
	}
	for _, o := range m.Owners {
		out.Owners = append(out.Owners, OwnerSeries{Owner: o.Owner, Series: o.Series})
	}
	return out
}

func buildFindings(m *analyze.MetricStats, opts heuristics.Options, noRelabel bool) []Finding {
	var out []Finding
	for i := range m.Labels {
		l := &m.Labels[i]
		found := heuristics.Evaluate(heuristics.Input{
			Metric:   m.Name,
			Label:    l.Name,
			Series:   l.Series,
			Distinct: l.Distinct,
			Sample:   l.Sample,
		}, opts)
		for _, f := range found {
			s := fix.Suggest(m.Name, l.Name, f)
			if noRelabel {
				s.Options = nil
			}
			out = append(out, Finding{
				Metric:              m.Name,
				Label:               l.Name,
				Name:                f.Heuristic,
				Confidence:          f.Confidence,
				MatchRatio:          f.MatchRatio,
				DistinctValues:      l.Distinct,
				DistinctValuesExact: l.DistinctExact,
				Examples:            nonNil(f.Examples),
				Reason:              f.Reason,
				SuggestedFix: Fix{
					Action:         string(f.Action),
					Recommendation: s.Recommendation,
					Options:        nonNil(s.Options),
				},
			})
		}
	}
	return out
}

// sortFindings orders the most certain, most damaging findings first.
func sortFindings(f []Finding) {
	slices.SortFunc(f, func(a, b Finding) int {
		return cmp.Or(
			cmp.Compare(b.Confidence, a.Confidence),
			cmp.Compare(b.DistinctValues, a.DistinctValues),
			cmp.Compare(a.Metric, b.Metric),
			cmp.Compare(a.Label, b.Label),
			cmp.Compare(a.Name, b.Name),
		)
	})
}

func buildOwners(series map[string]uint64, analyzed uint64, est Estimator) []Owner {
	out := make([]Owner, 0, len(series))
	for owner, n := range series {
		out = append(out, Owner{
			Owner:                   owner,
			Series:                  n,
			Share:                   ratio(n, analyzed),
			EstimatedMonthlyCostUSD: money(est.MonthlyUSD(n)),
		})
	}
	slices.SortFunc(out, func(a, b Owner) int {
		return cmp.Or(cmp.Compare(b.Series, a.Series), cmp.Compare(a.Owner, b.Owner))
	})
	return out
}

// Suggestions rebuilds the remediation advice for one metric from a report.
func Suggestions(r Report, metric string) []fix.Suggestion {
	out := []fix.Suggestion{}
	for i := range r.Findings {
		f := &r.Findings[i]
		if f.Metric != metric {
			continue
		}
		out = append(out, fix.Suggest(f.Metric, f.Label, heuristics.Finding{
			Heuristic:  f.Name,
			Confidence: f.Confidence,
			MatchRatio: f.MatchRatio,
			Examples:   f.Examples,
			Action:     heuristics.Action(f.SuggestedFix.Action),
			Reason:     f.Reason,
		}))
	}
	return out
}

// nonNil copies s into a slice that encodes as [] rather than null when
// empty: the JSON contract promises arrays.
func nonNil[T any](s []T) []T {
	return append(make([]T, 0, len(s)), s...)
}

// addSaturating keeps a total from wrapping around when a backend reports
// absurd counts: a total smaller than one of its parts would be worse than a
// total pinned at the maximum.
func addSaturating(a, b uint64) uint64 {
	if sum := a + b; sum >= a {
		return sum
	}
	return math.MaxUint64
}

func ratio(part, whole uint64) float64 {
	if whole == 0 {
		return 0
	}
	return round(min(float64(part)/float64(whole), 1), 6)
}

// money rounds to a hundredth of a cent: small metrics cost fractions of a
// cent, and whole-cent rounding would report them as free.
func money(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	return round(v, 4)
}

// round keeps the JSON stable across CPU architectures, whose floating-point
// results can differ in the last bit.
func round(v float64, decimals int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	p := math.Pow(10, float64(decimals))
	return math.Round(v*p) / p
}
