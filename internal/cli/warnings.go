package cli

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/alexremn/cardinalityd/internal/analyze"
	"github.com/alexremn/cardinalityd/internal/attribution"
	"github.com/alexremn/cardinalityd/internal/config"
	"github.com/alexremn/cardinalityd/internal/output"
	"github.com/alexremn/cardinalityd/internal/source"
	"github.com/alexremn/cardinalityd/internal/source/promapi"
)

// Flags that only mean something in some runs. Giving one where it does
// nothing is reported, so a run never looks more bounded or more
// authenticated than it was.
var (
	apiOnlyFlags    = []string{"concurrency", "max-series-per-metric", "lookback"}
	seriesOnlyFlags = []string{"max-series-per-metric", "lookback"}
	httpOnlyFlags   = []string{
		"timeout", "bearer-token-file", "basic-auth-user", "basic-auth-password-file",
		"header", "tls-ca-file", "tls-insecure-skip-verify",
	}
)

// runFacts is what the warnings are derived from.
type runFacts struct {
	// explicit holds the flags given on the command line. Values from a
	// config file do not count: one file may serve different kinds of runs.
	explicit map[string]bool
	target   string
	settings config.HTTP
	rules    *attribution.Rules
	stats    source.Stats
	snapshot analyze.Snapshot
	missing  []string
}

// warnings lists everything about the run that makes the report less than
// it appears to be.
func (o *options) warnings(f runFacts) []string {
	var out []string
	for _, metric := range f.missing {
		out = append(out, fmt.Sprintf("metric %q was not found at the source", metric))
	}
	out = append(out, ownershipWarnings(f.rules, f.snapshot)...)
	if warning := plaintextCredentialWarning(f.target, f.settings); warning != "" {
		out = append(out, warning)
	}
	return append(out, o.ineffectiveFlags(f)...)
}

// missingMetrics returns the requested metrics the analysis did not see.
func missingMetrics(requested []string, snapshot analyze.Snapshot) []string {
	var missing []string
	for _, metric := range requested {
		found := slices.ContainsFunc(snapshot.Metrics, func(m analyze.MetricStats) bool { return m.Name == metric })
		if !found && !slices.Contains(missing, metric) {
			missing = append(missing, metric)
		}
	}
	return missing
}

// notFoundError is returned when nothing that was asked for exists: an empty
// report would look like a clean one.
func notFoundError(missing []string) error {
	if len(missing) == 1 {
		return fmt.Errorf("metric %q was not found at the source", missing[0])
	}
	quoted := make([]string, len(missing))
	for i, metric := range missing {
		quoted[i] = strconv.Quote(metric)
	}
	return fmt.Errorf("none of the requested metrics were found at the source: %s", strings.Join(quoted, ", "))
}

func (o *options) ineffectiveFlags(f runFacts) []string {
	var out []string
	warn := func(flags []string, reason string) {
		for _, name := range flags {
			if f.explicit[name] {
				out = append(out, fmt.Sprintf("--%s has no effect %s", name, reason))
			}
		}
	}
	switch {
	case o.source == sourceScrape:
		warn(apiOnlyFlags, "with --source "+sourceScrape)
		if !isURL(f.target) {
			warn(httpOnlyFlags, "on a file or stdin target")
		}
	case f.stats.Backend == promapi.BackendVictoriaMetrics:
		warn(seriesOnlyFlags, "on VictoriaMetrics, which aggregates server-side over the current day")
	}
	if len(o.metrics) > 0 {
		warn([]string{flagLimit}, "together with --metric")
	}
	return out
}

// ownershipWarnings explains where ownership rules did not, or could not,
// apply as written.
func ownershipWarnings(rules *attribution.Rules, snapshot analyze.Snapshot) []string {
	if rules == nil {
		return nil
	}
	var out []string
	var summarized, partial uint64
	labels := map[string]struct{}{metricNameLabel: {}}
	for i := range snapshot.Metrics {
		m := &snapshot.Metrics[i]
		switch {
		case m.Summarized:
			summarized++
		case !m.Complete:
			partial++
		}
		for j := range m.Labels {
			labels[m.Labels[j].Name] = struct{}{}
		}
	}
	if summarized > 0 {
		out = append(out, fmt.Sprintf(
			"ownership rules were not applied to %s: this backend aggregates server-side and does not expose their series",
			output.Plural(summarized, "metric")))
	}
	if partial > 0 {
		out = append(out, fmt.Sprintf(
			"ownership covers only the series that were fetched for %s, so owner shares do not add up to 100%%",
			output.Plural(partial, "incomplete metric")))
	}
	// A rule on a label that no metric has can never match: usually a typo.
	for _, key := range rules.Keys() {
		if _, seen := labels[key]; !seen {
			out = append(out, fmt.Sprintf("ownership rules refer to label %q, which none of the analysed metrics has", key))
		}
	}
	return out
}
