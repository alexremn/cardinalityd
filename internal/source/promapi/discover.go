package promapi

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"

	"github.com/alexremn/cardinalityd/internal/source"
)

// maxNameList is the most metric names listed, and analysed, on a backend
// that cannot rank them.
const maxNameList = 10000

// summariser builds one metric's summary server-side.
type summariser func(ctx context.Context, w window, t target) (*source.MetricSummary, []string, error)

// plan is what discovery decided: what is known so far, the metrics, and
// how to analyse them.
type plan struct {
	stats   source.Stats
	targets []target
	// summarise is nil when each metric's series are streamed.
	summarise summariser
}

type buildInfo struct {
	Version     string `json:"version"`
	Application string `json:"application"`
}

// discover sends the build info and TSDB status calls, then whatever their
// answers call for, and picks the metrics.
func (s *Source) discover(ctx context.Context, w window) (plan, error) {
	info := s.buildInfo(ctx)
	st, err := s.fetchTSDBStatus(ctx)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return plan{}, ctxErr
	}
	// What build info said is kept whichever way discovery goes.
	stats := source.Stats{BackendVersion: info.Version}
	var unreachable transportError
	switch {
	case errors.As(err, &unreachable):
		// Neither naming metrics nor any per-metric call can help.
		return plan{stats: stats}, fmt.Errorf("cannot reach the backend: %w", boundedError(unreachable))
	case info.Application == mimirApplication:
		// Mimir has no TSDB status; its cardinality API ranks instead.
		return s.discoverMimir(ctx, w, info.Version)
	case err == nil:
		return s.rankByTSDB(&st, info.Version), nil
	case errors.Is(err, errNoTenant), errors.Is(err, errThanosReceive):
		return plan{stats: stats}, boundedError{err}
	case isNotFound(err):
		return s.withoutRanking(ctx, w, stats, "the backend has no TSDB status, so it cannot rank metrics by size", err)
	case len(s.opts.Metrics) == 0:
		return plan{stats: stats}, fmt.Errorf("TSDB status unavailable, so the metrics must be named explicitly: %w", boundedError{err})
	}
	return s.namedOnly(stats, "TSDB status unavailable", err), nil
}

// buildInfo returns what the backend reports about itself, or nothing when
// the call fails: a failure is not worth a warning, the answer only names
// the backend.
func (s *Source) buildInfo(ctx context.Context) buildInfo {
	info, err := getJSON[buildInfo](ctx, s.client, s.client.endpoint(nil, "api", "v1", "status", "buildinfo"), bodyLimit(0))
	if err != nil {
		return buildInfo{}
	}
	return buildInfo{Version: sanitize(info.Version), Application: info.Application}
}

// rankByTSDB picks the metrics from a TSDB status.
func (s *Source) rankByTSDB(st *tsdbStatus, version string) plan {
	var p plan
	p.stats.Backend, p.stats.TotalSeries = detect(st, version)
	switch p.stats.Backend {
	case BackendPrometheus, BackendThanos:
		p.stats.BackendVersion = version
	case BackendVictoriaMetrics:
		// Its build info reports a fake Prometheus version.
		p.summarise = s.summarise
	}
	if len(s.opts.Metrics) == 0 && (s.opts.Limit == 0 || s.opts.Limit > maxTSDBLimit) &&
		len(st.SeriesCountByMetricName) >= maxTSDBLimit {
		p.stats.Warnings = append(p.stats.Warnings, fmt.Sprintf(
			"the backend lists at least %d metric names; only the %d with the most series were analysed",
			maxTSDBLimit, maxTSDBLimit))
	}
	var tooLong int
	p.targets, tooLong = selectTargets(&s.opts, st.SeriesCountByMetricName, tsdbLimit(&s.opts))
	selectionWarnings(&p.stats, p.targets, tooLong)
	return p
}

// withoutRanking handles a backend that offers no bounded way to rank
// metrics by size. reason says why, cause is the failed call. Named metrics
// are analysed with the series strategy, and a limit of 0 analyses every
// listed name; any other limit is refused rather than quietly turned into
// a scan of every metric.
func (s *Source) withoutRanking(ctx context.Context, w window, stats source.Stats, reason string, cause error) (plan, error) {
	switch {
	case len(s.opts.Metrics) > 0:
		return s.namedOnly(stats, reason, cause), nil
	case s.opts.Limit == 0:
		return s.scanNames(ctx, w, stats)
	}
	return plan{stats: stats}, fmt.Errorf("%s (%w): name the metrics with --metric, or pass --limit 0 to analyse "+
		"every metric it lists (at most %d), at one series request per metric name", reason, boundedError{cause}, maxNameList)
}

// namedOnly analyses the named metrics with the series strategy, saying why
// their sizes were not known up front.
func (s *Source) namedOnly(stats source.Stats, reason string, cause error) plan {
	stats.Warnings = append(stats.Warnings,
		reason+", analysing the named metrics with the series API: "+boundedError{cause}.Error())
	targets, _ := selectTargets(&s.opts, nil, 0)
	return plan{stats: stats, targets: targets}
}

// scanNames selects every metric name the backend lists in the window, at
// most maxNameList of them, in name order. It asks for one name more than
// it keeps, so that a list of exactly maxNameList names is known to be
// whole.
func (s *Source) scanNames(ctx context.Context, w window, stats source.Stats) (plan, error) {
	q := url.Values{
		"start":            {w.start},
		"end":              {w.end},
		"limit":            {strconv.Itoa(maxNameList + 1)},
		"partial_response": {"false"},
	}
	r, err := getResponse[[]string](ctx, s.client, s.client.endpoint(q, "api", "v1", "label", "__name__", "values"),
		bodyLimit(maxNameList+1))
	if err != nil {
		return plan{stats: stats}, fmt.Errorf("metric names: %w", boundedError{err})
	}
	for _, warning := range keptWarnings(r.Warnings) {
		stats.Warnings = append(stats.Warnings, "metric names: "+warning)
	}
	tooLong := 0
	names := slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(r.Data))), func(n string) bool {
		if len(n) > source.MaxNameBytes {
			tooLong++
			return true
		}
		return n == ""
	})
	if len(r.Data) > maxNameList || cutBy(r.Warnings, len(r.Data)) {
		// Which names a backend returns when it cuts its list is its own
		// choice: Prometheus keeps the first by name, others need not.
		names = names[:min(len(names), maxNameList)]
		stats.Warnings = append(stats.Warnings, fmt.Sprintf(
			"only %d of the metric names the backend lists were analysed, a subset not chosen by size", len(names)))
	}
	targets := make([]target, len(names))
	for i, n := range names {
		targets[i] = target{name: n}
	}
	selectionWarnings(&stats, targets, tooLong)
	return plan{stats: stats, targets: targets}, nil
}
