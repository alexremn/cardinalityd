package fix

import (
	"reflect"
	"testing"

	"github.com/alexremn/cardinalityd/internal/heuristics"
)

const wantNormalizeTail = `;([^?#]*)/(?:[0-9]{2,}|[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}|[0-9a-fA-F]{8,})(/[^?#]*)?(?:[?#].*)?`

func ptr(s string) *string { return &s }

func uuidFinding() heuristics.Finding {
	return heuristics.Finding{Heuristic: heuristics.UUID, Confidence: 0.95, Action: heuristics.ActionDropLabel}
}

func pathFinding() heuristics.Finding {
	return heuristics.Finding{Heuristic: heuristics.PathWithID, Confidence: 0.85, Action: heuristics.ActionNormalizeLabel}
}

func dropMetricOption(regex string) Option {
	return Option{
		Kind:    KindDropMetric,
		Title:   "Drop the whole metric at scrape time",
		Caveat:  "Drops every series of the metric at scrape time. Dashboards, alerts and recording rules that use it stop working.",
		Relabel: []RelabelConfig{{SourceLabels: []string{"__name__"}, Regex: regex, Action: "drop"}},
	}
}

const mergeCaveatText = "Series that differ only by this label merge into one. Prometheus does not aggregate merged samples: within a scrape the first sample wins and the others are rejected as duplicates. Use this only when the remaining labels still identify every series; otherwise aggregate with a recording rule or stream aggregation, or fix the instrumentation."

func TestSuggest_DropLabel(t *testing.T) {
	got := Suggest("http_requests_total", "request_id", uuidFinding())

	want := Suggestion{
		Metric:         "http_requests_total",
		Label:          "request_id",
		Heuristic:      heuristics.UUID,
		Confidence:     0.95,
		Recommendation: "Remove the label in the instrumentation: identifiers belong in logs, traces or exemplars, not in metric labels.",
		Options: []Option{
			{
				Kind:   KindDropLabel,
				Title:  "Drop the label at scrape time",
				Caveat: mergeCaveatText,
				Relabel: []RelabelConfig{{
					SourceLabels: []string{"__name__"},
					Regex:        "http_requests_total",
					TargetLabel:  "request_id",
					Replacement:  ptr(""),
				}},
			},
			dropMetricOption("http_requests_total"),
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Suggest =\n%+v\nwant\n%+v", got, want)
	}
}

func TestSuggest_NormalizeLabel(t *testing.T) {
	got := Suggest("http_requests_total", "path", pathFinding())

	want := Suggestion{
		Metric:         "http_requests_total",
		Label:          "path",
		Heuristic:      heuristics.PathWithID,
		Confidence:     0.85,
		Recommendation: "Label with the route template (for example /users/:id) instead of the raw request path.",
		Options: []Option{
			{
				Kind:   KindNormalizeLabel,
				Title:  "Replace the last ID segment of the label value with :id at scrape time, which also drops a query string or fragment; repeat the rule once per additional ID segment",
				Caveat: mergeCaveatText,
				Relabel: []RelabelConfig{{
					SourceLabels: []string{"__name__", "path"},
					Regex:        "http_requests_total" + wantNormalizeTail,
					TargetLabel:  "path",
					Replacement:  ptr("${1}/:id${2}"),
				}},
			},
			dropMetricOption("http_requests_total"),
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Suggest =\n%+v\nwant\n%+v", got, want)
	}
}

func TestSuggest_Recommendation(t *testing.T) {
	cases := map[string]string{
		heuristics.UUID:       "Remove the label in the instrumentation: identifiers belong in logs, traces or exemplars, not in metric labels.",
		heuristics.HexID:      "Remove the label in the instrumentation: identifiers belong in logs, traces or exemplars, not in metric labels.",
		heuristics.NumericID:  "Remove the label in the instrumentation: identifiers belong in logs, traces or exemplars, not in metric labels.",
		heuristics.Timestamp:  "Remove the label in the instrumentation; if the time matters, expose it as the value of a gauge.",
		heuristics.IPAddress:  "Remove the label in the instrumentation or replace it with a bounded dimension such as zone, subnet or service.",
		heuristics.PodSuffix:  "Aggregate the label away with a recording rule for long-term use; keep it only where per-pod resolution is needed.",
		heuristics.PathWithID: "Label with the route template (for example /users/:id) instead of the raw request path.",
		"something-new":       "Remove or bound the label in the instrumentation.",
	}
	for heuristic, want := range cases {
		got := Suggest("m", "l", heuristics.Finding{Heuristic: heuristic, Action: heuristics.ActionDropLabel})
		if got.Recommendation != want {
			t.Errorf("%s: Recommendation = %q, want %q", heuristic, got.Recommendation, want)
		}
	}
}

func TestSuggest_EscapesUntrustedNames(t *testing.T) {
	got := Suggest("a.b+c(d)", "x$1", pathFinding())

	rule := got.Options[0].Relabel[0]
	if rule.Regex != `a\.b\+c\(d\)`+wantNormalizeTail {
		t.Errorf("regex = %q", rule.Regex)
	}
	if rule.TargetLabel != "x$$1" {
		t.Errorf("target_label = %q, want x$$1", rule.TargetLabel)
	}
	if !reflect.DeepEqual(rule.SourceLabels, []string{"__name__", "x$1"}) {
		t.Errorf("source_labels = %q, want raw names", rule.SourceLabels)
	}
	if drop := got.Options[1].Relabel[0]; drop.Regex != `a\.b\+c\(d\)` {
		t.Errorf("drop-metric regex = %q", drop.Regex)
	}
}

func TestSuggest_UnknownActionDropsTheLabel(t *testing.T) {
	got := Suggest("m", "l", heuristics.Finding{Heuristic: heuristics.UUID})

	if len(got.Options) != 2 || got.Options[0].Kind != KindDropLabel || got.Options[1].Kind != KindDropMetric {
		t.Errorf("Options = %+v, want drop-label then drop-metric", got.Options)
	}
}
