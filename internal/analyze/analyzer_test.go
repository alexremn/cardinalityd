package analyze

import (
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
)

// series builds a series from name/value pairs, which must be sorted by name.
func series(metric string, kv ...string) source.Series {
	s := source.Series{Metric: metric}
	for i := 0; i+1 < len(kv); i += 2 {
		s.Labels = append(s.Labels, source.Label{Name: kv[i], Value: kv[i+1]})
	}
	return s
}

func mustSeries(t *testing.T, a *Analyzer, ss ...source.Series) {
	t.Helper()
	for _, s := range ss {
		if err := a.Series(s); err != nil {
			t.Fatalf("Series(%+v) error: %v", s, err)
		}
	}
}

func metricByName(t *testing.T, snap Snapshot, name string) MetricStats {
	t.Helper()
	for _, m := range snap.Metrics {
		if m.Name == name {
			return m
		}
	}
	t.Fatalf("metric %q not in snapshot %+v", name, snap)
	return MetricStats{}
}

func TestNew_NonPositiveOptionsUseDefaults(t *testing.T) {
	tests := []struct {
		name string
		opts Options
		want config
	}{
		{name: "zero", opts: Options{},
			want: config{exactLimit: DefaultExactLimit, topK: DefaultTopK, sampleSize: DefaultSampleSize, capacity: 16384, sketchSample: 4096}},
		{name: "negative", opts: Options{ExactLimit: -1, TopK: -2, SampleSize: -3},
			want: config{exactLimit: DefaultExactLimit, topK: DefaultTopK, sampleSize: DefaultSampleSize, capacity: 16384, sketchSample: 4096}},
		{name: "explicit", opts: Options{ExactLimit: 7, TopK: 3000, SampleSize: 5000},
			want: config{exactLimit: 7, topK: 3000, sampleSize: 5000, capacity: 24000, sketchSample: 5000}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := New(tt.opts)

			if got := *a.cfg; got.exactLimit != tt.want.exactLimit || got.topK != tt.want.topK || got.sampleSize != tt.want.sampleSize ||
				got.capacity != tt.want.capacity || got.sketchSample != tt.want.sketchSample || got.owner != nil {
				t.Fatalf("config = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestSeries_RejectsEmptyMetricName(t *testing.T) {
	a := New(Options{})

	if err := a.Series(series("", "job", "api")); err == nil {
		t.Fatal("Series with empty metric name succeeded, want error")
	}
}

func TestSeries_RejectsFinishedMetric(t *testing.T) {
	tests := []struct {
		name   string
		finish func(a *Analyzer) error
	}{
		{name: "after EndMetric", finish: func(a *Analyzer) error { return a.EndMetric(source.MetricEnd{Metric: "up"}) }},
		{name: "after Summary", finish: func(a *Analyzer) error { return a.Summary(source.MetricSummary{Metric: "up", Series: 1}) }},
		{name: "after Snapshot", finish: func(a *Analyzer) error { a.Snapshot(); return nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := New(Options{})
			if tt.name != "after Summary" {
				mustSeries(t, a, series("up", "job", "api"))
			}
			if err := tt.finish(a); err != nil {
				t.Fatalf("finish: %v", err)
			}

			err := a.Series(series("up", "job", "api"))

			if err == nil || !strings.Contains(err.Error(), `"up"`) {
				t.Fatalf("Series after finish = %v, want error naming %q", err, "up")
			}
		})
	}
}

func TestSeries_CountsLabelsMissingOnSomeSeries(t *testing.T) {
	a := New(Options{})

	mustSeries(t, a,
		series("http", "code", "200", "path", "/a"),
		series("http", "code", "200"),
		series("http", "code", "500", "path", ""),
		series("http", "", "orphan"),
	)
	m := metricByName(t, a.Snapshot(), "http")

	if m.Series != 4 || m.Observed != 4 || !m.Complete || m.Summarized || m.Owners != nil {
		t.Fatalf("metric = %+v, want 4 series, complete, not summarized, no owners", m)
	}
	want := []LabelStats{
		{Name: "code", Series: 3, Distinct: 2, DistinctExact: true, Exact: true, Top: []source.ValueCount{{Value: "200", Series: 2}, {Value: "500", Series: 1}},
			EntropyBits: exactEntropy([]uint64{1, 2}), EntropyScore: exactEntropy([]uint64{1, 2}) / math.Log2(3), Sample: []string{"200", "500"}},
		{Name: "path", Series: 1, Distinct: 1, DistinctExact: true, Exact: true, Top: []source.ValueCount{{Value: "/a", Series: 1}}, Sample: []string{"/a"}},
	}
	if !reflect.DeepEqual(m.Labels, want) {
		t.Fatalf("Labels = %+v, want %+v", m.Labels, want)
	}
}

func TestSeries_RepeatedLabelNameCountedOnce(t *testing.T) {
	tests := []struct {
		name   string
		labels []source.Label
		want   string // the value that must be counted for label a
	}{
		{name: "first value wins", labels: []source.Label{{Name: "a", Value: "1"}, {Name: "a", Value: "2"}, {Name: "b", Value: "x"}}, want: "1"},
		{name: "empty first value means absent", labels: []source.Label{{Name: "a", Value: ""}, {Name: "a", Value: "2"}}, want: "2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := New(Options{})

			mustSeries(t, a, source.Series{Metric: "m", Labels: tt.labels})
			l := metricByName(t, a.Snapshot(), "m").Labels

			if l[0].Name != "a" || l[0].Series != 1 || l[0].Distinct != 1 || l[0].Top[0].Value != tt.want {
				t.Fatalf("label a = %+v, want one series with value %q", l[0], tt.want)
			}
		})
	}
}

func TestSeries_DegenerateInputsHaveFiniteEntropy(t *testing.T) {
	tests := []struct {
		name   string
		series []source.Series
	}{
		{name: "single series", series: []source.Series{series("m", "a", "1")}},
		{name: "single value", series: []source.Series{series("m", "a", "1"), series("m", "a", "1")}},
		{name: "empty label value", series: []source.Series{series("m", "a", ""), series("m", "a", "1")}},
		{name: "no labels", series: []source.Series{series("m")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := New(Options{})

			mustSeries(t, a, tt.series...)
			m := metricByName(t, a.Snapshot(), "m")

			for _, l := range m.Labels {
				if l.EntropyBits != 0 || l.EntropyScore != 0 {
					t.Fatalf("label %s entropy = %v/%v, want 0/0", l.Name, l.EntropyBits, l.EntropyScore)
				}
			}
		})
	}
}

func TestEndMetric(t *testing.T) {
	tests := []struct {
		name     string
		observed int
		end      source.MetricEnd
		want     *MetricStats // nil: nothing recorded
	}{
		{name: "complete uses observed", observed: 3, end: source.MetricEnd{Metric: "m", Reported: 10},
			want: &MetricStats{Name: "m", Series: 3, Observed: 3, Complete: true}},
		{name: "truncated uses reported", observed: 3, end: source.MetricEnd{Metric: "m", Truncated: true, Reported: 10},
			want: &MetricStats{Name: "m", Series: 10, Observed: 3}},
		{name: "truncated never reports fewer than observed", observed: 3, end: source.MetricEnd{Metric: "m", Truncated: true, Reported: 2},
			want: &MetricStats{Name: "m", Series: 3, Observed: 3}},
		{name: "unknown and complete records nothing", end: source.MetricEnd{Metric: "m", Reported: 5}},
		{name: "unknown and truncated records the reported count", end: source.MetricEnd{Metric: "m", Truncated: true, Reported: 5},
			want: &MetricStats{Name: "m", Series: 5}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := New(Options{})
			for range tt.observed {
				mustSeries(t, a, series("m"))
			}

			if err := a.EndMetric(tt.end); err != nil {
				t.Fatalf("EndMetric: %v", err)
			}
			snap := a.Snapshot()

			if tt.want == nil {
				if len(snap.Metrics) != 0 {
					t.Fatalf("Metrics = %+v, want none", snap.Metrics)
				}
				return
			}
			want := *tt.want
			want.Labels = []LabelStats{}
			if len(snap.Metrics) != 1 || !reflect.DeepEqual(snap.Metrics[0], want) {
				t.Fatalf("Metrics = %+v, want [%+v]", snap.Metrics, want)
			}
		})
	}
}

func TestEndMetric_Errors(t *testing.T) {
	a := New(Options{})
	mustSeries(t, a, series("m", "a", "1"))
	if err := a.EndMetric(source.MetricEnd{Metric: "m"}); err != nil {
		t.Fatalf("first EndMetric: %v", err)
	}

	if err := a.EndMetric(source.MetricEnd{Metric: "m"}); err == nil || !strings.Contains(err.Error(), `"m"`) {
		t.Fatalf("second EndMetric = %v, want error naming the metric", err)
	}
	if err := a.EndMetric(source.MetricEnd{Truncated: true}); err == nil {
		t.Fatal("EndMetric without a metric name succeeded, want error")
	}
}

func TestEndMetric_ReleasesAccumulators(t *testing.T) {
	a := New(Options{ExactLimit: 10})
	for _, v := range distinctValues(100) {
		mustSeries(t, a, series("big", "id", v), series("other", "id", v))
	}

	if err := a.EndMetric(source.MetricEnd{Metric: "big"}); err != nil {
		t.Fatalf("EndMetric: %v", err)
	}

	if _, ok := a.active["big"]; ok || len(a.active) != 1 {
		t.Fatalf("active metrics = %d (big present: %v), want only %q", len(a.active), ok, "other")
	}
	if len(a.finished) != 1 || a.finished[0].Name != "big" {
		t.Fatalf("finished = %+v, want big", a.finished)
	}
}

func TestOwner_CountsAndOrdering(t *testing.T) {
	a := New(Options{Owner: func(s source.Series) string {
		for _, l := range s.Labels {
			if l.Name == "team" {
				return l.Value
			}
		}
		return ""
	}})

	mustSeries(t, a,
		series("m", "team", "b"), series("m", "team", "a"), series("m"),
		series("m", "team", "b"), series("m"), series("m", "team", "c"),
	)
	if err := a.Summary(source.MetricSummary{Metric: "s", Series: 4}); err != nil {
		t.Fatalf("Summary: %v", err)
	}
	snap := a.Snapshot()

	want := []OwnerCount{{Owner: "", Series: 2}, {Owner: "b", Series: 2}, {Owner: "a", Series: 1}, {Owner: "c", Series: 1}}
	if got := metricByName(t, snap, "m").Owners; !slices.Equal(got, want) {
		t.Fatalf("Owners = %+v, want %+v", got, want)
	}
	if got := metricByName(t, snap, "s").Owners; got == nil || len(got) != 0 {
		t.Fatalf("summarized Owners = %#v, want empty non-nil", got)
	}
}

func TestSnapshot_OrdersMetricsAndLabelsAndSumsSeries(t *testing.T) {
	a := New(Options{})
	mustSeries(t, a,
		series("b", "x", "1", "y", "1"), series("b", "x", "2", "y", "1"),
		series("a", "x", "1"), series("a", "x", "1"),
		series("c", "x", "1"),
	)
	if err := a.Summary(source.MetricSummary{Metric: "d", Series: 5}); err != nil {
		t.Fatalf("Summary: %v", err)
	}

	snap := a.Snapshot()

	names := make([]string, 0, len(snap.Metrics))
	for _, m := range snap.Metrics {
		names = append(names, m.Name)
	}
	if want := []string{"d", "a", "b", "c"}; !slices.Equal(names, want) {
		t.Fatalf("metric order = %v, want %v", names, want)
	}
	if snap.Series != 10 {
		t.Fatalf("Series = %d, want 10", snap.Series)
	}
	b := metricByName(t, snap, "b")
	if b.Labels[0].Name != "x" || b.Labels[1].Name != "y" {
		t.Fatalf("label order = %s, %s, want x, y", b.Labels[0].Name, b.Labels[1].Name)
	}
}

func TestSnapshot_IdempotentAndNotAliased(t *testing.T) {
	a := New(Options{})
	mustSeries(t, a, series("a", "x", "1"), series("b", "x", "1"), series("b", "x", "2"))
	first := a.Snapshot()
	want := a.Snapshot()

	first.Metrics[0], first.Metrics[1] = first.Metrics[1], MetricStats{Name: "clobbered"}
	got := a.Snapshot()

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Snapshot after caller mutation = %+v, want %+v", got, want)
	}
}
