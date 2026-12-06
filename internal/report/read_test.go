package report

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/output"
	"github.com/alexremn/cardinalityd/internal/source"
)

// requiredKeys are the top-level keys schema/report.v1.schema.json requires.
var requiredKeys = []string{
	"schema_version", "tool", "generated_at", "source", "pricing", "summary", "metrics", "findings", "warnings",
}

func encoded(t testing.TB, r Report) string {
	t.Helper()
	var buf bytes.Buffer
	if err := output.WriteJSON(&buf, r); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// edited returns the built report's JSON after edit changed it as a tree.
func edited(t *testing.T, edit func(doc map[string]any)) string {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(encoded(t, Build(input()))), &doc); err != nil {
		t.Fatal(err)
	}
	edit(doc)
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func metricsOf(doc map[string]any) []any { return doc["metrics"].([]any) }

func TestRead_RoundTrip(t *testing.T) {
	// Arrange
	want := Build(input())

	// Act
	got, err := Read(strings.NewReader(encoded(t, want)))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("round trip changed the report\n got: %+v\nwant: %+v", got, want)
	}
}

func TestRead_AnalyzeGoldensAreReports(t *testing.T) {
	for _, path := range []string{"../cli/testdata/analyze_scrape.golden.json", "../cli/testdata/analyze_otlp.golden.json"} {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		r, err := Read(f)
		f.Close()
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if len(r.Metrics) == 0 || len(r.Findings) == 0 {
			t.Errorf("%s: %d metrics, %d findings", path, len(r.Metrics), len(r.Findings))
		}
	}
}

func TestRead_AcceptsWhatVersionOneMayAdd(t *testing.T) {
	tests := []struct {
		name string
		edit func(map[string]any)
	}{
		{"unknown top-level field", func(d map[string]any) { d["later"] = map[string]any{"x": []any{1, nil}} }},
		{"unknown metric field", func(d map[string]any) { metricsOf(d)[0].(map[string]any)["later"] = true }},
		{"kind report", func(d map[string]any) { d["kind"] = "report" }},
		{"no owners", func(d map[string]any) { delete(d, "owners") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			r, err := Read(strings.NewReader(edited(t, tt.edit)))

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if len(r.Metrics) != 3 {
				t.Errorf("%d metrics, want 3", len(r.Metrics))
			}
		})
	}
}

func TestRead_ReportWithoutTotalCostIsVersionOne(t *testing.T) {
	// Arrange: reports of v0.1.0 lack the field.
	doc := edited(t, func(d map[string]any) {
		delete(d["summary"].(map[string]any), "total_estimated_monthly_cost_usd")
	})

	// Act
	r, err := Read(strings.NewReader(doc))

	// Assert
	validate(t, []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if r.Summary.TotalEstimatedMonthlyCostUSD != 0 || r.Summary.EstimatedMonthlyCostUSD != 11.6 {
		t.Errorf("summary = %+v, want the total cost 0 and the rest as written", r.Summary)
	}
}

func TestRead_EmptyArraysStayEmptyNotNil(t *testing.T) {
	// Arrange
	doc := edited(t, func(d map[string]any) {
		metricsOf(d)[0].(map[string]any)["labels"] = []any{}
		d["metrics"] = metricsOf(d)[:1]
		d["findings"] = []any{}
		d["warnings"] = []any{}
	})

	// Act
	r, err := Read(strings.NewReader(doc))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if r.Findings == nil || r.Warnings == nil || r.Metrics[0].Labels == nil {
		t.Errorf("an empty array became nil: findings %v, warnings %v, labels %v",
			r.Findings == nil, r.Warnings == nil, r.Metrics[0].Labels == nil)
	}
	r.Metrics = []Metric{}
	if out := encoded(t, r); !strings.Contains(out, `"metrics": []`) || !strings.Contains(out, `"warnings": []`) {
		t.Errorf("empty arrays do not encode as []:\n%s", out)
	}
}

func TestRead_Refuses(t *testing.T) {
	valid := encoded(t, Build(input()))
	tests := []struct {
		name string
		doc  string
		want string
	}{
		{"empty input", "", "not a cardinalityd report: the document is empty"},
		{"not JSON", "Source: scrape stdin", "not a cardinalityd report: invalid character"},
		{"an array", "[]", "not a cardinalityd report: the document is not a JSON object"},
		{"a string", `"report"`, "not a cardinalityd report: the document is not a JSON object"},
		{"null", "null", "not a cardinalityd report: the document is not a JSON object"},
		{"cut short", valid[:len(valid)/2], "not a cardinalityd report: "},
		{"text after the object", valid + "x", "not a cardinalityd report: more data follows the JSON object"},
		{"a second object", valid + valid, "not a cardinalityd report: more data follows the JSON object"},
		{"a key that is no string", `{"schema_version": "1", 7: 1}`, "not a cardinalityd report: "},
		{"an object without its end", `{"schema_version": "1"`, "not a cardinalityd report: "},
		{"a metric that is no object", `{"metrics": [1]}`, `not a cardinalityd report: "metrics": json: cannot unmarshal number`},
		{"an array without its end", `{"metrics": [{"name": "m", "series": 1, "complete": true, "labels": []}`,
			`not a cardinalityd report: "metrics": `},
		{"an array closed by a brace", `{"metrics": [{"name": "m", "series": 1, "complete": true, "labels": []}}`,
			`not a cardinalityd report: "metrics": `},
		{"an array that is cut off", `{"metrics": `, `not a cardinalityd report: "metrics": `},
		{"an object closed by a bracket", `{"schema_version": "1"]`, "not a cardinalityd report: "},
		{"a broken summary", `{"summary": [1,]}`, `not a cardinalityd report: "summary": `},
		{"a summary count of the wrong type", summaryWith(t, "total_series", "many"), `not a cardinalityd report: "summary": `},
		{"a summary field of the wrong type", summaryWith(t, "findings", "many"), `not a cardinalityd report: "summary": `},
		{"metrics not an array", edited(t, func(d map[string]any) { d["metrics"] = "many" }), `not a cardinalityd report: "metrics": not an array`},
		{"tool of the wrong type", edited(t, func(d map[string]any) { d["tool"] = 7 }), `not a cardinalityd report: "tool": `},
		{"a diff result", edited(t, func(d map[string]any) { d["kind"] = "diff"; delete(d, "metrics") }),
			"this is a cardinalityd diff result, not a report"},
		{"a check result", `{"schema_version":"1","kind":"check"}`, "this is a cardinalityd check result, not a report"},
		{"a hostile kind", `{"kind":"x\u001b[2J\n"}`, "this is a cardinalityd x\uFFFD[2J\uFFFD result, not a report"},
		{"a later schema version", edited(t, func(d map[string]any) { d["schema_version"] = "2"; delete(d, "metrics") }),
			`report schema version "2" is not supported: this cardinalityd reads version 1`},
		{"a metric without a name", edited(t, func(d map[string]any) { metricsOf(d)[1].(map[string]any)["name"] = "" }),
			"report lists a metric without a name"},
		{"a metric twice", edited(t, func(d map[string]any) { metricsOf(d)[1].(map[string]any)["name"] = "app_requests_total" }),
			`report lists metric "app_requests_total" twice`},
		{"a label without a name", edited(t, func(d map[string]any) {
			metricsOf(d)[0].(map[string]any)["labels"].([]any)[1].(map[string]any)["name"] = ""
		}), `report lists a label without a name on metric "app_requests_total"`},
		{"a label twice", edited(t, func(d map[string]any) {
			metricsOf(d)[0].(map[string]any)["labels"].([]any)[1].(map[string]any)["name"] = "request_id"
		}), `report lists label "request_id" twice on metric "app_requests_total"`},
		{"a finding without a metric", findingWith(t, "metric", ""), noFindingName},
		{"a finding without a label", findingWith(t, "label", ""), noFindingName},
		{"a finding without a heuristic", findingWith(t, "name", nil), noFindingName},
		{"a long metric name", metricWith(t, "name", tooLong), "report lists a metric name of 1025 bytes, more than the 1024 a name may have"},
		{"a long label name", labelWith(t, "name", tooLong), "report lists a label name of 1025 bytes, more than the 1024 a name may have"},
		{"a long owner", edited(t, func(d map[string]any) { d["owners"].([]any)[0].(map[string]any)["owner"] = tooLong }),
			"report lists an owner of 1025 bytes, more than the 1024 a name may have"},
		{"a long owner of a metric", metricWith(t, "owners", []any{map[string]any{"owner": tooLong, "series": 1}}),
			"report lists an owner of 1025 bytes, more than the 1024 a name may have"},
		{"a long metric name in a finding", findingWith(t, "metric", tooLong),
			"report lists a finding's metric name of 1025 bytes, more than the 1024 a name may have"},
		{"a long label name in a finding", findingWith(t, "label", tooLong),
			"report lists a finding's label name of 1025 bytes, more than the 1024 a name may have"},
		{"a long heuristic name in a finding", findingWith(t, "name", tooLong),
			"report lists a finding's heuristic name of 1025 bytes, more than the 1024 a name may have"},
		{"a metric without series", metricWith(t, "series", nil), `report lists metric "app_requests_total" without "series"`},
		{"a metric without complete", metricWith(t, "complete", nil), `report lists metric "app_requests_total" without "complete"`},
		{"a metric without labels", metricWith(t, "labels", nil), `report lists metric "app_requests_total" without "labels"`},
		{"a label without distinct values", labelWith(t, "distinct_values", nil),
			`report lists label "request_id" of metric "app_requests_total" without "distinct_values"`},
		{"a negative metric count", summaryWith(t, "analyzed_metrics", -1),
			`not a cardinalityd report: "summary.analyzed_metrics" is negative`},
		{"a negative finding count", summaryWith(t, "findings", -1),
			`not a cardinalityd report: "summary.findings" is negative`},
		{"a negative cost", summaryWith(t, "estimated_monthly_cost_usd", -0.01),
			`not a cardinalityd report: "summary.estimated_monthly_cost_usd" is negative`},
		{"a negative total cost", summaryWith(t, "total_estimated_monthly_cost_usd", -1),
			`not a cardinalityd report: "summary.total_estimated_monthly_cost_usd" is negative`},
		{"a negative cost of a metric", metricWith(t, "estimated_monthly_cost_usd", -1),
			`report lists metric "app_requests_total" with a negative "estimated_monthly_cost_usd"`},
		{"a negative cost of an owner", edited(t, func(d map[string]any) { d["owners"].([]any)[0].(map[string]any)["estimated_monthly_cost_usd"] = -1 }),
			`report lists owner "payments" with a negative "estimated_monthly_cost_usd"`},
		{"a confidence above one", findingWith(t, "confidence", 1.01),
			`report lists a finding on metric "app_requests_total" with confidence 1.01, outside 0 to 1`},
		{"a negative confidence", findingWith(t, "confidence", -0.5),
			`report lists a finding on metric "app_requests_total" with confidence -0.5, outside 0 to 1`},
		// Missing, these would read as zero: an owner within every cap, a
		// finding below every min_confidence.
		{"an owner without series", ownerWith(t, "series", nil), `report lists owner "payments" without "series"`},
		{"an owner with series null", ownerWithNull(t, "series"), `report lists owner "payments" without "series"`},
		{"an owner without a cost", ownerWith(t, "estimated_monthly_cost_usd", nil),
			`report lists owner "payments" without "estimated_monthly_cost_usd"`},
		{"a finding without a confidence", edited(t, func(d map[string]any) { set(d["findings"].([]any)[0].(map[string]any), "confidence", nil) }),
			`report lists a finding on metric "app_requests_total" without "confidence"`},
		{"a finding with a null confidence", findingWith(t, "confidence", nil),
			`report lists a finding on metric "app_requests_total" without "confidence"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertRefused(t, tt.doc, tt.want)
		})
	}
}

func TestRead_RefusesMissingOrNullKeys(t *testing.T) {
	for _, key := range requiredKeys {
		want := `not a cardinalityd report: "` + key + `" is missing`
		t.Run("without "+key, func(t *testing.T) {
			assertRefused(t, edited(t, func(d map[string]any) { delete(d, key) }), want)
		})
		t.Run(key+" null", func(t *testing.T) {
			assertRefused(t, edited(t, func(d map[string]any) { d[key] = nil }), want)
		})
	}
	// A count that is missing would read as zero and pass every cap.
	for _, key := range []string{"total_series", "analyzed_series", "analyzed_metrics", "estimated_monthly_cost_usd"} {
		want := `not a cardinalityd report: "summary.` + key + `" is missing`
		t.Run("summary without "+key, func(t *testing.T) {
			assertRefused(t, summaryWith(t, key, nil), want)
		})
		t.Run("summary with "+key+" null", func(t *testing.T) {
			assertRefused(t, edited(t, func(d map[string]any) { d["summary"].(map[string]any)[key] = nil }), want)
		})
	}
}

func assertRefused(t *testing.T, doc, want string) {
	t.Helper()
	// Act
	r, err := Read(strings.NewReader(doc))

	// Assert
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want it to contain %q", err, want)
	}
	if !reflect.DeepEqual(r, Report{}) {
		t.Errorf("a report came back with the error: %+v", r)
	}
}

func TestRead_SameLabelOnTwoMetricsIsFine(t *testing.T) {
	doc := edited(t, func(d map[string]any) {
		metricsOf(d)[1].(map[string]any)["labels"].([]any)[0].(map[string]any)["name"] = "request_id"
	})

	if _, err := Read(strings.NewReader(doc)); err != nil {
		t.Fatal(err)
	}
}

var spaceBlock = bytes.Repeat([]byte(" "), 64<<10)

// spaces yields n space characters.
type spaces struct{ n int64 }

func (s *spaces) Read(p []byte) (int, error) {
	if s.n == 0 {
		return 0, io.EOF
	}
	n := copy(p[:min(int64(len(p)), s.n)], spaceBlock)
	s.n -= int64(n)
	return n, nil
}

func TestRead_SizeLimit(t *testing.T) {
	valid := encoded(t, Build(input()))
	pad := int64(MaxFileBytes - len(valid))

	t.Run("at the limit", func(t *testing.T) {
		// Act
		_, err := Read(io.MultiReader(strings.NewReader(valid), &spaces{n: pad}))

		// Assert
		if err != nil {
			t.Fatalf("a document of exactly %d bytes: %v", MaxFileBytes, err)
		}
	})
	t.Run("one byte over", func(t *testing.T) {
		// Act
		_, err := Read(io.MultiReader(strings.NewReader(valid), &spaces{n: pad + 1}))

		// Assert
		if err == nil || err.Error() != "report exceeds 64 MiB" {
			t.Fatalf("err = %v, want report exceeds 64 MiB", err)
		}
	})
}

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, os.ErrPermission }

func TestRead_PassesReadErrorsOn(t *testing.T) {
	_, err := Read(io.MultiReader(strings.NewReader(`{"metrics": [`), brokenReader{}))

	if err == nil || err.Error() != os.ErrPermission.Error() {
		t.Errorf("err = %v, want the reader's own error and nothing that blames the document", err)
	}
}

func FuzzRead(f *testing.F) {
	valid := encoded(f, Build(input()))
	for _, seed := range []string{
		valid,
		strings.Replace(valid, `"schema_version": "1"`, `"schema_version": "2"`, 1),
		strings.Replace(valid, `"schema_version": "1"`, `"kind": "diff", "schema_version": "1"`, 1),
		strings.Replace(valid, `"name": "app_queue_depth"`, `"name": "app_requests_total"`, 1),
		strings.Replace(valid, `"name": "code"`, `"name": "request_id"`, 1),
		strings.Replace(valid, `"warnings": [`, `"warnings": null, "x": [`, 1),
		valid + "}",
		`{"schema_version":"1","tool":{},"generated_at":"","source":{},"pricing":{},"summary":{},"metrics":[],"findings":[],"warnings":[]}`,
		`{"metrics":[{"name":"m","labels":[{"name":""}]}]}`,
		`{}`, `[]`, `null`, ``,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, doc []byte) {
		r, err := Read(bytes.NewReader(doc))
		if err != nil {
			return
		}
		if r.SchemaVersion != SchemaVersion || r.Metrics == nil || r.Findings == nil || r.Warnings == nil {
			t.Fatalf("accepted a document without the required keys: %+v", r)
		}
		if s := r.Summary; s.AnalyzedMetrics < 0 || s.Findings < 0 || s.EstimatedMonthlyCostUSD < 0 || s.TotalEstimatedMonthlyCostUSD < 0 {
			t.Fatalf("accepted a negative count or cost: %+v", r.Summary)
		}
		for i := range r.Owners {
			if r.Owners[i].EstimatedMonthlyCostUSD < 0 {
				t.Fatalf("accepted a negative cost of owner %+v", r.Owners[i])
			}
		}
		if len(r.Source.Target) > maxTargetBytes || max(len(r.Source.Type), len(r.Source.Backend), len(r.Source.BackendVersion),
			len(r.GeneratedAt), len(r.Tool.Name), len(r.Tool.Version), len(r.Pricing.Provider), len(r.Pricing.Unit),
			len(r.Pricing.Currency), len(r.Pricing.DataUpdated)) > source.MaxNameBytes {
			t.Fatalf("accepted a string field over its limit: %.200q", fmt.Sprint(r.Source, r.Tool, r.Pricing, r.GeneratedAt))
		}
		for i := range r.Findings {
			f := &r.Findings[i]
			if f.Metric == "" || f.Label == "" || f.Name == "" || f.Confidence < 0 || f.Confidence > 1 {
				t.Fatalf("accepted a finding without its names or with a confidence outside 0 to 1: %+v", *f)
			}
			if max(len(f.Metric), len(f.Label), len(f.Name)) > source.MaxNameBytes {
				t.Fatalf("accepted a finding with a name over %d bytes", source.MaxNameBytes)
			}
		}
		names := map[string]bool{}
		for _, m := range r.Metrics {
			if m.Name == "" || names[m.Name] || len(m.Name) > source.MaxNameBytes || m.EstimatedMonthlyCostUSD < 0 {
				t.Fatalf("accepted metric name %q empty, twice or too long, or a negative cost", m.Name)
			}
			names[m.Name] = true
			labels := map[string]bool{}
			for _, l := range m.Labels {
				if l.Name == "" || labels[l.Name] || len(l.Name) > source.MaxNameBytes {
					t.Fatalf("accepted label name %q on %q empty or twice", l.Name, m.Name)
				}
				labels[l.Name] = true
			}
		}
		again, err := Read(strings.NewReader(encoded(t, r)))
		if err != nil || !reflect.DeepEqual(again, r) {
			t.Fatalf("an accepted report does not survive a round trip: %v", err)
		}
	})
}

const noFindingName = "report lists a finding that does not name its metric, label and heuristic"

// findingWith is the built report with one field of its finding replaced.
func findingWith(t *testing.T, field string, value any) string {
	t.Helper()
	return edited(t, func(d map[string]any) { d["findings"].([]any)[0].(map[string]any)[field] = value })
}

// withArray is the built report with the array under key replaced by the
// JSON text elements, which can be too large to build as a tree.
func withArray(t testing.TB, key, elements string) string {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(encoded(t, Build(input()))), &doc); err != nil {
		t.Fatal(err)
	}
	doc[key] = "ARRAY"
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Replace(string(b), `"ARRAY"`, "["+elements+"]", 1)
}

// elementsOf counts the array elements Read counts in doc.
func elementsOf(t *testing.T, doc string) int {
	t.Helper()
	d, err := decodeDocument(strings.NewReader(doc))
	if err != nil {
		t.Fatal(err)
	}
	return d.elements
}

func TestRead_ElementSizeLimit(t *testing.T) {
	// Arrange: one metric whose JSON is exactly maxElementBytes long.
	frame := `{"name":"m","series":1,"complete":true,"labels":[],"type":""}`
	atLimit := `{"name":"m","series":1,"complete":true,"labels":[],"type":"` + strings.Repeat("x", maxElementBytes-len(frame)) + `"}`
	tests := []struct {
		name, key, element string
		ok                 bool
	}{
		{"a metric at the limit", "metrics", atLimit, true},
		{"a metric one byte over", "metrics", strings.Replace(atLimit, `"m"`, `"mm"`, 1), false},
		{"a finding one byte over", "findings",
			`{"metric":"m","label":"l","name":"uuid","reason":"` + strings.Repeat("x", maxElementBytes) + `"}`, false},
		{"an owner one byte over", "owners", `{"owner":"` + strings.Repeat("x", maxElementBytes) + `"}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, err := Read(strings.NewReader(withArray(t, tt.key, tt.element)))

			// Assert
			want := `report has an element of "` + tt.key + `" larger than 8 MiB`
			if tt.ok && err != nil || !tt.ok && (err == nil || err.Error() != want) {
				t.Fatalf("err = %v, want %s", err, map[bool]string{true: "none", false: want}[tt.ok])
			}
		})
	}
}

func TestCount_RefusesBeyondTheElementLimit(t *testing.T) {
	// Arrange
	d := &document{}

	// Act
	atLimit := d.count(maxElements)
	over := d.count(1)

	// Assert
	if atLimit != nil {
		t.Errorf("%d elements: %v", maxElements, atLimit)
	}
	if over == nil || over.Error() != "report has more than 5,000,000 array elements" || !errors.As(over, new(refusal)) {
		t.Errorf("%d elements: err = %v, want the limit as a refusal", maxElements+1, over)
	}
}

func TestRead_CountsEveryArray(t *testing.T) {
	// Every array of the built report counts, nested ones included.
	doc := encoded(t, Build(input()))
	var tree any
	if err := json.Unmarshal([]byte(doc), &tree); err != nil {
		t.Fatal(err)
	}

	if got, want := elementsOf(t, doc), arrayElements(tree); got != want {
		t.Errorf("counted %d array elements, the document has %d", got, want)
	}
}

// arrayElements counts every element of every array in a decoded JSON tree.
func arrayElements(v any) int {
	n := 0
	switch v := v.(type) {
	case []any:
		n += len(v)
		for _, e := range v {
			n += arrayElements(e)
		}
	case map[string]any:
		for _, e := range v {
			n += arrayElements(e)
		}
	}
	return n
}

var tooLong = strings.Repeat("n", source.MaxNameBytes+1)

// metricWith is the built report with one field of its first metric
// replaced; nil removes the field.
func metricWith(t *testing.T, field string, value any) string {
	t.Helper()
	return edited(t, func(d map[string]any) { set(metricsOf(d)[0].(map[string]any), field, value) })
}

// labelWith is metricWith for the first label of the first metric.
func labelWith(t *testing.T, field string, value any) string {
	t.Helper()
	return edited(t, func(d map[string]any) {
		set(metricsOf(d)[0].(map[string]any)["labels"].([]any)[0].(map[string]any), field, value)
	})
}

// summaryWith is metricWith for the summary.
func ownerWith(t *testing.T, field string, value any) string {
	t.Helper()
	return edited(t, func(d map[string]any) { set(d["owners"].([]any)[0].(map[string]any), field, value) })
}

func ownerWithNull(t *testing.T, field string) string {
	t.Helper()
	return edited(t, func(d map[string]any) { d["owners"].([]any)[0].(map[string]any)[field] = nil })
}

func summaryWith(t *testing.T, field string, value any) string {
	t.Helper()
	return edited(t, func(d map[string]any) { set(d["summary"].(map[string]any), field, value) })
}

func set(object map[string]any, field string, value any) {
	if value == nil {
		delete(object, field)
		return
	}
	object[field] = value
}

func TestRead_AcceptsTheBoundaries(t *testing.T) {
	longest := strings.Repeat("n", source.MaxNameBytes)
	tests := map[string]string{
		"a metric name of 1024 bytes":    metricWith(t, "name", longest),
		"a label name of 1024 bytes":     labelWith(t, "name", longest),
		"a finding naming 1024 bytes":    findingWith(t, "metric", longest),
		"a confidence of 0":              findingWith(t, "confidence", 0),
		"a confidence of 1":              findingWith(t, "confidence", 1),
		"no metrics":                     summaryWith(t, "analyzed_metrics", 0),
		"a null total cost":              summaryWith(t, "total_estimated_monthly_cost_usd", nil),
		"a metric that is not complete":  metricWith(t, "complete", false),
		"a label with no distinct value": labelWith(t, "distinct_values", 0),
	}
	for name, doc := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := Read(strings.NewReader(doc)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRead_ShortensALongKeyInTheError(t *testing.T) {
	// Arrange: a broken value under a 5,000-byte key.
	doc := `{"` + strings.Repeat("k", 5000) + `": [1,]}`

	// Act
	_, err := Read(strings.NewReader(doc))

	// Assert
	if err == nil || len(err.Error()) > 400 || !strings.Contains(err.Error(), strings.Repeat("k", 119)+"…") {
		t.Errorf("err = %.200v…, want the key shortened to %d runes", err, output.MaxNameRunes)
	}
}

func TestRead_BoundsTheStringsItCopies(t *testing.T) {
	tests := []struct {
		object, field string
		limit         int
	}{
		{"source", "target", 4096},
		{"source", "backend", source.MaxNameBytes},
		{"tool", "version", source.MaxNameBytes},
		{"pricing", "provider", source.MaxNameBytes},
		{"", "generated_at", source.MaxNameBytes},
	}
	for _, tt := range tests {
		key := strings.TrimPrefix(tt.object+"."+tt.field, ".")
		doc := func(n int) string {
			return edited(t, func(d map[string]any) {
				if tt.object == "" {
					d[tt.field] = strings.Repeat("x", n)
					return
				}
				d[tt.object].(map[string]any)[tt.field] = strings.Repeat("x", n)
			})
		}
		t.Run(key, func(t *testing.T) {
			// Act
			_, atLimit := Read(strings.NewReader(doc(tt.limit)))
			_, over := Read(strings.NewReader(doc(tt.limit + 1)))

			// Assert
			if atLimit != nil {
				t.Errorf("%d bytes: %v", tt.limit, atLimit)
			}
			want := fmt.Sprintf("report has a %q of %d bytes, more than the %d it may have", key, tt.limit+1, tt.limit)
			if over == nil || over.Error() != want {
				t.Errorf("%d bytes: err = %v, want %s", tt.limit+1, over, want)
			}
		})
	}
}
