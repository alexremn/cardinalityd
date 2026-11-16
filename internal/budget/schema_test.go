package budget

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/alexremn/cardinalityd/internal/output"
	"github.com/alexremn/cardinalityd/internal/report"
)

const schemaPath = "../../schema/check.v1.schema.json"

// everyRule is a budget and a pair of reports that make every rule fire and
// produce every kind of incomplete entry and every waiver status.
const everyRule = `version: 1
pricing: selfhosted
defaults: {max_series: 100, max_label_values: 10, findings: warn, new_metrics: deny, new_labels: deny}
total: {max_series: 100, max_monthly_cost_usd: 1}
metrics:
  - {match: m, labels: {allowed: [l, k]}}
  - {match: "unused_*", ignore: true}
owners: [{owner: payments, max_series: 10, max_monthly_cost_usd: 0.5}]
growth: {max_series_increase: 10, max_series_increase_percent: 10}
waivers:
  - {metric: m, label: l, reason: "accepted, OPS-1"}
  - {metric: gone, reason: unused}
  - {metric: m, label: x, reason: old, expires: 2026-01-01}
`

func everyRuleResult(t *testing.T) Result {
	t.Helper()
	head := withFindings(reportOf(
		metric("m", 200, label("l", 50), label("x", 3), label("k", 3)),
		metric("p", 5, label("q", 2)),
		metric("n", 1),
		metric("half", 1, label("h", 1)),
	), finding("m", "l", "uuid", 0.9), finding("m", "x", "hex-id", 0.8))
	head.Metrics[3].Complete = false
	head.Summary.TotalSeries = 300
	head.Summary.TotalEstimatedMonthlyCostUSD = 2
	head.Owners = []report.Owner{{Owner: "payments", Series: 20, EstimatedMonthlyCostUSD: 1}}
	head.Source.Backend, head.Source.BackendVersion = "prometheus", "3.5.0"
	base := reportOf(metric("m", 200, label("l", 50)), metric("p", 5), metric("half", 1))
	base.Metrics[2].Complete = false
	head.Metrics[3].Labels = append(head.Metrics[3].Labels, label("h2", 1))
	r := evaluate(t, everyRule, head, &base)
	rules := map[string]bool{}
	for i := range r.Violations {
		rules[r.Violations[i].Rule] = true
	}
	if len(rules) != len(ruleOrder) {
		t.Fatalf("rules fired: %v, want all %d", rules, len(ruleOrder))
	}
	return r
}

func encode(t *testing.T, v any) string {
	t.Helper()
	var buf bytes.Buffer
	if err := output.WriteJSON(&buf, v); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func validateErr(t *testing.T, doc string) error {
	t.Helper()
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	schema, err := compiler.Compile(schemaPath)
	if err != nil {
		t.Fatalf("compile schema: %v", err)
	}
	instance, err := jsonschema.UnmarshalJSON(strings.NewReader(doc))
	if err != nil {
		t.Fatalf("document is not JSON: %v\n%s", err, doc)
	}
	return schema.Validate(instance)
}

func TestJSON_MatchesSchema(t *testing.T) {
	every := everyRuleResult(t)
	kinds := map[string]bool{}
	for _, e := range every.Incomplete {
		kinds[e.Kind] = true
	}
	statuses := map[string]bool{}
	for _, w := range every.Waivers {
		statuses[w.Status] = true
	}
	if len(kinds) != 3 || len(statuses) != 3 {
		t.Fatalf("incomplete kinds %v, waiver statuses %v: want all three of each", kinds, statuses)
	}
	tests := map[string]Result{
		"every rule":  every,
		"no baseline": evaluate(t, "version: 1\ngrowth: {max_series_increase: 1}", reportOf(metric("m", 1)), nil),
		"clean":       evaluate(t, quiet, reportOf(metric("m", 1)), nil),
	}
	for name, r := range tests {
		t.Run(name, func(t *testing.T) {
			doc := encode(t, r)

			if err := validateErr(t, doc); err != nil {
				t.Fatalf("output violates %s: %v\n%s", schemaPath, err, doc)
			}
			if name == "clean" {
				for _, empty := range []string{`"violations": []`, `"incomplete": []`, `"rules": []`, `"waivers": []`, `"skipped_rules": []`, `"warnings": []`} {
					if !strings.Contains(doc, empty) {
						t.Errorf("an empty list is not written as %s: %s", empty, doc)
					}
				}
			}
		})
	}
}

func TestSchema_RejectsContractViolations(t *testing.T) {
	valid := encode(t, everyRuleResult(t))
	tests := []struct{ name, old, replace string }{
		{"wrong schema version", `"schema_version": "1"`, `"schema_version": "2"`},
		{"wrong kind", `"kind": "check"`, `"kind": "diff"`},
		{"unknown top-level field", `"kind": "check"`, `"kind": "check", "surprise": true`},
		{"unknown result", `"result": "fail"`, `"result": "maybe"`},
		{"unknown rule", `"rule": "max_series"`, `"rule": "max_everything"`},
		{"unknown level", `"level": "warn"`, `"level": "allow"`},
		{"unknown incomplete kind", `"kind": "coverage"`, `"kind": "partial"`},
		{"unknown waiver status", `"status": "unused"`, `"status": "ignored"`},
		{"negative count", `"metrics_ignored": 0`, `"metrics_ignored": -1`},
		{"bad expiry", `"expires": "2026-01-01"`, `"expires": "2026-1-1"`},
		{"null list", `"skipped_rules": [`, `"skipped_rules": null, "x": [`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !strings.Contains(valid, tt.old) {
				t.Fatalf("test is stale: %q not in the document", tt.old)
			}
			if err := validateErr(t, strings.Replace(valid, tt.old, tt.replace, 1)); err == nil {
				t.Error("schema accepted an invalid document")
			}
		})
	}
}

func TestJSON_KeepsFullNames(t *testing.T) {
	long := strings.Repeat("n", 500)

	r := evaluate(t, "version: 1\ndefaults: {max_series: 1, new_labels: allow}", reportOf(metric(long, 2)), nil)

	doc := encode(t, r)
	if !strings.Contains(doc, `"metric": "`+long+`"`) {
		t.Error("JSON shortened a name")
	}
	if !slices.ContainsFunc(r.Violations, func(v Violation) bool { return strings.Contains(v.Message, "…") && len(v.Message) < 300 }) {
		t.Errorf("the message carries the whole name: %q", r.Violations[0].Message)
	}
}

// TestSchema_AcceptsWhatAReportMayCarry: fields copied from a report are
// promised no more than report.Read keeps.
func TestSchema_AcceptsWhatAReportMayCarry(t *testing.T) {
	valid := encode(t, everyRuleResult(t))
	for _, tt := range []struct{ name, old, replace string }{
		{"a source type of a later version", `"type": "scrape"`, `"type": "carrier-pigeon"`},
		{"a confidence of 1", `"confidence": 0.9`, `"confidence": 1`},
		{"a confidence of 0", `"confidence": 0.9`, `"confidence": 0`},
		{"a heuristic of a later version", `"finding": "uuid"`, `"finding": "vibes"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if !strings.Contains(valid, tt.old) {
				t.Fatalf("test is stale: %q not in the document", tt.old)
			}
			if err := validateErr(t, strings.ReplaceAll(valid, tt.old, tt.replace)); err != nil {
				t.Errorf("schema refused it: %v", err)
			}
		})
	}
}
