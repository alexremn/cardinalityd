// Package source defines how metric backends hand series to consumers.
//
// A backend either streams every series of a metric, or — when it can
// aggregate server-side and streaming would be unsafe — delivers one summary
// per metric. Consumers implement Sink and do not care which backend ran.
package source

import (
	"context"
	"slices"
	"strings"
)

// Metric types, in OpenMetrics terms.
const (
	TypeCounter        = "counter"
	TypeGauge          = "gauge"
	TypeHistogram      = "histogram"
	TypeGaugeHistogram = "gaugehistogram"
	TypeSummary        = "summary"
	TypeInfo           = "info"
	TypeStateSet       = "stateset"
)

// typeSuffixes lists, per suffix of a series name, the family types whose
// samples carry it (OpenMetrics 1.0). No name ends in two of them.
var typeSuffixes = []struct {
	suffix string
	types  []string
}{
	{"_bucket", []string{TypeHistogram, TypeGaugeHistogram}},
	{"_sum", []string{TypeHistogram, TypeSummary}},
	{"_count", []string{TypeHistogram, TypeSummary}},
	{"_gsum", []string{TypeGaugeHistogram}},
	{"_gcount", []string{TypeGaugeHistogram}},
	{"_total", []string{TypeCounter}},
	{"_created", []string{TypeCounter, TypeHistogram, TypeSummary}},
	{"_info", []string{TypeInfo}},
}

// TypeOf returns the type of a series name given the declared types of
// metric families, or "" when unknown.
//
// A family named exactly metric wins. Otherwise the name may derive from a
// family by a suffix, which counts only when that family's type produces it:
// "x_bucket" is a histogram only if "x" is one. A declared value that is not
// one of the Type constants, such as "unknown", counts as no declaration.
func TypeOf(families map[string]string, metric string) string {
	if t := declared(families, metric); t != "" {
		return t
	}
	family, types, found := derivedFamily(metric)
	if t := declared(families, family); found && slices.Contains(types, t) {
		return t
	}
	return ""
}

// TypeFamilies returns the families whose declarations TypeOf reads for
// metric: the metric's own name, then the family its suffix derives it
// from, if it has one. The work is linear in the length of the name.
func TypeFamilies(metric string) []string {
	if family, _, found := derivedFamily(metric); found {
		return []string{metric, family}
	}
	return []string{metric}
}

// derivedFamily cuts the first suffix of typeSuffixes that metric ends in
// and returns what remains and the types that produce the suffix.
func derivedFamily(metric string) (family string, types []string, found bool) {
	for _, s := range typeSuffixes {
		if family, found := strings.CutSuffix(metric, s.suffix); found {
			return family, s.types, true
		}
	}
	return "", nil, false
}

// declared returns the family's type if it is one of the Type constants.
func declared(families map[string]string, family string) string {
	switch t := families[family]; t {
	case TypeCounter, TypeGauge, TypeHistogram, TypeGaugeHistogram, TypeSummary, TypeInfo, TypeStateSet:
		return t
	}
	return ""
}

// MaxNameBytes is the longest metric or label name the analysis accepts. A
// source that is handed a longer one by a backend skips it before spending
// a request on it.
const MaxNameBytes = 1024

// Label is one name/value pair of a series.
type Label struct {
	Name  string
	Value string
}

// Series identifies one time series.
type Series struct {
	// Metric is the value of the __name__ label.
	Metric string
	// Labels is sorted by Name and never contains __name__ or empty values:
	// an empty label value means the label is absent.
	Labels []Label
}

// MetricEnd tells a sink that a metric's series stream is over.
type MetricEnd struct {
	Metric string
	// Truncated reports that the backend cut the stream short, so the series
	// delivered are a subset.
	Truncated bool
	// Reported is the series count the backend states for the metric, or 0
	// when it does not say.
	Reported uint64
}

// ValueCount is a label value with the number of series carrying it.
type ValueCount struct {
	Value  string
	Series uint64
}

// LabelSummary is a backend-computed aggregate for one label of one metric.
type LabelSummary struct {
	Name string
	// Series is the number of series that carry the label.
	Series uint64
	// Distinct is the number of distinct values.
	Distinct uint64
	// Top holds the values with the most series, descending.
	Top []ValueCount
	// Sample holds further values, without counts, for pattern detection.
	Sample []string
}

// MetricSummary is a backend-computed aggregate for one metric.
type MetricSummary struct {
	Metric string
	Series uint64
	Labels []LabelSummary
	// Partial reports that Labels leaves out labels the metric has: the
	// backend's list was cut, or it gave one of a label's counts and not
	// the other. Series is still the metric's whole count.
	Partial bool
}

// Sink consumes what a Source produces. A Source never calls a Sink
// concurrently, so implementations need no locking. Returning an error stops
// the stream; the Source returns that error.
type Sink interface {
	// Series delivers one series. The Sink must not retain s.Labels.
	Series(s Series) error
	// EndMetric signals that no further series follow for the metric, which
	// lets a sink release per-metric state early. Sources that cannot
	// guarantee grouping never call it.
	EndMetric(e MetricEnd) error
	// Summary delivers a server-side aggregate in place of a metric's series.
	Summary(m MetricSummary) error
}

// Stats describes a finished stream.
type Stats struct {
	// Backend names the detected implementation, such as "prometheus" or
	// "victoriametrics"; empty when unknown or not applicable.
	Backend string
	// BackendVersion is the version the backend reports about itself.
	BackendVersion string
	// TotalSeries is the backend-wide active series count, or 0 when the
	// backend does not report one.
	TotalSeries uint64
	// MetricTypes maps a metric name, as in Series.Metric, to its type. A
	// metric of unknown type has no entry; nil when the source knows no types.
	MetricTypes map[string]string
	// ResourceLabels names the labels that describe the entity producing a
	// series (OpenTelemetry resource attributes and scope) rather than a
	// dimension its instrumentation chose. Sorted; nil when the source cannot
	// tell.
	ResourceLabels []string
	// Warnings are non-fatal problems worth showing to the user.
	Warnings []string
}

// Source produces series from one backend.
type Source interface {
	// Stream delivers everything the source selects to sink and returns once
	// the stream is complete, the context ends, or the sink fails.
	Stream(ctx context.Context, sink Sink) (Stats, error)
}
