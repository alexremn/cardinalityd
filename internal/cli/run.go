package cli

import (
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/spf13/cobra"

	"github.com/alexremn/cardinalityd/internal/analyze"
	"github.com/alexremn/cardinalityd/internal/attribution"
	"github.com/alexremn/cardinalityd/internal/buildinfo"
	"github.com/alexremn/cardinalityd/internal/config"
	"github.com/alexremn/cardinalityd/internal/heuristics"
	"github.com/alexremn/cardinalityd/internal/pricing"
	"github.com/alexremn/cardinalityd/internal/report"
	"github.com/alexremn/cardinalityd/internal/source"
	"github.com/alexremn/cardinalityd/internal/source/promapi"
	"github.com/alexremn/cardinalityd/internal/source/scrape"
)

// metricNameLabel is the label under which ownership rules see the metric name.
const metricNameLabel = "__name__"

// run executes the whole pipeline: source, analysis, report.
func (o *options) run(cmd *cobra.Command, streams IO) (report.Report, error) {
	if err := config.ApplyFile(o.configFile, cmd.Flags()); err != nil {
		return report.Report{}, usageError{err: err}
	}
	o.limitSet = cmd.Flags().Changed(flagLimit)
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

	analyzer := analyze.New(analyze.Options{
		ExactLimit: o.exactLimit,
		TopK:       o.topK,
		Owner:      ownerFunc(rules),
	})
	var sink source.Sink = analyzer
	if o.source == sourceScrape && len(o.metrics) > 0 {
		sink = newMetricFilter(analyzer, o.metrics)
	}
	stats, err := src.Stream(cmd.Context(), sink)
	if err != nil {
		return report.Report{}, fmt.Errorf("%s %s: %w", o.source, displayTarget(target), err)
	}
	snapshot := analyzer.Snapshot()
	warnings := ownershipWarnings(rules, snapshot)
	if warning := plaintextCredentialWarning(target, settings); warning != "" {
		warnings = append(warnings, warning)
	}

	return report.Build(report.Input{
		ToolVersion:    buildinfo.Version,
		Now:            streams.Now(),
		SourceType:     o.source,
		Target:         displayTarget(target),
		Stats:          stats,
		Snapshot:       snapshot,
		Limit:          o.reportLimit(),
		Estimator:      provider,
		Currency:       catalog.Currency(),
		PricingVersion: catalog.Version(),
		PricingUpdated: catalog.Updated(),
		Heuristics: heuristics.Options{
			MinConfidence: o.minConfidence,
			IgnoreLabels:  o.ignoreLabels,
		},
		Warnings: warnings,
	}), nil
}

func (o *options) newSource(target string, client *http.Client, streams IO) (source.Source, error) {
	userAgent := userAgentPrefix + buildinfo.Version
	if o.source == sourceScrape {
		return scrape.New(scrape.Options{
			Target:     target,
			HTTPClient: client,
			Stdin:      streams.Stdin,
			UserAgent:  userAgent,
		})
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

// ownershipWarnings explains why rules could not be applied to metrics the
// backend aggregated itself: their per-series labels were never seen.
func ownershipWarnings(rules *attribution.Rules, snapshot analyze.Snapshot) []string {
	if rules == nil {
		return nil
	}
	summarized := 0
	for i := range snapshot.Metrics {
		if snapshot.Metrics[i].Summarized {
			summarized++
		}
	}
	if summarized == 0 {
		return nil
	}
	return []string{fmt.Sprintf(
		"ownership rules were not applied to %d metrics: this backend aggregates server-side and does not expose their series",
		summarized)}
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
