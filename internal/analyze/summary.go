package analyze

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"slices"
	"strings"

	"github.com/cespare/xxhash/v2"

	"github.com/alexremn/cardinalityd/internal/source"
)

// Summary records a backend-computed aggregate for a metric that has not
// been seen yet. It fails like Series for missing or overlong names and once
// the memory estimate passes Options.MemoryLimit. It does not retain m or
// anything it references.
func (a *Analyzer) Summary(m source.MetricSummary) error {
	switch {
	case a.err != nil:
		return a.err
	case m.Metric == "":
		return errors.New("summary has no metric name")
	case len(m.Metric) > maxNameBytes:
		return metricNameError(m.Metric)
	}
	for i := range m.Labels {
		if len(m.Labels[i].Name) > maxNameBytes {
			return labelNameError(m.Metric, m.Labels[i].Name)
		}
	}
	if _, ok := a.active[m.Metric]; ok {
		return fmt.Errorf("summary for metric %q, which is already receiving series", m.Metric)
	}
	if _, ok := a.done[m.Metric]; ok {
		return fmt.Errorf("summary for metric %q, which was already finished", m.Metric)
	}
	st := MetricStats{
		Name:       strings.Clone(m.Metric),
		Series:     m.Series,
		Complete:   !m.Partial,
		Summarized: true,
		Labels:     make([]LabelStats, 0, len(m.Labels)),
	}
	for i := range m.Labels {
		if m.Labels[i].Name != "" {
			st.Labels = append(st.Labels, summaryLabel(&m.Labels[i], a.cfg))
		}
	}
	sortLabels(st.Labels)
	if a.cfg.owner != nil {
		// A summary carries no per-series labels to attribute.
		st.Owners = []OwnerCount{}
	}
	a.record(st)
	return a.checkLimit(m.Metric)
}

// summaryLabel converts a backend label summary. The distribution is fully
// known when Top lists every distinct value; otherwise all of Top serves as
// the head of the entropy estimate.
func summaryLabel(l *source.LabelSummary, cfg *config) LabelStats {
	ranked := mergeTop(l.Top)
	counts := make([]uint64, len(ranked))
	top := make([]source.ValueCount, 0, min(cfg.topK, len(ranked)))
	// The sample only supplies values here, so its counts stay zero.
	sample := newBottomK(cfg.sampleSize)
	for i, vc := range ranked {
		counts[i] = vc.Series
		if i < cfg.topK {
			top = append(top, source.ValueCount{Value: strings.Clone(vc.Value), Series: vc.Series})
		}
		sample.offer(vc.Value, xxhash.Sum64String(vc.Value), 0)
	}
	for _, v := range l.Sample {
		if v != "" {
			key := abbreviate(v)
			sample.offer(key, xxhash.Sum64String(key), 0)
		}
	}
	st := LabelStats{
		Name:     strings.Clone(l.Name),
		Series:   l.Series,
		Distinct: l.Distinct,
		// The backend counted the values itself; only the distribution may
		// be partial.
		DistinctExact: true,
		Exact:         uint64(len(ranked)) >= l.Distinct,
		Top:           top,
		Sample:        sample.values(cfg.sampleSize),
	}
	if st.Exact {
		st.EntropyBits = exactEntropy(counts)
	} else {
		st.EntropyBits = headTailEntropy(counts, l.Series, l.Distinct)
	}
	st.EntropyScore = entropyScore(st.EntropyBits, l.Series)
	return st
}

// mergeTop returns a backend's top values in rank order, under their
// counting keys, without empty values (an empty value means the label is
// absent) and with repeated keys merged, their counts summed without
// overflow.
func mergeTop(top []source.ValueCount) []source.ValueCount {
	byValue := make([]source.ValueCount, 0, len(top))
	for _, vc := range top {
		if vc.Value != "" {
			byValue = append(byValue, source.ValueCount{Value: abbreviate(vc.Value), Series: vc.Series})
		}
	}
	slices.SortFunc(byValue, func(a, b source.ValueCount) int { return strings.Compare(a.Value, b.Value) })
	merged := make([]source.ValueCount, 0, len(byValue))
	for _, vc := range byValue {
		last := len(merged) - 1
		if last < 0 || merged[last].Value != vc.Value {
			merged = append(merged, vc)
			continue
		}
		sum, carry := bits.Add64(merged[last].Series, vc.Series, 0)
		if carry != 0 {
			sum = math.MaxUint64
		}
		merged[last].Series = sum
	}
	slices.SortFunc(merged, compareRank)
	return merged
}
