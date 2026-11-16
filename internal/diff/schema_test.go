package diff

import (
	"bytes"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/alexremn/cardinalityd/internal/output"
	"github.com/alexremn/cardinalityd/internal/report"
)

const schemaPath = "../../schema/diff.v1.schema.json"

func encode(t *testing.T, r Result) string {
	t.Helper()
	var buf bytes.Buffer
	if err := output.WriteJSON(&buf, r); err != nil {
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
	base, head := pair()
	head.Source.Type, head.Source.Backend, head.Source.BackendVersion = "prom-api", "mimir", "2.16.0"
	tests := map[string]Result{
		"changes":   Compare("v2", base, head),
		"no change": Compare("v2", base, base),
		"empty":     Compare("v2", reportOf(nil), reportOf(nil)),
	}
	for name, r := range tests {
		t.Run(name, func(t *testing.T) {
			doc := encode(t, r)

			if err := validateErr(t, doc); err != nil {
				t.Fatalf("output violates %s: %v\n%s", schemaPath, err, doc)
			}
			for _, empty := range []string{`"metrics": []`, `"findings_resolved": []`, `"warnings": []`} {
				if name == "empty" && !strings.Contains(doc, empty) {
					t.Errorf("an empty list is not written as []: %s", doc)
				}
			}
		})
	}
}

func TestSchema_RejectsContractViolations(t *testing.T) {
	base, head := pair()
	valid := encode(t, Compare("v2", base, head))
	tests := []struct{ name, old, replace string }{
		{"wrong schema version", `"schema_version": "1"`, `"schema_version": "2"`},
		{"wrong kind", `"kind": "diff"`, `"kind": "report"`},
		{"unknown top-level field", `"kind": "diff"`, `"kind": "diff", "surprise": true`},
		{"unknown metric field", `"name": "grown",`, `"name": "grown", "share": 1,`},
		{"unknown status", `"status": "removed"`, `"status": "renamed"`},
		{"negative count", `"metrics_added": 1`, `"metrics_added": -1`},
		{"fractional delta", `"series_delta": 300`, `"series_delta": 300.5`},
		{"null list", `"findings_resolved": [`, `"findings_resolved": null, "x": [`},
		{"confidence above one", `"confidence": 0.6`, `"confidence": 1.5`},
		{"negative confidence", `"confidence": 0.6`, `"confidence": -0.1`},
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

func TestSchema_AcceptsValuesOfANewerReport(t *testing.T) {
	// A newer report may carry a source type or a heuristic this version
	// does not know; diff copies them as they are.
	base, head := pair()
	head.Source.Type = "carrier-pigeon"
	head.Findings = append(head.Findings, finding("kept", "a", "vibes", 1, 10), finding("kept", "b", "uuid", 0, 5))

	if err := validateErr(t, encode(t, Compare("v2", base, head))); err != nil {
		t.Errorf("schema refuses values copied from a report: %v", err)
	}
}

func TestJSON_KeepsFullNames(t *testing.T) {
	long := strings.Repeat("n", 500)
	r := Compare("v2", reportOf(nil), reportOf([]report.Metric{metric(long, 1)}))

	if doc := encode(t, r); !strings.Contains(doc, `"name": "`+long+`"`) {
		t.Error("JSON shortened a name")
	}
}
