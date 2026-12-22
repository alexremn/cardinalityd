package promapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/alexremn/cardinalityd/internal/source"
)

// minSummaryTopN is the least topN asked for per metric: more top values make
// the consumer's entropy estimate better at no extra request.
const minSummaryTopN = 100

// summarise builds a metric's summary from the TSDB status aggregation. It
// returns a nil summary for a metric without series. Every list a server
// returns is cut to topN entries, which also bounds the number of requests.
// Each focusLabel call costs the server another scan of the metric's
// series, so a label whose whole distribution is already in the first
// response's name=value pairs gets no further call.
func (s *Source) summarise(ctx context.Context, w window, t target) (*source.MetricSummary, []string, error) {
	sel := metricSelector(t.name)
	topN := max(s.opts.TopK, minSummaryTopN)
	// One more than is analysed shows whether any label was left out.
	st, err := s.metricStatus(ctx, sel, topN+1, "")
	if err != nil {
		return nil, nil, err
	}
	if st.TotalSeries == nil || *st.TotalSeries == 0 {
		if t.reported == 0 {
			return nil, nil, nil
		}
		return nil, []string{fmt.Sprintf("the backend lists %d series, but its TSDB status for this metric reports none", t.reported)}, nil
	}
	labels, warnings := mergeLabels(&st, topN)
	// Each warning of mergeLabels is about labels it left out.
	partial := len(warnings) > 0
	pairs := pairValues(st.SeriesCountByLabelValuePair, labels, topN)
	for i := range labels {
		l := &labels[i]
		if top, complete := completeTop(pairs[l.Name], l); complete {
			l.Top = top
			continue
		}
		focus, err := s.metricStatus(ctx, sel, topN, l.Name)
		if errors.Is(err, errTooLarge) {
			// Values longer than the read limit allows for (SQL text, URLs):
			// the label keeps its counts, the metric is incomplete.
			warnings = append(warnings, fmt.Sprintf("label %q: its values were not listed: %v", clip(l.Name, maxServerText), err))
			partial = true
			continue
		}
		if err != nil {
			return nil, warnings, fmt.Errorf("label %q: %w", clip(l.Name, maxServerText), err)
		}
		l.Top = topValues(focus.SeriesCountByFocusLabelValue, topN)
		if l.Distinct <= uint64(len(l.Top)) {
			continue
		}
		warnings = append(warnings, s.sampleValues(ctx, w, sel, l)...)
	}
	return &source.MetricSummary{Metric: t.name, Series: *st.TotalSeries, Labels: labels, Partial: partial}, warnings, nil
}

// metricStatus sends a TSDB status call scoped to one metric and, when
// focusLabel is set, to the values of one label.
func (s *Source) metricStatus(ctx context.Context, sel string, topN int, focusLabel string) (tsdbStatus, error) {
	q := url.Values{"match[]": {sel}, "topN": {strconv.Itoa(topN)}}
	if focusLabel != "" {
		q.Set("focusLabel", focusLabel)
	}
	d, err := s.tsdbCall(ctx, q, metricStatusLimit(topN))
	return d.tsdbStatus, err
}

// valueEntryBudget is what one entry of a list of label values or of
// name=value pairs may take: VictoriaMetrics accepts values of up to 4,096
// bytes and names of up to 256 by default (-maxLabelValueLen,
// -maxLabelNameLen), their JSON, and half as much again.
const valueEntryBudget = 8 << 10

// metricStatusLimit is the read limit of a per-metric TSDB status: two lists
// of label names and two of values (the focus values and the name=value
// pairs) of at most topN entries each, and the metric's own entry.
func metricStatusLimit(topN int) int64 {
	return bodyLimit(2*topN+1) + int64(2*topN)*valueEntryBudget
}

// valuesLimit is the read limit of a list of at most n label values.
func valuesLimit(n int) int64 { return int64(n)*valueEntryBudget + bodySlack }

// mergeLabels joins the per-label series and distinct-value counts, sorted by
// name. A label in only one of the two lists has one count unknown, so it is
// left out rather than reported with a zero; the warnings say so.
func mergeLabels(st *tsdbStatus, topN int) (labels []source.LabelSummary, warnings []string) {
	series := labelCounts(st.SeriesCountByLabelName, topN)
	distinct := labelCounts(st.LabelValueCountByLabelName, topN)
	cut := len(st.SeriesCountByLabelName) > topN || len(st.LabelValueCountByLabelName) > topN
	if cut {
		warnings = append(warnings, fmt.Sprintf("at least %d labels; only those the backend listed were analysed", topN))
	}
	labels = make([]source.LabelSummary, 0, len(series))
	for name, n := range series {
		if d, inBoth := distinct[name]; inBoth {
			labels = append(labels, source.LabelSummary{Name: name, Series: n, Distinct: d})
		}
	}
	slices.SortFunc(labels, func(a, b source.LabelSummary) int { return strings.Compare(a.Name, b.Name) })
	if cut {
		return labels, warnings
	}
	for _, name := range oneSided(series, distinct) {
		warnings = append(warnings, fmt.Sprintf(
			"label %q is missing from one of the backend's label lists; it was not analysed", clip(name, maxServerText)))
	}
	return labels, warnings
}

// labelCounts maps the first topN label names of a list to their counts,
// keeping the first of repeated names and skipping "" and __name__.
func labelCounts(list []nameCount, topN int) map[string]uint64 {
	out := make(map[string]uint64, min(len(list), topN))
	for _, c := range list[:min(len(list), topN)] {
		if _, seen := out[c.Name]; seen || c.Name == "" || c.Name == "__name__" {
			continue
		}
		out[c.Name] = c.Value
	}
	return out
}

// oneSided lists, sorted, the names present in exactly one of a and b.
func oneSided(a, b map[string]uint64) []string {
	var out []string
	for name := range a {
		if _, found := b[name]; !found {
			out = append(out, name)
		}
	}
	for name := range b {
		if _, found := a[name]; !found {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// topValues turns a focusLabel list into Top: empty and repeated values
// dropped, sorted by series desc, then value.
func topValues(list []nameCount, topN int) []source.ValueCount {
	top := make([]source.ValueCount, 0, min(len(list), topN))
	seen := make(map[string]bool, cap(top))
	for _, c := range list[:min(len(list), topN)] {
		if c.Name == "" || seen[c.Name] {
			continue
		}
		seen[c.Name] = true
		top = append(top, source.ValueCount{Value: c.Name, Series: c.Value})
	}
	sortTop(top)
	return top
}

// sortTop orders values by series desc, then value.
func sortTop(top []source.ValueCount) {
	slices.SortFunc(top, func(a, b source.ValueCount) int {
		if c := cmp.Compare(b.Series, a.Series); c != 0 {
			return c
		}
		return strings.Compare(a.Value, b.Value)
	})
}

// pairValues groups the first topN name=value pairs by label name, split at
// the first "=". Entries without "=", with an empty value, repeated, or for
// __name__ are skipped. It returns nil, which disables the shortcut, when a
// label name contains "=": a pair could then not be split reliably.
func pairValues(pairs []nameCount, labels []source.LabelSummary, topN int) map[string][]source.ValueCount {
	for _, l := range labels {
		if strings.Contains(l.Name, "=") {
			return nil
		}
	}
	out := map[string][]source.ValueCount{}
	seen := map[string]bool{}
	for _, p := range pairs[:min(len(pairs), topN)] {
		name, value, found := strings.Cut(p.Name, "=")
		if !found || name == "__name__" || value == "" || seen[p.Name] {
			continue
		}
		seen[p.Name] = true
		out[name] = append(out[name], source.ValueCount{Value: value, Series: p.Value})
	}
	return out
}

// completeTop returns l's whole value distribution when values holds every
// value (as many as Distinct) and every series (counts summing to Series).
func completeTop(values []source.ValueCount, l *source.LabelSummary) ([]source.ValueCount, bool) {
	if len(values) == 0 || uint64(len(values)) != l.Distinct {
		return nil, false
	}
	var sum uint64
	for _, v := range values {
		if v.Series > l.Series-sum { // also rejects sums that would wrap
			return nil, false
		}
		sum += v.Series
	}
	if sum != l.Series {
		return nil, false
	}
	top := slices.Clone(values)
	sortTop(top)
	return top, true
}

// sampleValues sets l.Sample to up to SampleSize further values of the
// label, minus empty values, repeats and values already in Top. It returns
// the warnings to record for the metric: a failure, which leaves the label
// without a sample but does not fail the metric, or what the backend said
// next to the values.
func (s *Source) sampleValues(ctx context.Context, w window, sel string, l *source.LabelSummary) []string {
	q := url.Values{
		"match[]":          {sel},
		"start":            {w.start},
		"end":              {w.end},
		"limit":            {strconv.Itoa(s.opts.SampleSize)},
		"partial_response": {"false"},
	}
	prefix := fmt.Sprintf("label %q: value sample: ", clip(l.Name, maxServerText))
	r, err := getResponse[[]string](ctx, s.client,
		s.client.endpoint(q, "api", "v1", "label", pathSegment(l.Name), "values"), valuesLimit(s.opts.SampleSize))
	if err != nil {
		return []string{prefix + err.Error()}
	}
	var warnings []string
	for _, warning := range keptWarnings(r.Warnings) {
		warnings = append(warnings, prefix+warning)
	}
	values := r.Data[:min(len(r.Data), s.opts.SampleSize)]
	skip := make(map[string]bool, len(l.Top)+len(values))
	for _, vc := range l.Top {
		skip[vc.Value] = true
	}
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v == "" || skip[v] {
			continue
		}
		skip[v] = true
		out = append(out, v)
	}
	l.Sample = out
	return warnings
}
