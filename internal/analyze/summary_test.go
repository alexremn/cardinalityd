package analyze

import (
	"math"
	"reflect"
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
)

func TestSummary_FullDistributionIsExact(t *testing.T) {
	a := New(Options{TopK: 2})

	err := a.Summary(source.MetricSummary{Metric: "http", Series: 6, Labels: []source.LabelSummary{{
		Name: "code", Series: 6, Distinct: 3,
		Top:    []source.ValueCount{{Value: "500", Series: 1}, {Value: "200", Series: 3}, {Value: "404", Series: 2}},
		Sample: []string{"302", "200"},
	}}})
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	got := a.Snapshot().Metrics

	bits := exactEntropy([]uint64{3, 2, 1})
	want := []MetricStats{{
		Name: "http", Series: 6, Complete: true, Summarized: true,
		Labels: []LabelStats{{
			Name: "code", Series: 6, Distinct: 3, DistinctExact: true, Exact: true,
			Top:         []source.ValueCount{{Value: "200", Series: 3}, {Value: "404", Series: 2}},
			EntropyBits: bits, EntropyScore: bits / math.Log2(6),
			Sample: []string{"200", "302", "404", "500"},
		}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Metrics = %+v, want %+v", got, want)
	}
}

func TestSummary_HeadOnlyEstimatesEntropyFromAllOfTop(t *testing.T) {
	a := New(Options{TopK: 1})

	err := a.Summary(source.MetricSummary{Metric: "m", Series: 12, Labels: []source.LabelSummary{{
		Name: "id", Series: 12, Distinct: 10,
		Top: []source.ValueCount{{Value: "b", Series: 3}, {Value: "a", Series: 5}},
	}}})
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	l := a.Snapshot().Metrics[0].Labels[0]

	if !l.DistinctExact {
		t.Error("DistinctExact = false: a backend summary reports the count itself")
	}
	if l.Exact || l.Distinct != 10 || l.Series != 12 {
		t.Fatalf("label = %+v, want inexact, 10 distinct, 12 series", l)
	}
	if want := []source.ValueCount{{Value: "a", Series: 5}}; !reflect.DeepEqual(l.Top, want) {
		t.Fatalf("Top = %v, want %v", l.Top, want)
	}
	if want := headTailEntropy([]uint64{5, 3}, 12, 10); math.Abs(l.EntropyBits-want) > entropyTolerance {
		t.Fatalf("EntropyBits = %v, want %v", l.EntropyBits, want)
	}
}

func TestSummary_SampleIsBottomKOfTopAndSample(t *testing.T) {
	a := New(Options{SampleSize: 2})
	top := []source.ValueCount{{Value: "a", Series: 2}, {Value: "b", Series: 1}}
	sample := []string{"c", "d", "a"}

	err := a.Summary(source.MetricSummary{Metric: "m", Series: 9, Labels: []source.LabelSummary{
		{Name: "x", Series: 9, Distinct: 4, Top: top, Sample: sample},
	}})
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}

	got := a.Snapshot().Metrics[0].Labels[0].Sample
	if want := bruteBottomK([]string{"a", "b", "c", "d"}, 2); !reflect.DeepEqual(got, want) {
		t.Fatalf("Sample = %v, want %v", got, want)
	}
}

func TestSummary_UntrustedTopIsMergedAndEmptyValuesDropped(t *testing.T) {
	a := New(Options{})

	err := a.Summary(source.MetricSummary{Metric: "m", Series: 6, Labels: []source.LabelSummary{{
		Name: "x", Series: 6, Distinct: 3,
		Top: []source.ValueCount{
			{Value: "a", Series: 2}, {Value: "", Series: 5}, {Value: "b", Series: 1},
			{Value: "a", Series: 3}, {Value: "c", Series: math.MaxUint64}, {Value: "c", Series: 2},
		},
		Sample: []string{"", "d", "a"},
	}}})
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	l := a.Snapshot().Metrics[0].Labels[0]

	wantTop := []source.ValueCount{{Value: "c", Series: math.MaxUint64}, {Value: "a", Series: 5}, {Value: "b", Series: 1}}
	if !reflect.DeepEqual(l.Top, wantTop) {
		t.Fatalf("Top = %v, want %v (duplicates summed with saturation, empty dropped)", l.Top, wantTop)
	}
	if want := []string{"a", "b", "c", "d"}; !reflect.DeepEqual(l.Sample, want) {
		t.Fatalf("Sample = %v, want %v", l.Sample, want)
	}
	// Three distinct non-empty values in Top cover Distinct 3.
	if !l.Exact {
		t.Fatal("Exact = false, want true once duplicates are merged")
	}
}

func TestSummary_DuplicatesDoNotFakeAFullDistribution(t *testing.T) {
	a := New(Options{})

	err := a.Summary(source.MetricSummary{Metric: "m", Series: 9, Labels: []source.LabelSummary{{
		Name: "x", Series: 9, Distinct: 3,
		Top: []source.ValueCount{{Value: "a", Series: 4}, {Value: "a", Series: 1}, {Value: "", Series: 1}},
	}}})
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	l := a.Snapshot().Metrics[0].Labels[0]

	if l.Exact {
		t.Fatal("Exact = true, want false: one distinct value listed out of 3")
	}
	if want := headTailEntropy([]uint64{5}, 9, 3); math.Abs(l.EntropyBits-want) > entropyTolerance {
		t.Fatalf("EntropyBits = %v, want %v", l.EntropyBits, want)
	}
}

func TestSummary_LabelsOrderedAndNamelessSkipped(t *testing.T) {
	a := New(Options{})

	err := a.Summary(source.MetricSummary{Metric: "m", Series: 3, Labels: []source.LabelSummary{
		{Name: "few", Series: 3, Distinct: 1},
		{Name: "", Series: 3, Distinct: 99},
		{Name: "many", Series: 3, Distinct: 3},
		{Name: "empty"},
	}})
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	labels := a.Snapshot().Metrics[0].Labels

	names := make([]string, 0, len(labels))
	for _, l := range labels {
		names = append(names, l.Name)
	}
	if want := []string{"many", "few", "empty"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("labels = %v, want %v", names, want)
	}
	empty := labels[2]
	if !empty.Exact || empty.EntropyBits != 0 || empty.EntropyScore != 0 || empty.Top == nil || empty.Sample == nil {
		t.Fatalf("empty label = %#v, want exact, zero entropy, empty non-nil Top and Sample", empty)
	}
}

func TestSummary_Errors(t *testing.T) {
	tests := []struct {
		name   string
		before func(t *testing.T, a *Analyzer)
		metric string
	}{
		{name: "empty metric name", before: func(*testing.T, *Analyzer) {}, metric: ""},
		{name: "metric is active", before: func(t *testing.T, a *Analyzer) { mustSeries(t, a, series("m")) }, metric: "m"},
		{name: "metric was summarized", before: func(t *testing.T, a *Analyzer) {
			if err := a.Summary(source.MetricSummary{Metric: "m"}); err != nil {
				t.Fatalf("first Summary: %v", err)
			}
		}, metric: "m"},
		{name: "metric was ended", before: func(t *testing.T, a *Analyzer) {
			mustSeries(t, a, series("m"))
			if err := a.EndMetric(source.MetricEnd{Metric: "m"}); err != nil {
				t.Fatalf("EndMetric: %v", err)
			}
		}, metric: "m"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := New(Options{})
			tt.before(t, a)

			if err := a.Summary(source.MetricSummary{Metric: tt.metric, Series: 1}); err == nil {
				t.Fatal("Summary succeeded, want error")
			}
		})
	}
}

func TestSummary_PartialIsNotComplete(t *testing.T) {
	for _, partial := range []bool{false, true} {
		a := New(Options{})

		err := a.Summary(source.MetricSummary{Metric: "m", Series: 4, Partial: partial, Labels: []source.LabelSummary{
			{Name: "k", Series: 4, Distinct: 1, Top: []source.ValueCount{{Value: "v", Series: 4}}},
		}})

		got := a.Snapshot().Metrics
		if err != nil || len(got) != 1 || got[0].Complete == partial || !got[0].Summarized || got[0].Series != 4 {
			t.Errorf("partial %v: Metrics = %+v, %v; want complete %v, summarised, 4 series", partial, got, err, !partial)
		}
	}
}
