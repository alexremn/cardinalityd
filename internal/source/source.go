// Package source defines how metric backends hand series to consumers.
//
// A backend either streams every series of a metric, or — when it can
// aggregate server-side and streaming would be unsafe — delivers one summary
// per metric. Consumers implement Sink and do not care which backend ran.
package source

import "context"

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
	// Warnings are non-fatal problems worth showing to the user.
	Warnings []string
}

// Source produces series from one backend.
type Source interface {
	// Stream delivers everything the source selects to sink and returns once
	// the stream is complete, the context ends, or the sink fails.
	Stream(ctx context.Context, sink Sink) (Stats, error)
}
