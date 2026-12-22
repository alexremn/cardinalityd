package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"runtime/debug"
	"slices"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/alexremn/cardinalityd/internal/analyze"
	"github.com/alexremn/cardinalityd/internal/attribution"
	"github.com/alexremn/cardinalityd/internal/buildinfo"
	"github.com/alexremn/cardinalityd/internal/config"
	"github.com/alexremn/cardinalityd/internal/heuristics"
	"github.com/alexremn/cardinalityd/internal/pricing"
	"github.com/alexremn/cardinalityd/internal/report"
	"github.com/alexremn/cardinalityd/internal/source"
	"github.com/alexremn/cardinalityd/internal/source/otlp"
	"github.com/alexremn/cardinalityd/internal/source/promapi"
	"github.com/alexremn/cardinalityd/internal/source/scrape"
)

// metricNameLabel is the label under which ownership rules see the metric name.
const metricNameLabel = "__name__"

// otherCommandsFlags lists the flags another command takes and flags lacks,
// whose keys a config file shared between commands may carry.
func otherCommandsFlags(flags *pflag.FlagSet) []string {
	all := pflag.NewFlagSet("all", pflag.ContinueOnError)
	(&options{}).register(all, true)
	var out []string
	all.VisitAll(func(f *pflag.Flag) {
		if flags.Lookup(f.Name) == nil {
			out = append(out, f.Name)
		}
	})
	return out
}

// run executes the whole pipeline: source, analysis, report.
func (o *options) run(cmd *cobra.Command, streams IO) (report.Report, error) {
	flags := cmd.Flags()
	explicit := map[string]bool{}
	flags.Visit(func(f *pflag.Flag) { explicit[f.Name] = true })
	if err := config.ApplyFile(o.configFile, flags, otherCommandsFlags(flags)...); err != nil {
		if errors.As(err, new(config.UnreadableError)) {
			return report.Report{}, err
		}
		return report.Report{}, usageError{err: err}
	}
	o.limitSet = flags.Changed(flagLimit)
	if err := o.validate(); err != nil {
		return report.Report{}, err
	}

	catalog, err := o.loadCatalog()
	if err != nil {
		return report.Report{}, err
	}
	provider, err := catalog.Provider(o.pricing)
	if err != nil {
		return report.Report{}, usageError{err: err}
	}
	rules, err := o.loadRules()
	if err != nil {
		return report.Report{}, err
	}
	target, settings, err := o.httpSettings(streams.Getenv)
	if err != nil {
		return report.Report{}, err
	}
	client, err := config.NewHTTPClient(settings)
	if err != nil {
		return report.Report{}, err
	}
	src, err := o.newSource(target, client, streams)
	if err != nil {
		return report.Report{}, usagef("--target %q: %w", displayTarget(target), err)
	}

	stats, snapshot, err := o.analyze(cmd.Context(), src, rules)
	if err != nil {
		return report.Report{}, fmt.Errorf("%s %s: %w", o.source, displayTarget(target), err)
	}
	// Nothing that was asked for exists: an empty report would pass for a
	// clean one.
	missing := missingMetrics(o.metrics, snapshot)
	// missingMetrics lists each name once, however often it was given.
	if len(missing) > 0 && len(missing) == len(slices.Compact(slices.Sorted(slices.Values(o.metrics)))) {
		return report.Report{}, nothingAnalyzedError(missing, stats)
	}

	return report.Build(report.Input{
		ToolVersion:    buildinfo.Version,
		Now:            streams.Now(),
		SourceType:     o.source,
		Target:         displayTarget(target),
		Stats:          stats,
		Snapshot:       snapshot,
		Estimator:      provider,
		Currency:       catalog.Currency(),
		PricingVersion: catalog.Version(),
		PricingUpdated: catalog.Updated(),
		Heuristics: heuristics.Options{
			MinConfidence: o.minConfidence,
			IgnoreLabels:  o.heuristicIgnore(stats.ResourceLabels),
		},
		NoRelabel: o.source == sourceOTLP,
		Warnings: o.warnings(runFacts{
			explicit: explicit,
			target:   target,
			settings: settings,
			rules:    rules,
			stats:    stats,
			snapshot: snapshot,
			missing:  missing,
		}),
	}), nil
}

// analyze streams the source into an analyzer within the run's time and
// memory limits.
func (o *options) analyze(ctx context.Context, src source.Source, rules *attribution.Rules) (source.Stats, analyze.Snapshot, error) {
	if o.maxDuration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, o.maxDuration)
		defer cancel()
	}
	limit := uint64(o.memoryLimitMiB) << 20 //nolint:gosec // G115: validated as non-negative
	softenHeapGrowth(limit)
	analyzer := analyze.New(analyze.Options{
		ExactLimit:  o.exactLimit,
		TopK:        o.topK,
		Owner:       ownerFunc(rules),
		MemoryLimit: o.analysisMemory(),
	})
	var sink source.Sink = analyzer
	// The API selects metrics server-side; the other sources read everything.
	if o.source != sourcePromAPI && len(o.metrics) > 0 {
		sink = newMetricFilter(analyzer, o.metrics)
	}
	stats, err := src.Stream(ctx, sink)
	switch {
	case errors.Is(err, analyze.ErrMemoryLimit):
		return stats, analyze.Snapshot{}, fmt.Errorf(
			"%w; narrow the run with --metric or --limit, lower --exact-limit, or raise --memory-limit", err)
	case errors.Is(err, otlp.ErrSeriesLimit):
		// --metric does not help: the series are counted before it selects.
		return stats, analyze.Snapshot{}, fmt.Errorf(
			"%w; raise --memory-limit, half of which holds the distinct series at %d bytes each, or narrow the input, "+
				"for example with fewer exports or a filter processor in the Collector", err, otlp.BytesPerSeries)
	case err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
		return stats, analyze.Snapshot{}, fmt.Errorf("stopped after --max-duration %s: %w", o.maxDuration, err)
	case err != nil:
		return stats, analyze.Snapshot{}, err
	}
	return stats, analyzer.Snapshot(), nil
}

func (o *options) newSource(target string, client *http.Client, streams IO) (source.Source, error) {
	userAgent := userAgentPrefix + buildinfo.Version
	switch o.source {
	case sourceScrape:
		return scrape.New(scrape.Options{
			Target:     target,
			HTTPClient: client,
			Stdin:      streams.Stdin,
			UserAgent:  userAgent,
		})
	case sourceOTLP:
		return otlp.New(otlp.Options{Target: target, Stdin: streams.Stdin, MaxSeries: o.otlpMaxSeries()})
	}
	return promapi.New(promapi.Options{
		BaseURL:            target,
		HTTPClient:         client,
		Concurrency:        o.concurrency,
		Limit:              o.limit,
		Metrics:            o.metrics,
		MaxSeriesPerMetric: o.maxSeriesPerMetric,
		Lookback:           o.lookback,
		TopK:               o.topK,
		UserAgent:          userAgent,
		Now:                streams.Now,
	})
}

func (o *options) loadCatalog() (*pricing.Catalog, error) {
	if o.pricesFile == "" {
		return pricing.Default()
	}
	catalog, err := loadFile(o.pricesFile, pricing.Load)
	if err != nil {
		return nil, fmt.Errorf("--prices: %w", err)
	}
	return catalog, nil
}

func (o *options) loadRules() (*attribution.Rules, error) {
	if o.teamsFile == "" {
		return nil, nil
	}
	rules, err := loadFile(o.teamsFile, attribution.Load)
	if err != nil {
		return nil, fmt.Errorf("--teams: %w", err)
	}
	return rules, nil
}

func loadFile[T any](path string, load func(io.Reader) (T, error)) (T, error) {
	var zero T
	f, err := os.Open(path)
	if err != nil {
		return zero, err
	}
	defer f.Close()
	v, err := load(f)
	if err != nil {
		return zero, fmt.Errorf("%s: %w", path, err)
	}
	return v, nil
}

// softenHeapGrowth tells the Go runtime where the process should stay. The
// analyzer's limit bounds what it retains; without this the collector lets
// the heap grow to about twice that before it reclaims anything. A limit the
// user set through GOMEMLIMIT is left alone.
func softenHeapGrowth(analyzerLimit uint64) {
	const headroom = 192 << 20
	if analyzerLimit == 0 || debug.SetMemoryLimit(-1) != math.MaxInt64 {
		return
	}
	debug.SetMemoryLimit(int64(analyzerLimit + analyzerLimit/2 + headroom)) //nolint:gosec // G115: far below the int64 range
}

// ownerFunc adapts ownership rules to the analyzer's per-series hook. It
// returns nil without rules, which turns attribution off.
func ownerFunc(rules *attribution.Rules) func(source.Series) string {
	if rules == nil {
		return nil
	}
	// One lookup closure is reused for every series: allocating one per
	// series would dominate a multi-million-series run.
	var current source.Series
	lookup := func(key string) string {
		if key == metricNameLabel {
			return current.Metric
		}
		for i := range current.Labels {
			if current.Labels[i].Name == key {
				return current.Labels[i].Value
			}
		}
		return ""
	}
	return func(s source.Series) string {
		current = s
		return rules.Owner(lookup)
	}
}

// metricFilter passes on only the series of the selected metrics.
type metricFilter struct {
	next source.Sink
	keep map[string]struct{}
}

func newMetricFilter(next source.Sink, metrics []string) *metricFilter {
	keep := make(map[string]struct{}, len(metrics))
	for _, m := range metrics {
		keep[m] = struct{}{}
	}
	return &metricFilter{next: next, keep: keep}
}

func (f *metricFilter) Series(s source.Series) error {
	if _, ok := f.keep[s.Metric]; !ok {
		return nil
	}
	return f.next.Series(s)
}

func (f *metricFilter) EndMetric(e source.MetricEnd) error { return f.next.EndMetric(e) }

func (f *metricFilter) Summary(m source.MetricSummary) error { return f.next.Summary(m) }
