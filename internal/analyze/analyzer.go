// Package analyze turns a series stream into per-metric, per-label
// cardinality statistics with bounded memory.
//
// Each (metric, label) is counted exactly until it has more distinct values
// than Options.ExactLimit. It then switches to sketches: HyperLogLog for the
// distinct count, Space-Saving for the top values and a bottom-k sample with
// exact counts, with the entropy estimated from the reliable heavy hitters
// plus that sample. Results are deterministic: the same stream always yields
// the same Snapshot.
package analyze

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/alexremn/cardinalityd/internal/source"
)

// Defaults applied when an Options field is zero.
const (
	DefaultExactLimit = 100_000
	DefaultTopK       = 10
	DefaultSampleSize = 256
)

// Sizes of a label's sketches, chosen by measuring the entropy error over the
// grid in entropy_eval_test.go: fewer counters or a smaller sample let the
// worst case grow past 1 %.
const (
	// minCapacity is the smallest number of Space-Saving counters per label.
	minCapacity = 16384
	// minSketchSample is the smallest bottom-k sample kept in sketch mode.
	minSketchSample = 4096
)

// Options configures an Analyzer. Zero or negative numbers select defaults.
type Options struct {
	// ExactLimit is the number of distinct values tracked exactly per
	// (metric, label). One more distinct value switches that label to sketches.
	ExactLimit int
	// TopK is the number of highest-series values reported per label.
	TopK int
	// SampleSize is the number of distinct values sampled per label.
	SampleSize int
	// Owner, when set, attributes each series to an owner. The returned
	// string is counted as-is (including "").
	Owner func(source.Series) string
}

type config struct {
	exactLimit   int
	topK         int
	sampleSize   int
	capacity     int // Space-Saving counters per label in sketch mode
	sketchSample int // bottom-k sample size per label in sketch mode
	owner        func(source.Series) string
}

func newConfig(opts Options) *config {
	topK := orDefault(opts.TopK, DefaultTopK)
	sampleSize := orDefault(opts.SampleSize, DefaultSampleSize)
	return &config{
		exactLimit:   orDefault(opts.ExactLimit, DefaultExactLimit),
		topK:         topK,
		sampleSize:   sampleSize,
		capacity:     max(8*topK, minCapacity),
		sketchSample: max(sampleSize, minSketchSample),
		owner:        opts.Owner,
	}
}

func orDefault(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
}

// Analyzer accumulates statistics from a series stream. It implements
// source.Sink. It is not safe for concurrent use; sources call sinks
// sequentially.
type Analyzer struct {
	cfg      *config
	active   map[string]*metricAcc
	done     map[string]struct{}
	finished []MetricStats
}

var _ source.Sink = (*Analyzer)(nil)

// New returns an empty Analyzer.
func New(opts Options) *Analyzer {
	return &Analyzer{
		cfg:    newConfig(opts),
		active: make(map[string]*metricAcc),
		done:   make(map[string]struct{}),
	}
}

// Series counts one series. It fails for an empty metric name and for a
// metric that EndMetric, Summary or Snapshot already finished. It does not
// retain s or any string in it.
func (a *Analyzer) Series(s source.Series) error {
	m := a.active[s.Metric]
	if m == nil {
		var err error
		if m, err = a.start(s.Metric); err != nil {
			return err
		}
	}
	m.add(s, a.cfg)
	return nil
}

func (a *Analyzer) start(name string) (*metricAcc, error) {
	if name == "" {
		return nil, errors.New("series has no metric name")
	}
	if _, ok := a.done[name]; ok {
		return nil, fmt.Errorf("series for metric %q arrived after the metric was finished", name)
	}
	m := newMetricAcc(name, a.cfg)
	a.active[m.name] = m
	return m, nil
}

// EndMetric finalizes a metric and releases its accumulators. An unknown
// metric is recorded only when the stream was truncated, with the reported
// series count. Ending a metric twice is an error.
func (a *Analyzer) EndMetric(e source.MetricEnd) error {
	if e.Metric == "" {
		return errors.New("end of metric has no metric name")
	}
	if _, ok := a.done[e.Metric]; ok {
		return fmt.Errorf("metric %q ended after it was already finished", e.Metric)
	}
	m := a.active[e.Metric]
	if m == nil {
		if !e.Truncated {
			return nil
		}
		m = newMetricAcc(e.Metric, a.cfg)
	}
	a.finish(m, !e.Truncated, e.Reported)
	return nil
}

// Snapshot finalizes every active metric as complete and returns all
// statistics. Calling it again returns an equal Snapshot. Metrics is a fresh
// slice on every call; the slices inside it are shared between snapshots and
// never modified by the Analyzer.
func (a *Analyzer) Snapshot() Snapshot {
	for _, m := range a.active {
		a.finish(m, true, 0)
	}
	metrics := slices.Clone(a.finished)
	sortMetrics(metrics)
	var total uint64
	for i := range metrics {
		total += metrics[i].Series
	}
	return Snapshot{Metrics: metrics, Series: total}
}

// finish turns m into MetricStats and forgets its accumulators. For a
// truncated stream the backend-reported count wins when it is larger.
func (a *Analyzer) finish(m *metricAcc, complete bool, reported uint64) {
	st := m.stats(a.cfg)
	st.Complete = complete
	if !complete {
		st.Series = max(reported, st.Observed)
	}
	a.record(st)
	delete(a.active, m.name)
}

// record stores the statistics of a finished metric.
func (a *Analyzer) record(st MetricStats) {
	a.done[st.Name] = struct{}{}
	a.finished = append(a.finished, st)
}

// metricAcc accumulates one metric's series.
type metricAcc struct {
	name     string
	observed uint64
	labels   map[string]*labelAcc
	owners   *valueCounts // nil without an owner hook
}

// newMetricAcc clones name, which may be backed by a source buffer.
func newMetricAcc(name string, cfg *config) *metricAcc {
	m := &metricAcc{name: strings.Clone(name), labels: make(map[string]*labelAcc)}
	if cfg.owner != nil {
		owners := newValueCounts()
		m.owners = &owners
	}
	return m
}

func (m *metricAcc) add(s source.Series, cfg *config) {
	m.observed++
	last := "" // name of the previous counted label
	for _, l := range s.Labels {
		// Labels arrive sorted by name, so a repeated name is adjacent. An
		// unsorted, non-adjacent repeat is counted again rather than paying
		// for a set on every series.
		if l.Name == "" || l.Value == "" || l.Name == last {
			continue
		}
		last = l.Name
		acc := m.labels[l.Name]
		if acc == nil {
			acc = newLabelAcc()
			m.labels[strings.Clone(l.Name)] = acc
		}
		acc.add(l.Value, cfg)
	}
	if m.owners != nil {
		if owner := cfg.owner(s); !m.owners.inc(owner) {
			m.owners.put(owner)
		}
	}
}

// stats returns the statistics of a complete stream; the caller sets Complete.
func (m *metricAcc) stats(cfg *config) MetricStats {
	st := MetricStats{Name: m.name, Series: m.observed, Observed: m.observed, Labels: make([]LabelStats, 0, len(m.labels))}
	for name, l := range m.labels {
		st.Labels = append(st.Labels, l.stats(name, cfg))
	}
	sortLabels(st.Labels)
	if m.owners != nil {
		st.Owners = m.owners.ownerCounts()
	}
	return st
}
