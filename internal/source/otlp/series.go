package otlp

import (
	"cmp"
	"fmt"
	"hash/maphash"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/alexremn/cardinalityd/internal/source"
)

const (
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

// shared is what every series of one scope has in common: the resource's
// and the scope's labels, sorted, one per name, with their hashes, so that
// a data point costs only its own attributes.
type shared struct {
	ready  bool
	labels []tagged
	hashes []uint64 // 0 for an empty value
	sum    uint64   // of hashes
	index  map[string]int
}

// builder turns data points into distinct series and collects the Stats.
//
// What it keeps for the whole run: one hash per distinct series, at most
// maxSeries of them; the types of metrics with a delivered series and the
// names among them with two types; and the label names of delivered
// series by where they came from. Names are at most source.MaxNameBytes
// long, and the analysis keeps and counts every one of them too, so its
// --memory-limit ends a run of ever new names before these maps matter.
type builder struct {
	sink source.Sink

	// seen holds the keys of delivered series: every export of a cumulative
	// stream repeats a series. A key is the sum, modulo 2^64, of a hash of
	// the metric name and one of each label, all seeded per run, so that a
	// data point's key is the scope's sum adjusted by its own labels, and a
	// file cannot be prepared to make two series collide.
	// ponytail: an accidental collision of two keys would drop a distinct
	// series; the odds are about 1 in a million at five million series.
	// Keep full keys if that ever matters.
	seen      map[uint64]struct{}
	maxSeries uint64
	seed      maphash.Seed
	hash      maphash.Hash
	total     uint64
	points    uint64
	work      int // since the last context check

	types     map[string]string
	conflicts map[string]struct{}
	conflict  string // the first name with two types
	// Label names by the origin of their value in a series.
	resourceNames, pointNames map[string]struct{}

	unnamed, badNames, kindless, badSeries, unknownSeries, otherSignals, unknownDocs uint64
	kindlessExample, unknownExample                                                  string

	labels []source.Label
}

func newBuilder(sink source.Sink, maxSeries uint64) *builder {
	b := &builder{
		sink:          sink,
		seen:          map[uint64]struct{}{},
		maxSeries:     maxSeries,
		seed:          maphash.MakeSeed(),
		types:         map[string]string{},
		conflicts:     map[string]struct{}{},
		resourceNames: map[string]struct{}{},
		pointNames:    map[string]struct{}{},
	}
	b.hash.SetSeed(b.seed)
	return b
}

func (b *builder) metricHash(name string) uint64 {
	b.hash.Reset()
	_ = b.hash.WriteByte(0)
	_, _ = b.hash.WriteString(name)
	return b.hash.Sum64()
}

func (b *builder) labelHash(t tagged) uint64 {
	b.hash.Reset()
	_ = b.hash.WriteByte(1)
	_, _ = b.hash.WriteString(t.name)
	// 0xff cannot occur in a name or value: both are valid UTF-8.
	_ = b.hash.WriteByte(0xff)
	_, _ = b.hash.WriteString(t.value)
	return b.hash.Sum64()
}

// byName orders labels by name, then by where they came from.
func byName(x, y tagged) int {
	return cmp.Or(strings.Compare(x.name, y.name), cmp.Compare(x.origin, y.origin))
}

// prepare sets sh to the labels of resource and sc: the resource wins over
// the scope, and within the resource the first of a repeated key.
func (b *builder) prepare(sh *shared, resource []tagged, sc scope) {
	sh.labels = append(sh.labels[:0], resource...)
	if sc.name != "" {
		sh.labels = append(sh.labels, tagged{name: scopeNameLabel, value: sc.name, origin: fromScope})
	}
	if sc.version != "" {
		sh.labels = append(sh.labels, tagged{name: scopeVersionLabel, value: sc.version, origin: fromScope})
	}
	sh.labels = firstOfEach(sh.labels)
	sh.hashes, sh.sum = sh.hashes[:0], 0
	if sh.index == nil {
		sh.index = map[string]int{}
	}
	clear(sh.index)
	for i, t := range sh.labels {
		var h uint64
		if t.value != "" {
			h = b.labelHash(t)
		}
		sh.hashes = append(sh.hashes, h)
		sh.sum += h
		sh.index[t.name] = i
	}
	sh.ready = true
	b.work += len(sh.labels)
}

// firstOfEach sorts labels by name, keeping the first of each name: the
// lowest origin, and within one origin the first written.
func firstOfEach(labels []tagged) []tagged {
	slices.SortStableFunc(labels, byName)
	out := labels[:0]
	for _, t := range labels {
		if len(out) == 0 || out[len(out)-1].name != t.name {
			out = append(out, t)
		}
	}
	return out
}

// series delivers the series of one data point unless it was seen before,
// and reports whether it was new. Data point attributes win over the
// resource's, and those over the scope; within one list the first of a
// repeated key wins. A winning empty value means the label is absent. A
// repeat costs only its own attributes; a new series also the shared ones.
func (b *builder) series(m *metricState, point []tagged, sh *shared, found issues) (bool, error) {
	point = firstOfEach(point)
	key := m.hash + sh.sum
	for _, t := range point {
		if i, ok := sh.index[t.name]; ok {
			key -= sh.hashes[i]
		}
		if t.value != "" {
			key += b.labelHash(t)
			if _, ok := b.pointNames[t.name]; !ok {
				b.pointNames[t.name] = struct{}{}
			}
		}
	}
	if _, dup := b.seen[key]; dup {
		return false, nil
	}
	if b.maxSeries > 0 && uint64(len(b.seen)) >= b.maxSeries {
		return false, fmt.Errorf("%w: the input has more than %d distinct series", ErrSeriesLimit, b.maxSeries)
	}
	b.seen[key] = struct{}{}
	b.work += len(sh.labels)
	if err := b.sink.Series(source.Series{Metric: m.name, Labels: b.merge(point, sh.labels)}); err != nil {
		return false, err
	}
	b.total++
	if found.badKey {
		b.badSeries++
	}
	if found.unknownKind != "" {
		b.unknownSeries++
		if b.unknownExample == "" {
			b.unknownExample = found.unknownKind
		}
	}
	return true, nil
}

// merge builds a series' labels from the data point's and the shared ones,
// both sorted with one entry per name, and records where each came from.
func (b *builder) merge(point, common []tagged) []source.Label {
	b.labels = b.labels[:0]
	add := func(t tagged) {
		if t.value == "" {
			return
		}
		b.labels = append(b.labels, source.Label{Name: t.name, Value: t.value})
		if _, ok := b.resourceNames[t.name]; !ok && t.origin != fromPoint {
			b.resourceNames[t.name] = struct{}{}
		}
	}
	i, j := 0, 0
	for i < len(point) || j < len(common) {
		switch {
		case j == len(common) || i < len(point) && point[i].name < common[j].name:
			add(point[i])
			i++
		case i == len(point) || common[j].name < point[i].name:
			add(common[j])
			j++
		default:
			// The data point wins.
			add(point[i])
			i, j = i+1, j+1
		}
	}
	return b.labels
}

// metricDone takes note of a metric once it has been read. Its type is
// recorded only when one of its series was delivered, so that metrics
// without data cannot grow the map; a name seen with another type keeps
// the first.
func (b *builder) metricDone(m *metricState) {
	switch {
	case m.badName:
		b.badNames++
	case m.name == "":
		b.unnamed++
	case m.kind == "":
		b.kindless++
		if b.kindlessExample == "" {
			b.kindlessExample = m.name
		}
	case m.points == 0:
	default:
		prev, known := b.types[m.name]
		switch {
		case known && prev != m.typ:
			if _, counted := b.conflicts[m.name]; !counted {
				b.conflicts[m.name] = struct{}{}
				if b.conflict == "" {
					b.conflict = m.name
				}
			}
		case !known && m.delivered:
			b.types[m.name] = m.typ
		}
	}
}

// stats reports what has been read so far.
func (b *builder) stats() source.Stats {
	st := source.Stats{TotalSeries: b.total, ResourceLabels: []string{}, Warnings: b.warnings()}
	if len(b.types) > 0 {
		st.MetricTypes = b.types
	}
	for _, name := range slices.Sorted(maps.Keys(b.resourceNames)) {
		if _, chosen := b.pointNames[name]; !chosen {
			st.ResourceLabels = append(st.ResourceLabels, name)
		}
	}
	return st
}

// repeats says that a count is of entries, which every export of the same
// metrics repeats.
const repeats = " (counted in every export that carries them)"

func (b *builder) warnings() []string {
	var out []string
	if b.unnamed > 0 {
		out = append(out, count(b.unnamed, "metric without a name was", "metrics without a name were")+" skipped"+repeats)
	}
	if b.badNames > 0 {
		out = append(out, count(b.badNames, "metric", "metrics")+" with a name that is not valid UTF-8 "+
			verb(b.badNames, "was", "were")+" skipped"+repeats)
	}
	if b.kindless > 0 {
		out = append(out, count(b.kindless, "metric", "metrics")+" with none of the data kinds gauge, sum, histogram, "+
			"exponentialHistogram and summary "+verb(b.kindless, "was", "were")+" skipped"+repeats+
			", for example "+quote(b.kindlessExample))
	}
	if b.badSeries > 0 {
		out = append(out, fmt.Sprintf("attributes with an empty key, the reserved key __name__ or a key that is "+
			"not valid UTF-8 were left out of %d series", b.badSeries))
	}
	if b.unknownSeries > 0 {
		out = append(out, fmt.Sprintf("attributes whose value has no known kind were left out of %d series, "+
			"for example attribute %s", b.unknownSeries, quote(b.unknownExample)))
	}
	if n := uint64(len(b.conflicts)); n > 0 {
		out = append(out, count(n, "metric was", "metrics were")+" sent with two different types and "+
			verb(n, "keeps the one it was", "keep the one they were")+" first seen with, for example "+quote(b.conflict))
	}
	if b.otherSignals > 0 {
		out = append(out, count(b.otherSignals, "document", "documents")+" of traces, logs or profiles "+
			verb(b.otherSignals, "was", "were")+" skipped")
	}
	if b.unknownDocs > 0 {
		out = append(out, count(b.unknownDocs, "document", "documents")+" without resourceMetrics, resourceSpans, "+
			"resourceLogs or resourceProfiles "+verb(b.unknownDocs, "was", "were")+" ignored")
	}
	// An empty input is valid, and is rarely what was meant.
	if b.points == 0 {
		out = append(out, "the input contains no metric data points")
	}
	return out
}

func count(n uint64, one, many string) string {
	return strconv.FormatUint(n, 10) + " " + verb(n, one, many)
}

func verb(n uint64, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// quote bounds and escapes a name from the input for an error message.
func quote(s string) string {
	if len(s) > maxQuoteBytes {
		s = s[:maxQuoteBytes] + "…"
	}
	return strconv.Quote(s)
}
