package otlp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/cespare/xxhash/v2"

	"github.com/alexremn/cardinalityd/internal/source"
)

const (
	// ctxCheckEvery is how many data points pass between context checks.
	ctxCheckEvery = 4096
	// maxQuoteBytes bounds how much of a name an error repeats.
	maxQuoteBytes = 256

	scopeNameLabel    = "otel.scope.name"
	scopeVersionLabel = "otel.scope.version"
	metricNameLabel   = "__name__"
)

// origin says where a label came from. On a key collision the lowest wins.
type origin uint8

const (
	fromPoint origin = iota
	fromResource
	fromScope
)

// tagged is a label before collisions are resolved.
type tagged struct {
	name, value string
	origin      origin
}

// builder turns documents into distinct series and collects the Stats.
type builder struct {
	sink source.Sink

	// seen holds one hash per delivered series, at most maxSeries of them:
	// every export of a cumulative stream repeats a series.
	// ponytail: a 64-bit hash collision would drop a distinct series; the
	// odds are about 1 in a million at five million series. Keep full keys
	// if that ever matters.
	seen      map[uint64]struct{}
	maxSeries uint64
	digest    xxhash.Digest
	total     uint64
	points    uint64

	types map[string]string
	// Label names by the origin of their value in a data point.
	resourceNames, pointNames map[string]struct{}

	unnamed, badKeys, otherSignals uint64

	shared []tagged // the current resource and scope
	buf    []tagged
	labels []source.Label
}

func newBuilder(sink source.Sink, maxSeries uint64) *builder {
	return &builder{
		sink:          sink,
		seen:          map[uint64]struct{}{},
		maxSeries:     maxSeries,
		types:         map[string]string{},
		resourceNames: map[string]struct{}{},
		pointNames:    map[string]struct{}{},
	}
}

func (b *builder) document(ctx context.Context, doc *document) error {
	if doc.SnakeCase {
		return errors.New("field resource_metrics: OTLP JSON uses lowerCamelCase field names, resourceMetrics, " +
			"not the protobuf field names")
	}
	// One file exporter can serve the pipelines of several signals.
	if len(doc.ResourceMetrics) == 0 && (doc.ResourceSpans || doc.ResourceLogs || doc.ResourceProfiles) {
		b.otherSignals++
		return nil
	}
	for i := range doc.ResourceMetrics {
		rm := &doc.ResourceMetrics[i]
		for j := range rm.ScopeMetrics {
			sm := &rm.ScopeMetrics[j]
			if err := b.share(rm.Resource.Attributes, sm.Scope); err != nil {
				return err
			}
			for k := range sm.Metrics {
				if err := b.metric(ctx, &sm.Metrics[k]); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// share converts the labels every series of one scope carries.
func (b *builder) share(attrs []keyValue, sc scope) error {
	var err error
	b.shared, err = b.appendAttributes(b.shared[:0], attrs, fromResource)
	if err != nil {
		return fmt.Errorf("resource %w", err)
	}
	if sc.Name != "" {
		b.shared = append(b.shared, tagged{name: scopeNameLabel, value: sc.Name, origin: fromScope})
	}
	if sc.Version != "" {
		b.shared = append(b.shared, tagged{name: scopeVersionLabel, value: sc.Version, origin: fromScope})
	}
	return nil
}

func (b *builder) metric(ctx context.Context, m *metric) error {
	typ, pts, err := m.data()
	if err != nil {
		return fmt.Errorf("metric %s: %w", quote(m.Name), err)
	}
	if m.Name == "" {
		b.unnamed++
		b.points += uint64(len(pts))
		return nil
	}
	if _, known := b.types[m.Name]; !known && typ != "" {
		b.types[m.Name] = typ
	}
	for i := range pts {
		if b.points%ctxCheckEvery == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		b.points++
		if err := b.series(m.Name, pts[i].Attributes); err != nil {
			return fmt.Errorf("metric %s: %w", quote(m.Name), err)
		}
	}
	return nil
}

// data returns the metric's type and data points. A metric without data
// has neither.
func (m *metric) data() (typ string, pts []dataPoint, err error) {
	kinds := 0
	if m.Gauge != nil {
		kinds++
		typ, pts = source.TypeGauge, m.Gauge.DataPoints
	}
	if m.Sum != nil {
		kinds++
		typ, pts = source.TypeGauge, m.Sum.DataPoints
		if m.Sum.IsMonotonic {
			typ = source.TypeCounter
		}
	}
	for _, h := range []*points{m.Histogram, m.ExponentialHistogram} {
		if h != nil {
			kinds++
			typ, pts = source.TypeHistogram, h.DataPoints
		}
	}
	if m.Summary != nil {
		kinds++
		typ, pts = source.TypeSummary, m.Summary.DataPoints
	}
	if kinds > 1 {
		return "", nil, errors.New("it sets more than one of gauge, sum, histogram, exponentialHistogram and summary")
	}
	return typ, pts, nil
}

// series delivers the series of one data point unless it was seen before.
// Data point attributes win over the resource's, and those over the scope;
// within one list the first of a repeated key wins. A winning empty value
// means the label is absent.
func (b *builder) series(name string, attrs []keyValue) error {
	var err error
	b.buf, err = b.appendAttributes(b.buf[:0], attrs, fromPoint)
	if err != nil {
		return err
	}
	b.buf = append(b.buf, b.shared...)
	slices.SortStableFunc(b.buf, func(x, y tagged) int {
		return cmp.Or(strings.Compare(x.name, y.name), cmp.Compare(x.origin, y.origin))
	})
	b.labels = b.labels[:0]
	for i, t := range b.buf {
		if (i > 0 && t.name == b.buf[i-1].name) || t.value == "" {
			continue
		}
		b.labels = append(b.labels, source.Label{Name: t.name, Value: t.value})
	}
	// Before the duplicate check: which series comes first must not decide
	// where a label is said to come from.
	b.noteOrigins()
	s := source.Series{Metric: name, Labels: b.labels}
	key := seriesKey(&b.digest, s)
	if _, dup := b.seen[key]; dup {
		return nil
	}
	if b.maxSeries > 0 && uint64(len(b.seen)) >= b.maxSeries {
		return fmt.Errorf("%w: the input has more than %d distinct series", ErrSeriesLimit, b.maxSeries)
	}
	b.seen[key] = struct{}{}
	if err := b.sink.Series(s); err != nil {
		return err
	}
	b.total++
	return nil
}

// noteOrigins records where the labels of the data point just converted
// came from.
func (b *builder) noteOrigins() {
	for i, t := range b.buf {
		if (i > 0 && t.name == b.buf[i-1].name) || t.value == "" {
			continue
		}
		names := b.resourceNames
		if t.origin == fromPoint {
			names = b.pointNames
		}
		if _, ok := names[t.name]; !ok {
			names[t.name] = struct{}{}
		}
	}
}

// appendAttributes converts attributes into labels. An empty key, which the
// specification forbids, and __name__, which the series contract reserves,
// cannot be labels; they are counted and left out.
func (b *builder) appendAttributes(out []tagged, attrs []keyValue, o origin) ([]tagged, error) {
	for i := range attrs {
		kv := &attrs[i]
		if kv.Key == "" || kv.Key == metricNameLabel {
			b.badKeys++
			continue
		}
		value, err := valueString(&kv.Value)
		if err != nil {
			return nil, fmt.Errorf("attribute %s: %w", quote(kv.Key), err)
		}
		out = append(out, tagged{name: kv.Key, value: value, origin: o})
	}
	return out, nil
}

// stats reports what has been read so far.
func (b *builder) stats() source.Stats {
	st := source.Stats{TotalSeries: b.total, ResourceLabels: []string{}}
	if len(b.types) > 0 {
		st.MetricTypes = b.types
	}
	for _, name := range slices.Sorted(maps.Keys(b.resourceNames)) {
		if _, chosen := b.pointNames[name]; !chosen {
			st.ResourceLabels = append(st.ResourceLabels, name)
		}
	}
	if b.unnamed > 0 {
		st.Warnings = append(st.Warnings, fmt.Sprintf("%d metrics without a name were skipped", b.unnamed))
	}
	if b.badKeys > 0 {
		st.Warnings = append(st.Warnings, fmt.Sprintf(
			"%d attributes with an empty key or the reserved key __name__ were ignored", b.badKeys))
	}
	if b.otherSignals > 0 {
		st.Warnings = append(st.Warnings, fmt.Sprintf(
			"%d documents of traces, logs or profiles were skipped", b.otherSignals))
	}
	// An empty input is valid, and is rarely what was meant.
	if b.points == 0 {
		st.Warnings = append(st.Warnings, "the input contains no metric data points")
	}
	return st
}

// keySeparator cannot occur in a name or value: both are valid UTF-8.
var keySeparator = []byte{0xff}

// seriesKey hashes the identity of a series: its metric name and labels.
func seriesKey(d *xxhash.Digest, s source.Series) uint64 {
	d.Reset()
	_, _ = d.WriteString(s.Metric)
	for _, l := range s.Labels {
		_, _ = d.Write(keySeparator)
		_, _ = d.WriteString(l.Name)
		_, _ = d.Write(keySeparator)
		_, _ = d.WriteString(l.Value)
	}
	return d.Sum64()
}

// quote bounds and escapes a name from the input for an error message.
func quote(s string) string {
	if len(s) > maxQuoteBytes {
		s = s[:maxQuoteBytes] + "…"
	}
	return strconv.Quote(s)
}
