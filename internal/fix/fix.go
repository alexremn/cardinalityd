// Package fix turns heuristic findings into remediation advice and
// copy-pasteable Prometheus metric_relabel_configs.
//
// The advice leads with the instrumentation fix. Label-level relabeling is
// offered as a conditional stopgap: it merges series, and Prometheus does not
// aggregate merged samples.
package fix

import (
	"regexp"
	"strings"

	"github.com/alexremn/cardinalityd/internal/heuristics"
)

// Option kinds. Stable identifiers.
const (
	KindDropLabel      = "drop-label"
	KindNormalizeLabel = "normalize-label"
	KindDropMetric     = "drop-metric"
)

// RelabelConfig is one Prometheus relabel rule. Field order and tags are part
// of the output format.
type RelabelConfig struct {
	SourceLabels []string `yaml:"source_labels,flow" json:"source_labels"`
	Regex        string   `yaml:"regex" json:"regex"`
	TargetLabel  string   `yaml:"target_label,omitempty" json:"target_label,omitempty"`
	// Replacement is a pointer because an explicit empty string is meaningful
	// (it deletes the target label) and must not be omitted.
	Replacement *string `yaml:"replacement,omitempty" json:"replacement,omitempty"`
	Action      string  `yaml:"action,omitempty" json:"action,omitempty"`
}

// Option is one way to contain a finding at scrape time.
type Option struct {
	Kind    string          `json:"kind"`
	Title   string          `json:"title"`
	Caveat  string          `json:"caveat"`
	Relabel []RelabelConfig `json:"metric_relabel_configs"`
}

// Suggestion is the advice for one finding on one label of one metric.
type Suggestion struct {
	Metric         string   `json:"metric"`
	Label          string   `json:"label"`
	Heuristic      string   `json:"heuristic"`
	Confidence     float64  `json:"confidence"`
	Recommendation string   `json:"recommendation"`
	Options        []Option `json:"options"`
}

const (
	// normalizeTail follows the metric name. It matches a path whose segment
	// is a number of two or more digits, a UUID or 8+ hex digits, as the
	// path-with-id heuristic does; the greedy group before it makes one rule
	// rewrite the last such segment, and a query or fragment is left out of
	// both groups, so it is dropped.
	normalizeTail = `;([^?#]*)/(?:[0-9]{2,}|[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}|[0-9a-fA-F]{8,})(/[^?#]*)?(?:[?#].*)?`

	mergeCaveat = "Series that differ only by this label merge into one. " +
		"Prometheus does not aggregate merged samples: within a scrape the first sample wins " +
		"and the others are rejected as duplicates. Use this only when the remaining labels " +
		"still identify every series; otherwise aggregate with a recording rule or stream " +
		"aggregation, or fix the instrumentation."
	dropMetricCaveat = "Drops every series of the metric at scrape time. " +
		"Dashboards, alerts and recording rules that use it stop working."

	recommendIdentifier = "Remove the label in the instrumentation: identifiers belong in logs, traces or exemplars, not in metric labels."
	recommendDefault    = "Remove or bound the label in the instrumentation."
)

var recommendations = map[string]string{
	heuristics.UUID:       recommendIdentifier,
	heuristics.HexID:      recommendIdentifier,
	heuristics.NumericID:  recommendIdentifier,
	heuristics.Timestamp:  "Remove the label in the instrumentation; if the time matters, expose it as the value of a gauge.",
	heuristics.IPAddress:  "Remove the label in the instrumentation or replace it with a bounded dimension such as zone, subnet or service.",
	heuristics.PodSuffix:  "Aggregate the label away with a recording rule for long-term use; keep it only where per-pod resolution is needed.",
	heuristics.PathWithID: "Label with the route template (for example /users/:id) instead of the raw request path.",
}

// Suggest builds the advice for one finding on one label of one metric.
func Suggest(metric, label string, f heuristics.Finding) Suggestion {
	recommendation, ok := recommendations[f.Heuristic]
	if !ok {
		recommendation = recommendDefault
	}
	labelOption := dropLabel(metric, label)
	if f.Action == heuristics.ActionNormalizeLabel {
		labelOption = normalizeLabel(metric, label)
	}
	return Suggestion{
		Metric:         metric,
		Label:          label,
		Heuristic:      f.Heuristic,
		Confidence:     f.Confidence,
		Recommendation: recommendation,
		Options:        []Option{labelOption, dropMetric(metric)},
	}
}

func dropLabel(metric, label string) Option {
	return Option{
		Kind:   KindDropLabel,
		Title:  "Drop the label at scrape time",
		Caveat: mergeCaveat,
		Relabel: []RelabelConfig{{
			SourceLabels: []string{"__name__"},
			Regex:        metricRegex(metric),
			TargetLabel:  targetLabel(label),
			Replacement:  new(string),
		}},
	}
}

func normalizeLabel(metric, label string) Option {
	replacement := "${1}/:id${2}"
	return Option{
		Kind: KindNormalizeLabel,
		Title: "Replace the last ID segment of the label value with :id at scrape time, " +
			"which also drops a query string or fragment; repeat the rule once per additional ID segment",
		Caveat: mergeCaveat,
		Relabel: []RelabelConfig{{
			// ponytail: the default separator ";" joins the two values, so for
			// a UTF-8 metric name containing ";" the rule also matches another
			// metric whose name is the part before a ";" and whose label value
			// continues the name; upgrade path: emit a separator that cannot
			// occur in the name.
			SourceLabels: []string{"__name__", label},
			Regex:        metricRegex(metric) + normalizeTail,
			TargetLabel:  targetLabel(label),
			Replacement:  &replacement,
		}},
	}
}

func dropMetric(metric string) Option {
	return Option{
		Kind:    KindDropMetric,
		Title:   "Drop the whole metric at scrape time",
		Caveat:  dropMetricCaveat,
		Relabel: []RelabelConfig{{SourceLabels: []string{"__name__"}, Regex: metricRegex(metric), Action: "drop"}},
	}
}

// metricRegex matches exactly the metric name; Prometheus anchors it.
func metricRegex(metric string) string {
	return regexp.QuoteMeta(metric)
}

// targetLabel escapes "$" because Prometheus expands $name and ${name} in
// target_label.
func targetLabel(label string) string {
	return strings.ReplaceAll(label, "$", "$$")
}
