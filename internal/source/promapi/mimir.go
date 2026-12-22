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

const (
	// mimirApplication is what Grafana Mimir's build info calls it.
	mimirApplication = "Grafana Mimir"
	// maxMimirLimit is the largest limit the cardinality API accepts by
	// default (per-tenant cardinality_analysis_max_results); above it, it
	// answers 400.
	maxMimirLimit = 500
	// maxLabelNamesPerRequest is the most label_names[] one label values
	// request of the cardinality API may carry by default (per-tenant
	// label_values_max_cardinality_label_names_per_request).
	maxLabelNamesPerRequest = 100
	// maxValuesPerRequest bounds the top values one label values request
	// asks for in all, and so the size of its answer.
	maxValuesPerRequest = 10000
	// mimirValueEntryBudget is what one value entry of a label values
	// answer may take: a value of up to 2,048 bytes, the longest Mimir
	// accepts by default (-validation.max-length-label-value, which also
	// bounds metric names), its JSON, and half as much again, rounded up.
	mimirValueEntryBudget = 4 << 10
	// mimirDisabled explains a tenant without the cardinality API.
	mimirDisabled = "Grafana Mimir ranks metrics by size only with its cardinality API, " +
		"which the per-tenant limit cardinality_analysis_enabled turns on"
)

// Responses of Grafana Mimir's cardinality API, which have no API envelope.
type (
	cardinalityNames struct {
		LabelNamesCount uint64 `json:"label_names_count"`
		Cardinality     []struct {
			LabelName string `json:"label_name"`
		} `json:"cardinality"`
	}
	cardinalityValues struct {
		SeriesCountTotal uint64             `json:"series_count_total"`
		Labels           []cardinalityLabel `json:"labels"`
	}
	cardinalityLabel struct {
		LabelName        string             `json:"label_name"`
		LabelValuesCount uint64             `json:"label_values_count"`
		SeriesCount      uint64             `json:"series_count"`
		Cardinality      []cardinalityValue `json:"cardinality"`
	}
	cardinalityValue struct {
		LabelValue  string `json:"label_value"`
		SeriesCount uint64 `json:"series_count"`
	}
)

// mimirLimit is the number of metric names asked for in the ranking call.
func mimirLimit(o *Options) int {
	switch {
	case len(o.Metrics) > 0:
		return detectOnlyLimit
	case o.Limit == 0 || o.Limit > maxMimirLimit:
		return maxMimirLimit
	default:
		return o.Limit
	}
}

// mimirLabelsPerRequest is how many label names one label values request
// carries when it asks for topN values of each.
func mimirLabelsPerRequest(topN int) int {
	return min(maxLabelNamesPerRequest, max(1, maxValuesPerRequest/max(topN, 1)))
}

// mimirTopN is the list length asked for per metric: as on VictoriaMetrics,
// but within what the cardinality API accepts.
func mimirTopN(topK int) int { return min(max(topK, minSummaryTopN), maxMimirLimit) }

// discoverMimir ranks the metrics with the cardinality API's series count
// per metric name. A tenant without the API cannot be ranked.
func (s *Source) discoverMimir(ctx context.Context, w window, version string) (plan, error) {
	stats := source.Stats{Backend: BackendMimir, BackendVersion: version}
	limit := mimirLimit(&s.opts)
	total, byName, err := s.cardinalityValues(ctx, "", []string{"__name__"}, limit)
	switch {
	case errors.Is(err, errCardinalityDisabled):
		return s.withoutRanking(ctx, w, stats, mimirDisabled, err)
	case isNotFound(err):
		return plan{stats: stats}, fmt.Errorf("%w (Grafana Mimir serves the Prometheus API under /prometheus "+
			"by default, -http.prometheus-http-prefix: check that the base URL includes it)", boundedError{err})
	case err != nil && (errors.Is(err, errNoTenant) || len(s.opts.Metrics) == 0):
		return plan{stats: stats}, boundedError{err}
	case err != nil:
		return s.namedOnly(stats, "Grafana Mimir's cardinality API failed", err), nil
	}
	stats.TotalSeries = total
	names := byName["__name__"]
	if len(s.opts.Metrics) == 0 && (s.opts.Limit == 0 || s.opts.Limit > maxMimirLimit) && names.LabelValuesCount > maxMimirLimit {
		stats.Warnings = append(stats.Warnings, fmt.Sprintf(
			"Grafana Mimir ranks at most %d metrics: the backend lists %d metric names, only the %d with the most series were analysed",
			maxMimirLimit, names.LabelValuesCount, maxMimirLimit))
	}
	counts := make([]nameCount, len(names.Cardinality))
	for i, v := range names.Cardinality {
		counts[i] = nameCount{Name: v.LabelValue, Value: v.SeriesCount}
	}
	targets, tooLong := selectTargets(&s.opts, counts, limit)
	selectionWarnings(&stats, targets, tooLong)
	return plan{stats: stats, targets: targets, summarise: s.summariseMimir}, nil
}

// summariseMimir builds a metric's summary from the cardinality API: its
// label names, then the series and top values per label, with the series
// count from the __name__ entry; series_count_total is the tenant's. It
// returns a nil summary for a metric without series.
func (s *Source) summariseMimir(ctx context.Context, w window, t target) (*source.MetricSummary, []string, error) {
	sel := metricSelector(t.name)
	topN := mimirTopN(s.opts.TopK)
	labels, warnings, err := s.cardinalityLabelNames(ctx, sel, topN)
	if err != nil {
		return nil, nil, err
	}
	// Its only warning is about labels beyond the list.
	partial := len(warnings) > 0
	_, byName, err := s.cardinalityValues(ctx, sel, append([]string{"__name__"}, labels...), topN)
	if err != nil {
		return nil, warnings, err
	}
	series := byName["__name__"].SeriesCount
	if series == 0 {
		if t.reported == 0 {
			return nil, warnings, nil
		}
		return nil, append(warnings, fmt.Sprintf(
			"the backend lists %d series, but its cardinality API for this metric reports none", t.reported)), nil
	}
	sum := &source.MetricSummary{Metric: t.name, Series: series, Labels: make([]source.LabelSummary, 0, len(labels))}
	for _, name := range labels {
		lv, found := byName[name]
		if !found {
			// The API silently leaves out a label it does not find.
			warnings = append(warnings, fmt.Sprintf(
				"label %q is missing from one of the backend's label lists; it was not analysed", clip(name, maxServerText)))
			partial = true
			continue
		}
		l := source.LabelSummary{Name: name, Series: lv.SeriesCount, Distinct: lv.LabelValuesCount, Top: cardinalityTop(lv.Cardinality, topN)}
		if l.Distinct > uint64(len(l.Top)) {
			warnings = append(warnings, s.sampleValues(ctx, w, sel, &l)...)
		}
		sum.Labels = append(sum.Labels, l)
	}
	sum.Partial = partial
	return sum, warnings, nil
}

// cardinalityLabelNames lists a metric's label names, at most topN of them
// in the backend's order (most values first), then sorted, without "" and
// __name__. The list includes __name__, so one more is asked for.
func (s *Source) cardinalityLabelNames(ctx context.Context, sel string, topN int) (names, warnings []string, err error) {
	limit := min(topN+1, maxMimirLimit)
	q := url.Values{"selector": {sel}, "limit": {strconv.Itoa(limit)}, "count_method": {"active"}}
	resp, err := getObject[cardinalityNames](ctx, s.client,
		s.client.endpoint(q, "api", "v1", "cardinality", "label_names"), bodyLimit(limit))
	if err != nil {
		return nil, nil, err
	}
	listed := resp.Cardinality[:min(len(resp.Cardinality), limit)]
	cut := resp.LabelNamesCount > uint64(len(listed))
	names = make([]string, 0, min(len(listed), topN))
	for _, c := range listed {
		switch {
		case c.LabelName == "" || c.LabelName == "__name__":
		case len(names) == topN:
			cut = true
		default:
			names = append(names, c.LabelName)
		}
	}
	if cut {
		warnings = append(warnings, fmt.Sprintf("at least %d labels; only those the backend listed were analysed", topN))
	}
	slices.Sort(names)
	return slices.Compact(names), warnings, nil
}

// cardinalityValues asks for the value counts of the named labels, at most
// mimirLabelsPerRequest(limit) names per request, scoped to sel unless it
// is empty. It returns the tenant's series total and, per requested label the
// backend answered for, its first entry.
func (s *Source) cardinalityValues(ctx context.Context, sel string, names []string, limit int) (
	total uint64, byName map[string]cardinalityLabel, err error,
) {
	byName = make(map[string]cardinalityLabel, len(names))
	requested := make(map[string]bool, len(names))
	for _, n := range names {
		requested[n] = true
	}
	for chunk := range slices.Chunk(names, mimirLabelsPerRequest(limit)) {
		q := url.Values{"label_names[]": chunk, "limit": {strconv.Itoa(limit)}, "count_method": {"active"}}
		if sel != "" {
			q.Set("selector", sel)
		}
		// Each label: its own entry and at most limit values.
		readLimit := bodyLimit(len(chunk)) + int64(len(chunk)*limit)*mimirValueEntryBudget
		resp, err := getObject[cardinalityValues](ctx, s.client,
			s.client.endpoint(q, "api", "v1", "cardinality", "label_values"), readLimit)
		if err != nil {
			return 0, nil, err
		}
		total = resp.SeriesCountTotal
		for _, l := range resp.Labels {
			if _, seen := byName[l.LabelName]; !seen && requested[l.LabelName] {
				byName[l.LabelName] = l
			}
		}
	}
	return total, byName, nil
}

// cardinalityTop turns a label's top list into Top: at most topN entries,
// empty and repeated values dropped, sorted by series desc, then value.
func cardinalityTop(list []cardinalityValue, topN int) []source.ValueCount {
	top := make([]source.ValueCount, 0, min(len(list), topN))
	seen := make(map[string]bool, cap(top))
	for _, v := range list[:min(len(list), topN)] {
		if v.LabelValue == "" || seen[v.LabelValue] {
			continue
		}
		seen[v.LabelValue] = true
		top = append(top, source.ValueCount{Value: v.LabelValue, Series: v.SeriesCount})
	}
	sortTop(top)
	return top
}
