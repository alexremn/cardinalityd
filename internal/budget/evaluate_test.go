package budget

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alexremn/cardinalityd/internal/report"
)

var now = time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)

func label(name string, distinct uint64) report.Label {
	return report.Label{Name: name, Series: distinct, DistinctValues: distinct, DistinctValuesExact: true, DistributionExact: true, TopValues: []report.Value{}}
}

func metric(name string, series uint64, labels ...report.Label) report.Metric {
	return report.Metric{Name: name, Series: series, Complete: true, Labels: append([]report.Label{}, labels...)}
}

func finding(metric, label, name string, confidence float64) report.Finding {
	return report.Finding{Metric: metric, Label: label, Name: name, Confidence: confidence, Examples: []string{}}
}

// reportOf is a complete scrape report of the metrics, priced selfhosted.
func reportOf(metrics ...report.Metric) report.Report {
	var total uint64
	for _, m := range metrics {
		total += m.Series
	}
	return report.Report{
		SchemaVersion: "1",
		Tool:          report.Tool{Name: "cardinalityd", Version: "test"},
		GeneratedAt:   "2026-11-14T11:00:00Z",
		Source:        report.Source{Type: "scrape", Target: "stdin"},
		Pricing:       report.Pricing{Provider: "selfhosted", Unit: "active series", Currency: "USD", DataVersion: 1, DataUpdated: "2026-01-02"},
		Summary:       report.Summary{TotalSeries: total, AnalyzedSeries: total, AnalyzedMetrics: len(metrics)},
		Metrics:       append([]report.Metric{}, metrics...),
		Findings:      []report.Finding{},
		Warnings:      []string{},
	}
}

func withFindings(r report.Report, f ...report.Finding) report.Report {
	r.Findings = f
	return r
}

func evaluateAt(t *testing.T, at time.Time, src string, head report.Report, base *report.Report) Result {
	t.Helper()
	r, err := Evaluate(context.Background(), Input{ToolVersion: "test", Now: at, BudgetFile: "budget.yaml", Budget: mustLoad(t, src), Report: head, Baseline: base})
	if err != nil {
		t.Fatalf("Evaluate() error = %v", err)
	}
	return r
}

func evaluate(t *testing.T, src string, head report.Report, base *report.Report) Result {
	t.Helper()
	return evaluateAt(t, now, src, head, base)
}

// brief lists violations as "rule level subject[ waived]".
func brief(r Result) []string {
	out := make([]string, 0, len(r.Violations))
	for i := range r.Violations {
		v := &r.Violations[i]
		subject := strings.Trim(strings.Join([]string{v.Metric, v.Label, v.Owner}, "/"), "/")
		s := strings.TrimSpace(v.Rule + " " + v.Level + " " + subject)
		if v.Waived {
			s += " waived"
		}
		out = append(out, s)
	}
	return out
}

// Budgets that switch the baseline rules off unless a case needs them.
const (
	quiet = "version: 1\ndefaults: {new_labels: allow}\n"
	// waivers accepts findings and new labels on m/l and the new metric n:
	// one waiver that applies, one that expired, one for the whole metric.
	waiveL       = "waivers:\n  - {metric: m, label: l, reason: accepted}\n"
	waiveExpired = "waivers:\n  - {metric: m, label: l, reason: old, expires: 2026-11-13}\n"
	waiveMetricM = "waivers:\n  - {metric: m, reason: whole metric}\n"
	waiveN       = "waivers:\n  - {metric: n, reason: new metric accepted}\n"
)

func TestEvaluate_Rules(t *testing.T) {
	m := metric("m", 10, label("l", 10), label("k", 3))
	withFinding := withFindings(reportOf(m), finding("m", "l", "uuid", 0.9))
	added := reportOf(metric("m", 10, label("k", 3)), metric("n", 4, label("x", 2)))
	base := reportOf(metric("m", 10, label("k", 3)))
	tests := []struct {
		name string
		src  string
		head report.Report
		base *report.Report
		want []string
	}{
		{"max_series over the default", "version: 1\ndefaults: {max_series: 9, new_labels: allow}", reportOf(m), nil, []string{"max_series deny m"}},
		{"max_series at the cap", "version: 1\ndefaults: {max_series: 10, new_labels: allow}", reportOf(m), nil, nil},
		{"max_series is never waived", "version: 1\ndefaults: {max_series: 9, new_labels: allow}\n" + waiveMetricM, reportOf(m), nil, []string{"max_series deny m"}},
		{"max_label_values over the default", "version: 1\ndefaults: {max_label_values: 3, new_labels: allow}", reportOf(m), nil, []string{"max_label_values deny m/l"}},
		{"max_label_values of the rule", quiet + "metrics: [{match: m, labels: {max_values: {k: 2}}}]", reportOf(m), nil, []string{"max_label_values deny m/k"}},
		{"max_label_values is never waived", "version: 1\ndefaults: {max_label_values: 3, new_labels: allow}\n" + waiveL, reportOf(m), nil, []string{"max_label_values deny m/l"}},
		{"label_not_allowed", quiet + "metrics: [{match: m, labels: {allowed: [k]}}]", reportOf(m), nil, []string{"label_not_allowed deny m/l"}},
		{"label_not_allowed with an empty list", quiet + "metrics: [{match: m, labels: {allowed: []}}]", reportOf(m), nil, []string{"label_not_allowed deny m/k", "label_not_allowed deny m/l"}},
		{"label_not_allowed waived", quiet + "metrics: [{match: m, labels: {allowed: [k]}}]\n" + waiveL, reportOf(m), nil, []string{"label_not_allowed deny m/l waived"}},
		{"label_not_allowed expired waiver", quiet + "metrics: [{match: m, labels: {allowed: [k]}}]\n" + waiveExpired, reportOf(m), nil, []string{"label_not_allowed deny m/l"}},
		{"label_not_allowed metric waiver", quiet + "metrics: [{match: m, labels: {allowed: [k]}}]\n" + waiveMetricM, reportOf(m), nil, []string{"label_not_allowed deny m/l"}},
		{"finding deny", quiet, withFinding, nil, []string{"finding deny m/l"}},
		{"finding warn", "version: 1\ndefaults: {findings: warn, new_labels: allow}", withFinding, nil, []string{"finding warn m/l"}},
		{"finding allow", "version: 1\ndefaults: {findings: allow, new_labels: allow}", withFinding, nil, nil},
		{"finding below min_confidence", "version: 1\ndefaults: {min_confidence: 0.95, new_labels: allow}", withFinding, nil, nil},
		{"finding at min_confidence", "version: 1\ndefaults: {min_confidence: 0.9, new_labels: allow}", withFinding, nil, []string{"finding deny m/l"}},
		{"finding waived", quiet + waiveL, withFinding, nil, []string{"finding deny m/l waived"}},
		{"finding warn waived", "version: 1\ndefaults: {findings: warn, new_labels: allow}\n" + waiveL, withFinding, nil, []string{"finding warn m/l waived"}},
		{"finding expired waiver", quiet + waiveExpired, withFinding, nil, []string{"finding deny m/l"}},
		{"finding metric waiver", quiet + waiveMetricM, withFinding, nil, []string{"finding deny m/l"}},
		{"new_metric deny", "version: 1\ndefaults: {new_metrics: deny, new_labels: allow}", added, &base, []string{"new_metric deny n"}},
		{"new_metric warn", "version: 1\ndefaults: {new_metrics: warn, new_labels: allow}", added, &base, []string{"new_metric warn n"}},
		{"new_metric allow", quiet, added, &base, nil},
		{"new_metric waived", "version: 1\ndefaults: {new_metrics: deny, new_labels: allow}\n" + waiveN, added, &base, []string{"new_metric deny n waived"}},
		{"new_metric expired waiver", "version: 1\ndefaults: {new_metrics: deny, new_labels: allow}\nwaivers: [{metric: n, reason: r, expires: 2026-01-01}]", added, &base, []string{"new_metric deny n"}},
		{"new_metric label waiver", "version: 1\ndefaults: {new_metrics: deny, new_labels: allow}\nwaivers: [{metric: n, label: x, reason: r}]", added, &base, []string{"new_metric deny n"}},
		{"new_metric literal rule", "version: 1\ndefaults: {new_metrics: deny, new_labels: allow}\nmetrics: [{match: n}]", added, &base, nil},
		{"new_metric wildcard rule", "version: 1\ndefaults: {new_metrics: deny, new_labels: allow}\nmetrics: [{match: \"n*\"}]", added, &base, []string{"new_metric deny n"}},
		{"new_metric ignored", "version: 1\ndefaults: {new_metrics: deny, new_labels: allow}\nmetrics: [{match: \"n*\", ignore: true}]", added, &base, nil},
		{"new_label deny", "version: 1", reportOf(m), &base, []string{"new_label deny m/l"}},
		{"new_label warn", "version: 1\ndefaults: {new_labels: warn}", reportOf(m), &base, []string{"new_label warn m/l"}},
		{"new_label allow", quiet, reportOf(m), &base, nil},
		{"new_label waived", "version: 1\n" + waiveL, reportOf(m), &base, []string{"new_label deny m/l waived"}},
		{"new_label expired waiver", "version: 1\n" + waiveExpired, reportOf(m), &base, []string{"new_label deny m/l"}},
		{"new_label metric waiver", "version: 1\n" + waiveMetricM, reportOf(m), &base, []string{"new_label deny m/l"}},
		{"new_label named in max_values", "version: 1\nmetrics: [{match: m, labels: {max_values: {l: 20}}}]", reportOf(m), &base, nil},
		{"new_label named in allowed", "version: 1\nmetrics: [{match: \"m*\", labels: {allowed: [k, l]}}]", reportOf(m), &base, nil},
		{"new_label outside allowed", "version: 1\nmetrics: [{match: m, labels: {allowed: [k]}}]", reportOf(m), &base, []string{"label_not_allowed deny m/l"}},
		{"new_label of a new metric", "version: 1", added, &base, nil},
		{"new_label and finding", "version: 1", withFinding, &base, []string{"finding deny m/l", "new_label deny m/l"}},
		{"total_max_series", quiet + "total: {max_series: 9}", reportOf(m), nil, []string{"total_max_series deny"}},
		{"total_max_series at the cap", quiet + "total: {max_series: 10}", reportOf(m), nil, nil},
		{"growth increase", quiet + "growth: {max_series_increase: 5}", reportOf(metric("m", 16)), ptr(reportOf(metric("m", 10))), []string{"growth_max_series_increase deny"}},
		{"growth increase at the cap", quiet + "growth: {max_series_increase: 6}", reportOf(metric("m", 16)), ptr(reportOf(metric("m", 10))), nil},
		{"growth decrease", quiet + "growth: {max_series_increase: 0, max_series_increase_percent: 0}", reportOf(metric("m", 9)), ptr(reportOf(metric("m", 10))), nil},
		{"growth percent", quiet + "growth: {max_series_increase_percent: 50}", reportOf(metric("m", 16)), ptr(reportOf(metric("m", 10))), []string{"growth_max_series_increase_percent deny"}},
		{"growth percent at the cap", quiet + "growth: {max_series_increase_percent: 60}", reportOf(metric("m", 16)), ptr(reportOf(metric("m", 10))), nil},
		{"growth both caps", quiet + "growth: {max_series_increase: 1, max_series_increase_percent: 1}", reportOf(metric("m", 16)), ptr(reportOf(metric("m", 10))),
			[]string{"growth_max_series_increase deny", "growth_max_series_increase_percent deny"}},
		{"growth either cap", quiet + "growth: {max_series_increase: 100, max_series_increase_percent: 1}", reportOf(metric("m", 16)), ptr(reportOf(metric("m", 10))),
			[]string{"growth_max_series_increase_percent deny"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := brief(evaluate(t, tt.src, tt.head, tt.base))

			if want := append([]string{}, tt.want...); !slices.Equal(got, want) {
				t.Errorf("violations = %q, want %q", got, want)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

func TestEvaluate_CostAndOwnerCaps(t *testing.T) {
	head := reportOf(metric("m", 10))
	head.Summary.EstimatedMonthlyCostUSD, head.Summary.TotalEstimatedMonthlyCostUSD = 4, 8
	head.Owners = []report.Owner{{Owner: "payments", Series: 6, EstimatedMonthlyCostUSD: 3}, {Owner: "", Series: 4, EstimatedMonthlyCostUSD: 1}}
	tests := []struct {
		name string
		src  string
		want []string
	}{
		{"total cost over the cap", "total: {max_monthly_cost_usd: 7.99}", []string{"total_max_monthly_cost_usd deny"}},
		{"total cost at the cap", "total: {max_monthly_cost_usd: 8}", nil},
		{"owner series over the cap", "owners: [{owner: payments, max_series: 5}]", []string{"owner_max_series deny payments"}},
		{"owner series at the cap", "owners: [{owner: payments, max_series: 6}]", nil},
		{"owner cost over the cap", "owners: [{owner: payments, max_monthly_cost_usd: 2.5}]", []string{"owner_max_monthly_cost_usd deny payments"}},
		{"owner cost at the cap", "owners: [{owner: payments, max_series: 6, max_monthly_cost_usd: 3}]", nil},
		{"owner caps are never waived", "owners: [{owner: payments, max_series: 1}]\nwaivers: [{metric: m, reason: r}]", []string{"owner_max_series deny payments"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := brief(evaluate(t, quiet+"pricing: selfhosted\n"+tt.src, head, nil))

			if !slices.Equal(got, append([]string{}, tt.want...)) {
				t.Errorf("violations = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestEvaluate_CapViolationsCarryNumbers(t *testing.T) {
	head := reportOf(metric("m", 12_345, report.Label{Name: "l", DistinctValues: 500}))
	src := "version: 1\ndefaults: {max_series: 10000, max_label_values: 200, new_labels: allow}\ngrowth: {max_series_increase_percent: 10}\n"

	r := evaluate(t, src, head, ptr(reportOf(metric("m", 10_000, label("l", 10)))))

	want := map[string]struct {
		actual, limit float64
		message       string
	}{
		ruleMaxSeries:        {12_345, 10_000, `metric "m" has 12,345 series, more than the cap of 10,000`},
		ruleMaxLabelValues:   {500, 200, `label "l" of metric "m" has about 500 distinct values, more than the cap of 200`},
		ruleGrowthMaxPercent: {23.45, 10, `the report has 2,345 more series than the baseline's 10,000, an increase of 23.45%, more than the cap of 10%`},
	}
	if len(r.Violations) != len(want) {
		t.Fatalf("violations = %q", brief(r))
	}
	for _, v := range r.Violations {
		w := want[v.Rule]
		if v.Actual == nil || v.Limit == nil || *v.Actual != w.actual || *v.Limit != w.limit || v.Message != w.message {
			t.Errorf("%s: actual %v, limit %v, message %q; want %v, %v, %q", v.Rule, deref(v.Actual), deref(v.Limit), v.Message, w.actual, w.limit, w.message)
		}
	}
}

func deref(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func TestEvaluate_GrowthFromAnEmptyBaselineTotal(t *testing.T) {
	base := reportOf(metric("m", 0))

	r := evaluate(t, quiet+"growth: {max_series_increase_percent: 10}", reportOf(metric("m", 5)), &base)

	if len(r.Violations) != 1 {
		t.Fatalf("violations = %q", brief(r))
	}
	v := r.Violations[0]
	if v.Rule != ruleGrowthMaxPercent || v.Actual != nil || *v.Limit != 10 || !strings.Contains(v.Message, "the baseline had no series") {
		t.Errorf("violation = %+v", v)
	}
}

func TestEvaluate_FindingsAndBaseline(t *testing.T) {
	head := withFindings(reportOf(metric("m", 10, label("l", 10), label("p", 10))),
		finding("m", "l", "uuid", 0.9), finding("m", "l", "hex-id", 0.6), finding("m", "p", "uuid", 0.9))
	tests := []struct {
		name        string
		base        []report.Finding
		src         string
		want        []string
		preexisting int
	}{
		{"no baseline: every finding counts", nil, quiet, []string{"finding deny m/l", "finding deny m/l", "finding deny m/p"}, 0},
		{"a finding of the baseline on the label, whatever its heuristic", []report.Finding{finding("m", "l", "numeric-id", 0.7)}, quiet,
			[]string{"finding deny m/p"}, 2},
		{"a baseline finding below min_confidence does not count", []report.Finding{finding("m", "l", "uuid", 0.6)},
			"version: 1\ndefaults: {min_confidence: 0.65, new_labels: allow}", []string{"finding deny m/l", "finding deny m/p"}, 0},
		{"findings off: nothing is counted", []report.Finding{finding("m", "l", "uuid", 0.9)},
			"version: 1\ndefaults: {findings: allow, new_labels: allow}", nil, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var base *report.Report
			if tt.base != nil {
				base = ptr(withFindings(reportOf(metric("m", 10, label("l", 10), label("p", 10))), tt.base...))
			}

			r := evaluate(t, tt.src, head, base)

			if got := brief(r); !slices.Equal(got, append([]string{}, tt.want...)) || r.Summary.PreexistingFindings != tt.preexisting {
				t.Errorf("violations = %q, pre-existing = %d; want %q and %d", got, r.Summary.PreexistingFindings, tt.want, tt.preexisting)
			}
		})
	}
}

func TestEvaluate_FindingOnAMetricTheReportDoesNotList(t *testing.T) {
	head := withFindings(reportOf(metric("m", 1)), finding("ghost", "id", "uuid", 0.9))

	if got := brief(evaluate(t, quiet, head, nil)); !slices.Equal(got, []string{"finding deny ghost/id"}) {
		t.Errorf("violations = %q", got)
	}
}

func TestEvaluate_InheritanceAndFirstMatch(t *testing.T) {
	head := reportOf(metric("http_a", 30, label("route", 30)), metric("http_b", 30, label("route", 30)), metric("other", 30, label("route", 30)))
	src := "version: 1\ndefaults: {max_series: 10, max_label_values: 20, new_labels: allow}\nmetrics:\n" +
		"  - {match: http_b, max_series: 100}\n" + // a literal rule first wins for http_b
		"  - {match: \"http_*\", max_series: 40}\n" + // the default label cap still applies
		"  - {match: http_a, max_series: 1000, labels: {max_values: {route: 100}}}\n" // never applies: the wildcard is first

	r := evaluate(t, src, head, nil)

	got := brief(r)
	if !slices.Equal(got, []string{"max_series deny other", "max_label_values deny http_a/route", "max_label_values deny http_b/route", "max_label_values deny other/route"}) {
		t.Errorf("violations = %q", got)
	}
	if fmt.Sprint(r.Rules) != "[{http_b 1} {http_* 1} {http_a 0}]" {
		t.Errorf("rules = %v, want each rule's matched metrics", r.Rules)
	}
}

func TestEvaluate_IgnoreAndIgnoreLabels(t *testing.T) {
	head := withFindings(reportOf(
		metric("debug_x", 1000, label("id", 1000)),
		metric("m", 10, label("job", 50), label("k8s_pod", 50), label("l", 5)),
	), finding("debug_x", "id", "uuid", 0.9), finding("m", "job", "numeric-id", 0.9), finding("m", "k8s_pod", "pod-suffix", 0.9))
	base := reportOf(metric("m", 10, label("l", 5)), metric("debug_x", 1, label("id", 1)))
	src := "version: 1\ndefaults: {max_series: 100, max_label_values: 10, ignore_labels: [job, \"k8s_*\"]}\n" +
		"total: {max_series: 1000}\nmetrics:\n  - {match: \"debug_*\", ignore: true}\n  - {match: m, labels: {allowed: [l]}}\n"

	r := evaluate(t, src, head, &base)

	if got := brief(r); !slices.Equal(got, []string{"total_max_series deny"}) {
		t.Errorf("violations = %q: an ignored metric and ignored labels are judged by nothing but the totals", got)
	}
	if r.Summary.MetricsIgnored != 1 || r.Summary.MetricsChecked != 1 {
		t.Errorf("summary = %+v", r.Summary)
	}
}

func TestEvaluate_WaiverExpiryBoundary(t *testing.T) {
	head := withFindings(reportOf(metric("m", 1, label("l", 1))), finding("m", "l", "uuid", 0.9))
	src := quiet + "waivers: [{metric: m, label: l, reason: r, expires: 2026-11-14}]"
	tests := []struct {
		at     time.Time
		waived bool
		status string
	}{
		{time.Date(2026, 11, 14, 23, 59, 59, 999_999_999, time.UTC), true, waiverApplied},
		{time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), false, waiverExpired},
		{time.Date(2026, 11, 15, 1, 0, 0, 0, time.FixedZone("UTC+2", 2*3600)), true, waiverApplied},
		{time.Date(2026, 11, 14, 20, 0, 0, 0, time.FixedZone("UTC-5", -5*3600)), false, waiverExpired},
	}
	for _, tt := range tests {
		t.Run(tt.at.String(), func(t *testing.T) {
			r := evaluateAt(t, tt.at, src, head, nil)

			if r.Violations[0].Waived != tt.waived || r.Waivers[0].Status != tt.status || r.Waivers[0].Matched != 1 {
				t.Errorf("waived = %v, waiver = %+v; want %v and %s", r.Violations[0].Waived, r.Waivers[0], tt.waived, tt.status)
			}
		})
	}
}

func TestEvaluate_WaiverUses(t *testing.T) {
	head := withFindings(reportOf(metric("m", 1, label("l", 1))), finding("m", "l", "uuid", 0.9), finding("m", "l", "hex-id", 0.8))
	src := quiet + "waivers:\n" +
		"  - {metric: m, label: l, reason: expired one, expires: 2026-01-01}\n" +
		"  - {metric: m, label: l, reason: the one that applies}\n" +
		"  - {metric: m, label: l, reason: a duplicate}\n" +
		"  - {metric: m, reason: whole metric}\n" +
		"  - {metric: other, label: l, reason: nothing to match, expires: 2027-01-01}\n"

	r := evaluate(t, src, head, nil)

	got := make([]string, 0, len(r.Waivers))
	for _, w := range r.Waivers {
		got = append(got, fmt.Sprintf("%s:%d", w.Status, w.Matched))
	}
	if strings.Join(got, " ") != "expired:2 applied:2 applied:2 unused:0 unused:0" {
		t.Errorf("waivers = %s", got)
	}
	for _, v := range r.Violations {
		if !v.Waived || v.WaiverReason != "the one that applies" {
			t.Errorf("violation %+v: want it waived by the first unexpired waiver", v)
		}
	}
	if r.Summary.Waived != 2 || r.Summary.Denied != 0 || r.Result != Pass || r.Waivers[4].Expires != "2027-01-01" {
		t.Errorf("summary = %+v, result %s, waivers %+v", r.Summary, r.Result, r.Waivers)
	}
}

func TestEvaluate_Ordering(t *testing.T) {
	head := withFindings(reportOf(
		metric("b", 50, label("y", 50), label("x", 50)),
		metric("a", 50, label("z", 50)),
	), finding("a", "z", "uuid", 0.9), finding("b", "x", "uuid", 0.9), finding("b", "x", "hex-id", 0.9))
	head.Summary.TotalSeries = 200
	head.Metrics[0].Complete = false
	src := "version: 1\ndefaults: {max_series: 10, max_label_values: 10, findings: warn, new_labels: allow}\ntotal: {max_series: 1}\n" +
		"waivers: [{metric: b, label: x, reason: r}]\n"

	r := evaluate(t, src, head, nil)

	want := []string{
		"max_series deny a", "max_series deny b", "max_label_values deny a/z", "max_label_values deny b/x", "max_label_values deny b/y",
		"total_max_series deny", "finding warn a/z", "finding warn b/x waived", "finding warn b/x waived",
	}
	if got := brief(r); !slices.Equal(got, want) {
		t.Errorf("violations =\n%q\nwant\n%q", got, want)
	}
	if r.Violations[7].Finding != "hex-id" || r.Violations[8].Finding != "uuid" {
		t.Errorf("findings on one label are not ordered by name: %+v", r.Violations[7:])
	}
	if kinds := fmt.Sprint(r.Incomplete[0].Kind, r.Incomplete[1].Kind); kinds != "coveragemetric" {
		t.Errorf("incomplete = %+v, want coverage first", r.Incomplete)
	}
	if r.Summary.Denied != 6 || r.Summary.Warned != 1 || r.Summary.Waived != 2 || r.Summary.Incomplete != 2 || r.Result != Fail {
		t.Errorf("summary = %+v, result %s", r.Summary, r.Result)
	}
}
