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
	"math"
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
	// string is counted as-is (including ""), abbreviated like a label value
	// when it is longer than MaxValueBytes.
	Owner func(source.Series) string
	// MemoryLimit bounds the memory the analyzer retains, in bytes, by its
	// own estimate. Zero means no limit.
	MemoryLimit uint64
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
	keys     keyer
	mem      int64 // estimated retained bytes
	limit    int64 // 0: no limit
	err      error // set once the limit is passed; the run is over
}

var _ source.Sink = (*Analyzer)(nil)

// New returns an empty Analyzer.
func New(opts Options) *Analyzer {
	return &Analyzer{
		cfg:    newConfig(opts),
		active: make(map[string]*metricAcc),
		done:   make(map[string]struct{}),
		limit:  limitBytes(opts.MemoryLimit),
	}
}

// Series counts one series. It fails for an empty metric name, for a name
// longer than 1024 bytes, for a metric that EndMetric, Summary or Snapshot
// already finished, and, from then on, once the memory estimate passes
// Options.MemoryLimit. It does not retain s or any string in it.
func (a *Analyzer) Series(s source.Series) error {
	if a.err != nil {
		return a.err
	}
	if len(s.Metric) > maxNameBytes {
		return metricNameError(s.Metric)
	}
	for i := range s.Labels {
		if len(s.Labels[i].Name) > maxNameBytes {
			return labelNameError(s.Metric, s.Labels[i].Name)
		}
	}
	m := a.active[s.Metric]
	if m == nil {
		var err error
		if m, err = a.start(s.Metric); err != nil {
			return err
		}
	}
	a.mem += m.add(s, a.cfg, &a.keys)
	return a.checkLimit(s.Metric)
}

func (a *Analyzer) start(name string) (*metricAcc, error) {
	if name == "" {
		return nil, errors.New("series has no metric name")
	}
	if _, ok := a.done[name]; ok {
		return nil, fmt.Errorf("series for metric %q arrived after the metric was finished", name)
	}
	m := a.newMetric(name)
	a.active[m.name] = m
	return m, nil
}

// newMetric returns an accumulator for name and charges it to the estimate.
func (a *Analyzer) newMetric(name string) *metricAcc {
	m := newMetricAcc(name, a.cfg)
	a.mem += memMetricSlot + m.bytes
	return m
}

// EndMetric finalizes a metric and releases its accumulators. An unknown
// metric is recorded only when the stream was truncated, with the reported
// series count. Ending a metric twice is an error.
func (a *Analyzer) EndMetric(e source.MetricEnd) error {
	switch {
	case e.Metric == "":
		return errors.New("end of metric has no metric name")
	case len(e.Metric) > maxNameBytes:
		return metricNameError(e.Metric)
	}
	if _, ok := a.done[e.Metric]; ok {
		return fmt.Errorf("metric %q ended after it was already finished", e.Metric)
	}
	m := a.active[e.Metric]
	if m == nil {
		if !e.Truncated {
			return nil
		}
		m = a.newMetric(e.Metric)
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
		// A backend can report any count; a total that wrapped around would
		// be smaller than one of its parts.
		if sum := total + metrics[i].Series; sum >= total {
			total = sum
		} else {
			total = math.MaxUint64
		}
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
	a.mem -= m.bytes
	a.record(st)
	delete(a.active, m.name)
}

// record stores the statistics of a finished metric and charges what they
// keep.
func (a *Analyzer) record(st MetricStats) {
	a.done[st.Name] = struct{}{}
	a.finished = append(a.finished, st)
	a.mem += statsMem(&st)
}

// metricAcc accumulates one metric's series.
type metricAcc struct {
	name     string
	observed uint64
	bytes    int64 // estimated bytes released when the metric finishes
	labels   map[string]*labelAcc
	owners   *valueCounts // nil without an owner hook
}

// newMetricAcc clones name, which may be backed by a source buffer.
func newMetricAcc(name string, cfg *config) *metricAcc {
	m := &metricAcc{name: strings.Clone(name), labels: make(map[string]*labelAcc)}
	m.bytes = memMetric + strMem(m.name)
	if cfg.owner != nil {
		owners := newValueCounts()
		m.owners = &owners
		m.bytes += memLabel
	}
	return m
}

// add counts one series and returns the change in retained bytes; values
// are counted under their keys.
func (m *metricAcc) add(s source.Series, cfg *config, keys *keyer) int64 {
	m.observed++
	var delta int64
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
			name := strings.Clone(l.Name)
			m.labels[name] = acc
			delta += memLabel + strMem(name)
		}
		v := l.Value
		if len(v) > MaxValueBytes { // checked here because key does not inline
			v = keys.abbrev(v)
		}
		delta += acc.add(v, cfg)
	}
	if m.owners != nil {
		if owner := keys.key(cfg.owner(s)); !m.owners.inc(owner) {
			delta += m.owners.put(owner)
		}
	}
	m.bytes += delta
	return delta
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
