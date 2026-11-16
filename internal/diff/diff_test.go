package diff

import (
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/report"
)

func metric(name string, series uint64, labels ...report.Label) report.Metric {
	return report.Metric{Name: name, Series: series, Complete: true, Labels: labels}
}

func label(name string, distinct uint64) report.Label {
	return report.Label{Name: name, DistinctValues: distinct, DistinctValuesExact: true}
}

func finding(metric, label, name string, confidence float64, distinct uint64) report.Finding {
	return report.Finding{Metric: metric, Label: label, Name: name, Confidence: confidence, DistinctValues: distinct}
}

func reportOf(metrics []report.Metric, findings ...report.Finding) report.Report {
	r := report.Report{
		SchemaVersion: report.SchemaVersion,
		Tool:          report.Tool{Name: report.ToolName, Version: "v1"},
		GeneratedAt:   "2026-11-14T12:00:00Z",
		Source:        report.Source{Type: "scrape", Target: "stdin"},
		Pricing:       report.Pricing{Provider: "selfhosted", Unit: "active series", Currency: "USD", DataVersion: 1, DataUpdated: "2026-11-14"},
		Metrics:       metrics,
		Findings:      append([]report.Finding{}, findings...),
		Warnings:      []string{},
	}
	for _, m := range metrics {
		r.Summary.TotalSeries += m.Series
	}
	r.Summary.AnalyzedSeries = r.Summary.TotalSeries
	r.Summary.AnalyzedMetrics = len(metrics)
	r.Summary.Findings = len(findings)
	return r
}

// pair is a base and a head with one metric of every kind of change.
func pair() (base, head report.Report) {
	estimated := label("id", 500)
	estimated.DistinctValuesExact = false
	fresh := metric("fresh", 40, label("y", 40))
	fresh.Complete = false
	base = reportOf([]report.Metric{
		metric("kept", 100, label("a", 10), label("b", 5)),
		metric("grown", 200, label("id", 200), label("env", 3)),
		metric("gone", 50, label("x", 5)),
		metric("relabelled", 30, label("old", 3)),
	},
		finding("grown", "id", "uuid", 0.9, 200),
		finding("gone", "x", "hex-id", 0.6, 5),
	)
	head = reportOf([]report.Metric{
		metric("grown", 500, estimated, label("env", 3), label("user", 50)),
		metric("kept", 100, label("b", 5), label("a", 10)),
		metric("relabelled", 30, label("new", 3)),
		fresh,
	},
		finding("fresh", "y", "numeric-id", 0.7, 40),
		finding("grown", "id", "uuid", 0.95, 500),
	)
	base.Summary.EstimatedMonthlyCostUSD = 0.1
	head.Summary.EstimatedMonthlyCostUSD = 0.3
	return base, head
}

func TestCompare_ListsWhatChanged(t *testing.T) {
	// Arrange
	base, head := pair()

	// Act
	got := Compare("v2", base, head)

	// Assert
	want := []Metric{
		{Name: "grown", Status: Changed, BaseSeries: 200, HeadSeries: 500, SeriesDelta: 300, Complete: true, Labels: []Label{
			{Name: "id", Status: Changed, BaseDistinctValues: 200, HeadDistinctValues: 500, DistinctValuesDelta: 300},
			{Name: "user", Status: Added, HeadDistinctValues: 50, DistinctValuesDelta: 50, DistinctValuesExact: true},
		}},
		{Name: "gone", Status: Removed, BaseSeries: 50, SeriesDelta: -50, Complete: true, Labels: []Label{
			{Name: "x", Status: Removed, BaseDistinctValues: 5, DistinctValuesDelta: -5, DistinctValuesExact: true},
		}},
		{Name: "fresh", Status: Added, HeadSeries: 40, SeriesDelta: 40, Labels: []Label{
			{Name: "y", Status: Added, HeadDistinctValues: 40, DistinctValuesDelta: 40, DistinctValuesExact: true},
		}},
		{Name: "relabelled", Status: Changed, BaseSeries: 30, HeadSeries: 30, Complete: true, Labels: []Label{
			{Name: "new", Status: Added, HeadDistinctValues: 3, DistinctValuesDelta: 3, DistinctValuesExact: true},
			{Name: "old", Status: Removed, BaseDistinctValues: 3, DistinctValuesDelta: -3, DistinctValuesExact: true},
		}},
	}
	if !reflect.DeepEqual(got.Metrics, want) {
		t.Errorf("metrics\n got: %+v\nwant: %+v", got.Metrics, want)
	}
	wantSummary := Summary{
		TotalSeriesDelta: 290, AnalyzedSeriesDelta: 290, EstimatedMonthlyCostUSDDelta: 0.2,
		MetricsAdded: 1, MetricsRemoved: 1, MetricsChanged: 2, MetricsUnchanged: 1,
		LabelsAdded: 2, LabelsRemoved: 1, FindingsAdded: 1, FindingsResolved: 1,
	}
	if got.Summary != wantSummary {
		t.Errorf("summary\n got: %+v\nwant: %+v", got.Summary, wantSummary)
	}
	if want := []Finding{{Metric: "fresh", Label: "y", Name: "numeric-id", Confidence: 0.7, DistinctValues: 40}}; !reflect.DeepEqual(got.FindingsAdded, want) {
		t.Errorf("findings added = %+v, want %+v", got.FindingsAdded, want)
	}
	if want := []Finding{{Metric: "gone", Label: "x", Name: "hex-id", Confidence: 0.6, DistinctValues: 5}}; !reflect.DeepEqual(got.FindingsResolved, want) {
		t.Errorf("findings resolved = %+v, want %+v", got.FindingsResolved, want)
	}
}

func TestCompare_IdentifiesBothSides(t *testing.T) {
	base, head := pair()
	head.Source = report.Source{Type: "prom-api", Target: "http://prom:9090", Backend: "prometheus", BackendVersion: "3.0.0"}
	head.Summary.TotalSeries = 9000

	got := Compare("v2", base, head)

	if got.SchemaVersion != "1" || got.Kind != "diff" || got.Tool != (report.Tool{Name: "cardinalityd", Version: "v2"}) {
		t.Errorf("identity = %q %q %+v", got.SchemaVersion, got.Kind, got.Tool)
	}
	wantHead := Side{GeneratedAt: "2026-11-14T12:00:00Z", Source: head.Source, TotalSeries: 9000, AnalyzedSeries: 670,
		AnalyzedMetrics: 4, Findings: 2, EstimatedMonthlyCostUSD: 0.3}
	if got.Head != wantHead {
		t.Errorf("head = %+v, want %+v", got.Head, wantHead)
	}
	if got.Base.TotalSeries != 380 || got.Base.Source != base.Source {
		t.Errorf("base = %+v", got.Base)
	}
}

func TestCompare_IdenticalReportsChangeNothing(t *testing.T) {
	base, _ := pair()

	got := Compare("v2", base, base)

	if len(got.Metrics) != 0 || len(got.FindingsAdded) != 0 || len(got.FindingsResolved) != 0 || len(got.Warnings) != 0 {
		t.Errorf("changes between identical reports: %+v", got)
	}
	if want := (Summary{MetricsUnchanged: 4}); got.Summary != want {
		t.Errorf("summary = %+v, want %+v", got.Summary, want)
	}
}

func TestCompare_SlicesAreNeverNil(t *testing.T) {
	got := Compare("v2", report.Report{}, report.Report{})

	if got.Metrics == nil || got.FindingsAdded == nil || got.FindingsResolved == nil || got.Warnings == nil {
		t.Errorf("nil slice in %+v", got)
	}
	added := Compare("v2", report.Report{}, reportOf([]report.Metric{metric("m", 1)}))
	if added.Metrics[0].Labels == nil {
		t.Error("an added metric without labels has nil labels")
	}
}

func TestCompare_OrdersMetricsByChangeThenName(t *testing.T) {
	base := reportOf([]report.Metric{metric("b", 10), metric("a", 10), metric("c", 100), metric("d", 1)})
	head := reportOf([]report.Metric{metric("b", 15), metric("a", 5), metric("c", 90), metric("e", 7)})

	got := Compare("v2", base, head)

	names := make([]string, 0, len(got.Metrics))
	for _, m := range got.Metrics {
		names = append(names, m.Name)
	}
	if want := "c e a b d"; strings.Join(names, " ") != want {
		t.Errorf("order = %v, want %s", names, want)
	}
}

func TestCompare_OrdersFindingsAsAReportDoes(t *testing.T) {
	head := reportOf(nil,
		finding("m", "b", "uuid", 0.5, 10),
		finding("m", "a", "uuid", 0.5, 10),
		finding("m", "a", "hex-id", 0.5, 10),
		finding("n", "a", "uuid", 0.5, 20),
		finding("z", "a", "uuid", 0.9, 1),
	)

	got := Compare("v2", reportOf(nil), head)

	keys := make([]string, 0, len(got.FindingsAdded))
	for _, f := range got.FindingsAdded {
		keys = append(keys, f.Metric+"/"+f.Label+"/"+f.Name)
	}
	if want := "z/a/uuid n/a/uuid m/a/hex-id m/a/uuid m/b/uuid"; strings.Join(keys, " ") != want {
		t.Errorf("order = %v, want %s", keys, want)
	}
}

func TestCompare_MatchesFindingsByMetricLabelAndName(t *testing.T) {
	base := reportOf(nil, finding("m", "l", "uuid", 0.9, 10))
	head := reportOf(nil, finding("m", "l", "hex-id", 0.9, 10), finding("m", "k", "uuid", 0.9, 10), finding("m", "l", "uuid", 0.5, 99))

	got := Compare("v2", base, head)

	if len(got.FindingsAdded) != 2 || len(got.FindingsResolved) != 0 {
		t.Errorf("added %+v, resolved %+v: want the other heuristic and the other label added, nothing resolved",
			got.FindingsAdded, got.FindingsResolved)
	}
}

func TestCompare_CompletenessOfEitherSide(t *testing.T) {
	truncated := metric("m", 10, label("l", 3))
	truncated.Complete = false
	whole := metric("m", 20, label("l", 3))

	for name, tt := range map[string][2]report.Metric{"base": {truncated, whole}, "head": {whole, truncated}} {
		got := Compare("v2", reportOf([]report.Metric{tt[0]}), reportOf([]report.Metric{tt[1]}))

		if len(got.Metrics) != 1 || got.Metrics[0].Complete {
			t.Errorf("incomplete in %s: %+v", name, got.Metrics)
		}
	}
}

func TestCompare_LabelExactness(t *testing.T) {
	estimate := label("l", 900)
	estimate.DistinctValuesExact = false

	got := Compare("v2", reportOf([]report.Metric{metric("m", 10, label("l", 3))}), reportOf([]report.Metric{metric("m", 10, estimate)}))

	if l := got.Metrics[0].Labels[0]; l.DistinctValuesExact || l.Status != Changed {
		t.Errorf("label = %+v, want changed and not exact", l)
	}
}

func TestCompare_Warnings(t *testing.T) {
	tests := []struct {
		name string
		edit func(base, head *report.Report)
		want []string
	}{
		{"none", func(_, _ *report.Report) {}, []string{}},
		{"price data checked on another day", func(_, h *report.Report) { h.Pricing.DataUpdated = "2027-01-01" }, []string{}},
		{"another kind of source", func(_, h *report.Report) { h.Source.Type = "prom-api"; h.Source.Target = "http://x" },
			[]string{"base and head were read from different kinds of source, so their series counts may not be comparable"}},
		{"another target only", func(_, h *report.Report) { h.Source.Target = "other.prom" }, []string{}},
		{"another provider", func(_, h *report.Report) { h.Pricing.Provider = "grafana-cloud" }, []string{priced}},
		{"another currency", func(_, h *report.Report) { h.Pricing.Currency = "EUR" }, []string{priced}},
		{"another price data version", func(_, h *report.Report) { h.Pricing.DataVersion = 2 }, []string{priced}},
		{"head analysed part of its source", func(_, h *report.Report) { h.Summary.TotalSeries = 12000 },
			[]string{"head analysed 670 of the 12,000 series its source knows, so a metric missing from head may only have been outside the analysed part"}},
		{"both analysed part, and incomplete metrics", func(b, h *report.Report) {
			b.Summary.TotalSeries = 1000
			h.Summary.TotalSeries = 1000
			b.Metrics[0].Complete = false
			b.Metrics[1].Complete = false
			h.Metrics[3].Complete = false
		}, []string{
			"base analysed 380 of the 1,000 series its source knows, so a metric missing from base may only have been outside the analysed part",
			"head analysed 670 of the 1,000 series its source knows, so a metric missing from head may only have been outside the analysed part",
			"base has 2 incomplete metrics, whose numbers describe only part of the series",
			"head has 1 incomplete metric, whose numbers describe only part of the series",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base, head := pair()
			head.Metrics[3].Complete = true // fresh
			tt.edit(&base, &head)

			got := Compare("v2", base, head)

			if !reflect.DeepEqual(got.Warnings, tt.want) {
				t.Errorf("warnings\n got: %q\nwant: %q", got.Warnings, tt.want)
			}
		})
	}
}

const priced = "base and head were priced differently (provider, currency or price data version), " +
	"so the cost delta also reflects the change in prices"

func TestCompare_DeltasSaturate(t *testing.T) {
	tests := []struct {
		from, to uint64
		want     int64
	}{
		{3, 5, 2},
		{5, 3, -2},
		{0, math.MaxUint64, math.MaxInt64},
		{math.MaxUint64, 0, math.MinInt64},
		{0, 1 << 63, math.MaxInt64},
		{1 << 63, 0, math.MinInt64},
		{0, math.MaxInt64, math.MaxInt64},
		{math.MaxInt64, 0, -math.MaxInt64},
	}
	for _, tt := range tests {
		got := Compare("v2", reportOf([]report.Metric{metric("m", tt.from)}), reportOf([]report.Metric{metric("m", tt.to)}))

		if got.Metrics[0].SeriesDelta != tt.want || got.Summary.TotalSeriesDelta != tt.want {
			t.Errorf("%d → %d: delta %d, total delta %d, want %d", tt.from, tt.to, got.Metrics[0].SeriesDelta, got.Summary.TotalSeriesDelta, tt.want)
		}
	}
}

func TestCompare_CostDeltaIsRoundedLikeReportCosts(t *testing.T) {
	tests := []struct{ base, head, want float64 }{
		{0.1, 0.3, 0.2},
		{0.3, 0.1, -0.2},
		{1.00004, 1, 0},
		{0, 0.00006, 0.0001},
		{0, 1e305, 1e305},
	}
	for _, tt := range tests {
		base, head := reportOf(nil), reportOf(nil)
		base.Summary.EstimatedMonthlyCostUSD, head.Summary.EstimatedMonthlyCostUSD = tt.base, tt.head

		got := Compare("v2", base, head).Summary.EstimatedMonthlyCostUSDDelta
		if got != tt.want || math.Signbit(got) != math.Signbit(tt.want) {
			t.Errorf("%v → %v: delta %v, want %v", tt.base, tt.head, got, tt.want)
		}
	}
}

func TestCompare_IsPure(t *testing.T) {
	base, head := pair()
	baseCopy, headCopy := pair()

	_ = Compare("v2", base, head)

	if !reflect.DeepEqual(base, baseCopy) || !reflect.DeepEqual(head, headCopy) {
		t.Error("Compare changed its input")
	}
}
