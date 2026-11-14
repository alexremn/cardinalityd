// Package promapi analyses a running Prometheus-compatible backend through its
// HTTP API without ever sending it an unbounded query.
//
// Every request carries a metric-name equality matcher, a time window or a
// server-side limit, and at most Options.Concurrency requests are in flight.
// Plain Prometheus streams each metric's series; VictoriaMetrics, which
// refuses large series queries, is analysed with its TSDB status
// aggregation. The backend is detected, never assumed.
package promapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alexremn/cardinalityd/internal/source"
)

// Defaults for zero Options values.
const (
	DefaultConcurrency        = 4
	DefaultMaxSeriesPerMetric = 1_000_000
	DefaultLookback           = 5 * time.Minute
	DefaultTopK               = 10
	DefaultSampleSize         = 256
)

// Backend names reported in source.Stats.Backend.
const (
	BackendPrometheus      = "prometheus"
	BackendVictoriaMetrics = "victoriametrics"
)

const (
	defaultTimeout   = 2 * time.Minute
	defaultUserAgent = "cardinalityd"
)

// Options configures a Source. Zero values mean the defaults.
type Options struct {
	// BaseURL is the API root, e.g. http://prometheus:9090 or
	// https://vm.example/select/0/prometheus. "/api/v1/..." is appended.
	BaseURL string
	// HTTPClient performs all requests. nil means a client with a 2m timeout.
	HTTPClient *http.Client
	// Concurrency is the maximum number of in-flight requests.
	Concurrency int
	// Limit selects the N metrics with the most series. 0 means every metric
	// the backend lists, at most 10,000. Ignored when Metrics is set.
	Limit int
	// Metrics names the metrics to analyse explicitly.
	Metrics []string
	// MaxSeriesPerMetric caps how many series are streamed for one metric.
	MaxSeriesPerMetric int
	// Lookback is the time window [now-Lookback, now] for series queries.
	Lookback time.Duration
	// TopK is the number of top values requested per label from backends
	// that aggregate server-side.
	TopK int
	// SampleSize is the number of extra label values sampled per label from
	// backends that aggregate server-side.
	SampleSize int
	// UserAgent sent with every request. Empty means "cardinalityd".
	UserAgent string
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// Source reads series or summaries from a Prometheus HTTP API. It implements
// source.Source.
type Source struct {
	opts   Options
	client *client
}

// New validates opts and returns a Source. It performs no I/O.
func New(opts Options) (*Source, error) {
	base, err := parseBaseURL(opts.BaseURL)
	if err != nil {
		return nil, err
	}
	if err := checkNonNegative(&opts); err != nil {
		return nil, err
	}
	metrics, err := dedupe(opts.Metrics)
	if err != nil {
		return nil, err
	}
	o := opts
	o.Metrics = metrics
	applyDefaults(&o)
	return &Source{opts: o, client: &client{http: noRedirects(o.HTTPClient), base: base, userAgent: o.UserAgent}}, nil
}

// parseBaseURL accepts an absolute http(s) URL without query or fragment.
// Errors never echo the URL, which may carry credentials.
func parseBaseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("promapi: invalid base URL: %w", err)
	}
	switch {
	case u.Scheme != "http" && u.Scheme != "https":
		return nil, fmt.Errorf("promapi: base URL scheme must be http or https, got %q", u.Scheme)
	case u.Host == "":
		return nil, errors.New("promapi: base URL has no host")
	case strings.Contains(raw, "?"):
		return nil, errors.New("promapi: base URL must not have a query")
	case strings.Contains(raw, "#"):
		return nil, errors.New("promapi: base URL must not have a fragment")
	}
	return u, nil
}

func checkNonNegative(o *Options) error {
	for _, f := range []struct {
		name  string
		value int64
	}{
		{"Concurrency", int64(o.Concurrency)},
		{"Limit", int64(o.Limit)},
		{"MaxSeriesPerMetric", int64(o.MaxSeriesPerMetric)},
		{"Lookback", int64(o.Lookback)},
		{"TopK", int64(o.TopK)},
		{"SampleSize", int64(o.SampleSize)},
	} {
		if f.value < 0 {
			return fmt.Errorf("promapi: %s must not be negative, got %d", f.name, f.value)
		}
	}
	return nil
}

// dedupe copies the metric names, dropping repeats and keeping order.
func dedupe(metrics []string) ([]string, error) {
	if len(metrics) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(metrics))
	out := make([]string, 0, len(metrics))
	for i, m := range metrics {
		if m == "" {
			return nil, fmt.Errorf("promapi: metric %d is empty", i)
		}
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out, nil
}

func applyDefaults(o *Options) {
	if o.HTTPClient == nil {
		o.HTTPClient = &http.Client{Timeout: defaultTimeout}
	}
	if o.Concurrency == 0 {
		o.Concurrency = DefaultConcurrency
	}
	if o.MaxSeriesPerMetric == 0 {
		o.MaxSeriesPerMetric = DefaultMaxSeriesPerMetric
	}
	if o.Lookback == 0 {
		o.Lookback = DefaultLookback
	}
	if o.TopK == 0 {
		o.TopK = DefaultTopK
	}
	if o.SampleSize == 0 {
		o.SampleSize = DefaultSampleSize
	}
	if o.UserAgent == "" {
		o.UserAgent = defaultUserAgent
	}
	if o.Now == nil {
		o.Now = time.Now
	}
}

// window is the time range of every windowed query in one Stream.
type window struct{ start, end string }

// Stream detects the backend, selects the metrics and delivers their series
// or summaries to sink, calling it only from the calling goroutine.
func (s *Source) Stream(ctx context.Context, sink source.Sink) (source.Stats, error) {
	stats, targets, err := s.discover(ctx)
	if err != nil || len(targets) == 0 {
		return stats, err
	}
	// Sent before the workers start, so it never adds to their requests.
	stats.MetricTypes = s.metricTypes(ctx, targets)
	now := s.opts.Now()
	w := window{start: unixSeconds(now.Add(-s.opts.Lookback)), end: unixSeconds(now)}
	work := s.seriesStrategy(w)
	if stats.Backend == BackendVictoriaMetrics {
		work = s.summaryStrategy(w)
	}
	err = runPool(ctx, s.opts.Concurrency, targets, work, sink, &stats)
	slices.Sort(stats.Warnings)
	return stats, err
}

// discover sends the build info and TSDB status calls and picks the metrics.
func (s *Source) discover(ctx context.Context) (source.Stats, []target, error) {
	version := s.buildVersion(ctx)
	st, err := s.fetchTSDBStatus(ctx)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return source.Stats{}, nil, ctxErr
		}
		if len(s.opts.Metrics) == 0 {
			return source.Stats{}, nil, fmt.Errorf(
				"backend does not expose TSDB status, so the metrics must be named explicitly: %w", boundedError{err})
		}
		stats := source.Stats{Warnings: []string{
			"TSDB status unavailable, analysing the named metrics with the series API: " + boundedError{err}.Error(),
		}}
		return stats, selectTargets(&s.opts, nil), nil
	}
	var stats source.Stats
	stats.Backend, stats.TotalSeries = detect(&st)
	if stats.Backend == BackendPrometheus {
		// VictoriaMetrics reports a fake Prometheus version.
		stats.BackendVersion = version
	}
	if len(s.opts.Metrics) == 0 && (s.opts.Limit == 0 || s.opts.Limit > maxTSDBLimit) &&
		len(st.SeriesCountByMetricName) >= maxTSDBLimit {
		stats.Warnings = append(stats.Warnings, fmt.Sprintf(
			"the backend lists at least %d metric names; only the %d with the most series were analysed",
			maxTSDBLimit, maxTSDBLimit))
	}
	return stats, selectTargets(&s.opts, st.SeriesCountByMetricName), nil
}

// buildVersion returns the version the backend reports, or "" when the call
// fails: it is informational, so its failure is not worth a warning.
func (s *Source) buildVersion(ctx context.Context) string {
	info, err := getJSON[buildInfo](ctx, s.client, s.client.endpoint(nil, "api", "v1", "status", "buildinfo"))
	if err != nil {
		return ""
	}
	return sanitize(info.Version)
}

// seriesStrategy streams each metric's series in batches.
func (s *Source) seriesStrategy(w window) strategy {
	return func(ctx context.Context, t target, send func(event) bool) event {
		batch := make([]source.Series, 0, batchSize)
		sent, batchBytes := 0, 0
		res, err := s.fetchSeries(ctx, w, t.name, func(ser source.Series) error {
			batch = append(batch, ser)
			for _, l := range ser.Labels {
				batchBytes += len(l.Name) + len(l.Value)
			}
			if len(batch) < batchSize && batchBytes < maxBatchBytes {
				return nil
			}
			if !send(event{series: batch}) {
				return ctx.Err()
			}
			sent += len(batch)
			batch, batchBytes = make([]source.Series, 0, batchSize), 0
			return nil
		})
		ev := event{series: batch, warnings: res.warnings, err: err}
		delivered := sent + len(batch)
		switch {
		case err != nil:
			// A failed metric stays visible, as truncated, when something of
			// it is known: series delivered or a listed count.
			if delivered > 0 || t.reported > 0 {
				ev.end = &source.MetricEnd{Metric: t.name, Truncated: true, Reported: t.reported}
			}
		case delivered == 0 && !res.truncated && t.reported > 0:
			// Not recorded: a complete metric of zero series would be wrong.
			ev.warnings = append(ev.warnings, fmt.Sprintf("the backend lists %d series, but none were active in the last %s",
				t.reported, formatLookback(s.opts.Lookback)))
		default:
			ev.end = &source.MetricEnd{Metric: t.name, Truncated: res.truncated, Reported: t.reported}
		}
		return ev
	}
}

// summaryStrategy delivers one server-side summary per metric. A failed
// metric with a listed count ends as truncated, so it keeps its place in the
// ranking instead of vanishing.
func (s *Source) summaryStrategy(w window) strategy {
	return func(ctx context.Context, t target, _ func(event) bool) event {
		sum, warnings, err := s.summarise(ctx, w, t)
		ev := event{summary: sum, warnings: warnings, err: err}
		if err != nil && t.reported > 0 {
			ev.end = &source.MetricEnd{Metric: t.name, Truncated: true, Reported: t.reported}
		}
		return ev
	}
}

// formatLookback prints a duration without trailing zero units: 5m, not 5m0s.
func formatLookback(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

func unixSeconds(t time.Time) string { return strconv.FormatInt(t.Unix(), 10) }
