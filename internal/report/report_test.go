package report

import (
	"bytes"
	"encoding/json"
	"flag"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/alexremn/cardinalityd/internal/analyze"
	"github.com/alexremn/cardinalityd/internal/heuristics"
	"github.com/alexremn/cardinalityd/internal/output"
	"github.com/alexremn/cardinalityd/internal/source"
)

var update = flag.Bool("update", false, "rewrite golden files")

const schemaPath = "../../schema/report.v1.schema.json"

// linear prices every unit the same, which keeps expected costs obvious.
type linear struct{ rate float64 }

func (linear) Name() string                      { return "test-provider" }
func (linear) Unit() string                      { return "active series" }
func (l linear) MonthlyUSD(units uint64) float64 { return float64(units) * l.rate }

func uuidSample() []string {
	return []string{
		"0b0d3c8e-1f6a-4a52-9d55-0c2f6f5b8a11",
		"3a1f9f42-77c1-4d0b-8a3e-5a7d1c9e2b44",
		"9c2e7d10-5b3f-4e6a-b1d2-7f8a9b0c1d2e",
		"f47ac10b-58cc-4372-a567-0e02b2c3d479",
	}
}

// snapshot is a small, hand-checked analysis result: one exploding metric,
// one healthy metric, one truncated metric.
func snapshot() analyze.Snapshot {
	return analyze.Snapshot{
		Series: 1000 + 120 + 40,
		Metrics: []analyze.MetricStats{
			{
				Name: "app_requests_total", Series: 1000, Observed: 1000, Complete: true,
				Labels: []analyze.LabelStats{
					{
						Name: "request_id", Series: 1000, Distinct: 1000, DistinctExact: true, Exact: true,
						Top: []source.ValueCount{
							{Value: "0b0d3c8e-1f6a-4a52-9d55-0c2f6f5b8a11", Series: 1},
							{Value: "3a1f9f42-77c1-4d0b-8a3e-5a7d1c9e2b44", Series: 1},
						},
						EntropyBits: 9.965784284662087, EntropyScore: 1,
						Sample: uuidSample(),
					},
					{
						Name: "code", Series: 1000, Distinct: 2, DistinctExact: true, Exact: true,
						Top: []source.ValueCount{
							{Value: "200", Series: 900},
							{Value: "500", Series: 100},
						},
						EntropyBits: 0.4689955935892812, EntropyScore: 0.04706,
						Sample: []string{"200", "500"},
					},
				},
				Owners: []analyze.OwnerCount{{Owner: "payments", Series: 700}, {Owner: "", Series: 300}},
			},
			{
				Name: "app_queue_depth", Series: 120, Observed: 120, Complete: true,
				Labels: []analyze.LabelStats{
					{
						Name: "queue", Series: 120, Distinct: 250_000, DistinctExact: false, Exact: false,
						Top:         []source.ValueCount{{Value: "emails", Series: 60}},
						EntropyBits: 1.5, EntropyScore: 0.2171,
						Sample: []string{"emails", "invoices", "webhooks"},
					},
				},
				Owners: []analyze.OwnerCount{{Owner: "platform", Series: 120}},
			},
			{
				Name: "app_truncated", Series: 40, Observed: 10, Complete: false,
				Owners: []analyze.OwnerCount{{Owner: "payments", Series: 10}},
			},
		},
	}
}

func input() Input {
	return Input{
		ToolVersion: "v1.2.3",
		Now:         time.Date(2026, 11, 14, 9, 30, 0, 0, time.FixedZone("CET", 3600)),
		SourceType:  "prom-api",
		Target:      "http://prometheus.example:9090",
		Stats: source.Stats{
			Backend: "prometheus", BackendVersion: "3.16.0", TotalSeries: 2000,
			MetricTypes: map[string]string{"app_requests_total": source.TypeCounter, "not_analysed": source.TypeGauge},
			Warnings:    []string{"metric \"x\": boom"},
		},
		Snapshot:       snapshot(),
		Estimator:      linear{rate: 0.01},
		Currency:       "USD",
		PricingVersion: 1,
		PricingUpdated: "2026-11-14",
		Heuristics:     heuristics.Options{},
		Warnings:       []string{"extra warning"},
	}
}

func TestBuild_Summary(t *testing.T) {
	r := Build(input())

	want := Summary{
		TotalSeries: 2000, AnalyzedSeries: 1160, AnalyzedMetrics: 3,
		Findings: 1, EstimatedMonthlyCostUSD: 11.6, TotalEstimatedMonthlyCostUSD: 20,
	}
	if r.Summary != want {
		t.Errorf("summary = %+v, want %+v", r.Summary, want)
	}
	if r.SchemaVersion != "1" || r.Tool != (Tool{Name: "cardinalityd", Version: "v1.2.3"}) {
		t.Errorf("identity = %q %+v", r.SchemaVersion, r.Tool)
	}
	if r.GeneratedAt != "2026-11-14T08:30:00Z" {
		t.Errorf("generated_at = %q, want UTC RFC 3339", r.GeneratedAt)
	}
	wantSource := Source{Type: "prom-api", Target: "http://prometheus.example:9090", Backend: "prometheus", BackendVersion: "3.16.0"}
	if r.Source != wantSource {
		t.Errorf("source = %+v, want %+v", r.Source, wantSource)
	}
	wantPricing := Pricing{Provider: "test-provider", Unit: "active series", Currency: "USD", DataVersion: 1, DataUpdated: "2026-11-14"}
	if r.Pricing != wantPricing {
		t.Errorf("pricing = %+v, want %+v", r.Pricing, wantPricing)
	}
	if got := strings.Join(r.Warnings, "|"); got != "metric \"x\": boom|extra warning" {
		t.Errorf("warnings = %q: source warnings must come first", got)
	}
}

func TestBuild_MetricsAndLabels(t *testing.T) {
	r := Build(input())

	m := r.Metrics[0]
	if m.Name != "app_requests_total" || m.Series != 1000 || m.Share != 0.5 || !m.Complete || m.EstimatedMonthlyCostUSD != 10 {
		t.Errorf("metric[0] = %+v", m)
	}
	l := m.Labels[0]
	if l.Name != "request_id" || l.DistinctValues != 1000 || l.Series != 1000 || !l.DistinctValuesExact || !l.DistributionExact {
		t.Errorf("label[0] = %+v", l)
	}
	if l.EntropyBits != 9.9658 || l.EntropyScore != 1 {
		t.Errorf("entropy = %v/%v, want rounded to 4 decimals", l.EntropyBits, l.EntropyScore)
	}
	if got := m.Labels[1].TopValues[0]; got != (Value{Value: "200", Series: 900, Share: 0.9}) {
		t.Errorf("top value = %+v", got)
	}
	if got := r.Metrics[1].Labels[0]; got.DistinctValuesExact || got.DistributionExact || got.DistinctValues != 250_000 {
		t.Errorf("estimated label = %+v, want both exactness flags false", got)
	}
	if r.Metrics[2].Complete {
		t.Error("truncated metric must be reported as incomplete")
	}
	if m.Type != source.TypeCounter || r.Metrics[1].Type != "" {
		t.Errorf("types = %q, %q; want counter, then unknown", m.Type, r.Metrics[1].Type)
	}
	if r.Metrics[2].Labels == nil {
		t.Error("labels must encode as [] rather than null")
	}
}

func TestBuild_Findings(t *testing.T) {
	r := Build(input())

	if len(r.Findings) != 1 {
		t.Fatalf("findings = %d, want 1: %+v", len(r.Findings), r.Findings)
	}
	f := r.Findings[0]
	if f.Metric != "app_requests_total" || f.Label != "request_id" || f.Name != heuristics.UUID {
		t.Errorf("finding = %+v", f)
	}
	if f.Confidence <= 0.5 || f.Confidence >= 1 || f.MatchRatio != 1 || f.DistinctValues != 1000 {
		t.Errorf("finding numbers = %+v", f)
	}
	if len(f.Examples) == 0 || f.Reason == "" {
		t.Errorf("finding lacks evidence: %+v", f)
	}
	if f.SuggestedFix.Action != string(heuristics.ActionDropLabel) || f.SuggestedFix.Recommendation == "" {
		t.Errorf("fix = %+v", f.SuggestedFix)
	}
	if len(f.SuggestedFix.Options) < 2 {
		t.Fatalf("fix options = %d, want the label fix and the drop-metric fallback", len(f.SuggestedFix.Options))
	}
	if len(f.SuggestedFix.Options[0].Relabel) == 0 {
		t.Error("first fix option carries no relabel rule")
	}
}

func TestBuild_FindingsHonourHeuristicOptions(t *testing.T) {
	in := input()
	in.Heuristics = heuristics.Options{IgnoreLabels: []string{"request_id"}}

	r := Build(in)

	if len(r.Findings) != 0 || r.Summary.Findings != 0 {
		t.Errorf("findings = %+v, want none for an ignored label", r.Findings)
	}
	if r.Findings == nil {
		t.Error("findings must encode as [] rather than null")
	}
}

func TestBuild_NoRelabelKeepsTheAdviceAndDropsTheRules(t *testing.T) {
	in := input()
	in.SourceType = "otlp"
	in.NoRelabel = true

	r := Build(in)

	if len(r.Findings) != 1 {
		t.Fatalf("findings = %+v", r.Findings)
	}
	fix := r.Findings[0].SuggestedFix
	if fix.Options == nil || len(fix.Options) != 0 {
		t.Errorf("options = %#v, want an empty array", fix.Options)
	}
	if fix.Action != string(heuristics.ActionDropLabel) || fix.Recommendation == "" {
		t.Errorf("fix = %+v, want the action and the recommendation kept", fix)
	}
	var buf bytes.Buffer
	if err := output.WriteJSON(&buf, r); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(buf.Bytes(), []byte(`"options": []`)) {
		t.Errorf("JSON lacks an empty options array:\n%s", buf.Bytes())
	}
	validate(t, buf.Bytes())
}

func TestSchema_RelabelRulesOnlyForPrometheusSources(t *testing.T) {
	in := input()
	in.SourceType = "otlp"
	var buf bytes.Buffer
	if err := output.WriteJSON(&buf, Build(in)); err != nil {
		t.Fatal(err)
	}

	if err := validateErr(t, buf.Bytes()); err == nil {
		t.Error("schema accepted relabel rules on an otlp report")
	}
}

func TestTables_WithoutRelabelRulesPointToTheRecommendations(t *testing.T) {
	in := input()
	in.NoRelabel = true
	r := Build(in)

	for name, write := range map[string]func(*bytes.Buffer) error{
		"analyze": func(b *bytes.Buffer) error { return WriteAnalyze(b, r, 0) },
		"top":     func(b *bytes.Buffer) error { return WriteTop(b, r, 0) },
	} {
		var buf bytes.Buffer
		if err := write(&buf); err != nil {
			t.Fatal(err)
		}
		out := buf.String()
		if strings.Contains(out, "cardinalityd fix") || !strings.Contains(out, "suggested_fix.recommendation") {
			t.Errorf("%s: footer must point to the recommendations, not to fix:\n%s", name, out)
		}
	}
}

func TestBuild_Owners(t *testing.T) {
	r := Build(input())

	want := []Owner{
		{Owner: "payments", Series: 710, Share: 0.612069, EstimatedMonthlyCostUSD: 7.1},
		{Owner: "", Series: 300, Share: 0.258621, EstimatedMonthlyCostUSD: 3},
		{Owner: "platform", Series: 120, Share: 0.103448, EstimatedMonthlyCostUSD: 1.2},
	}
	if len(r.Owners) != len(want) {
		t.Fatalf("owners = %+v", r.Owners)
	}
	for i := range want {
		if r.Owners[i] != want[i] {
			t.Errorf("owners[%d] = %+v, want %+v", i, r.Owners[i], want[i])
		}
	}
	if got := r.Metrics[0].Owners; len(got) != 2 || got[0] != (OwnerSeries{Owner: "payments", Series: 700}) {
		t.Errorf("metric owners = %+v", got)
	}
}

func TestBuild_NoOwnersWithoutAttribution(t *testing.T) {
	in := input()
	for i := range in.Snapshot.Metrics {
		in.Snapshot.Metrics[i].Owners = nil
	}

	r := Build(in)

	if r.Owners != nil || r.Metrics[0].Owners != nil {
		t.Errorf("owners present without attribution: %+v", r.Owners)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(`"owners"`)) {
		t.Error("the owners key must be omitted without attribution")
	}
}

func TestBuild_TotalNeverBelowAnalyzed(t *testing.T) {
	in := input()
	in.Stats.TotalSeries = 5 // a backend total that lags behind the stream

	r := Build(in)

	if r.Summary.TotalSeries != 1160 || r.Summary.TotalEstimatedMonthlyCostUSD != r.Summary.EstimatedMonthlyCostUSD {
		t.Errorf("total = %d at %v, want the analyzed 1160 at the analyzed cost", r.Summary.TotalSeries, r.Summary.TotalEstimatedMonthlyCostUSD)
	}
	for _, m := range r.Metrics {
		if m.Share > 1 {
			t.Errorf("share of %s = %v, must not exceed 1", m.Name, m.Share)
		}
	}
}

func TestBuild_TotalsDoNotWrapAround(t *testing.T) {
	in := input()
	in.Snapshot.Metrics[0].Series = math.MaxUint64 - 10
	in.Snapshot.Series = math.MaxUint64 - 10

	r := Build(in)

	if r.Summary.AnalyzedSeries != math.MaxUint64 || r.Summary.TotalSeries != math.MaxUint64 {
		t.Errorf("summary = %+v: a total must not be smaller than one of its parts", r.Summary)
	}
}

func TestBuild_EmptySnapshot(t *testing.T) {
	in := input()
	in.Snapshot = analyze.Snapshot{}
	in.Stats = source.Stats{}
	in.Warnings = nil

	r := Build(in)

	if r.Summary != (Summary{}) {
		t.Errorf("summary = %+v, want zero", r.Summary)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"metrics":[]`, `"findings":[]`, `"warnings":[]`} {
		if !bytes.Contains(data, []byte(key)) {
			t.Errorf("JSON lacks %s: %s", key, data)
		}
	}
	validate(t, data)
}

func TestBuild_IsPure(t *testing.T) {
	a, err := json.Marshal(Build(input()))
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(Build(input()))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Error("two builds of the same input differ")
	}
}

func TestSortFindings(t *testing.T) {
	f := []Finding{
		{Metric: "b", Label: "x", Name: "uuid", Confidence: 0.9, DistinctValues: 10},
		{Metric: "a", Label: "y", Name: "uuid", Confidence: 0.9, DistinctValues: 10},
		{Metric: "a", Label: "x", Name: "uuid", Confidence: 0.9, DistinctValues: 10},
		{Metric: "a", Label: "x", Name: "hex-id", Confidence: 0.9, DistinctValues: 10},
		{Metric: "z", Label: "z", Name: "uuid", Confidence: 0.9, DistinctValues: 500},
		{Metric: "z", Label: "z", Name: "uuid", Confidence: 0.95, DistinctValues: 1},
	}

	sortFindings(f)

	got := make([]string, 0, len(f))
	for _, x := range f {
		got = append(got, x.Metric+"/"+x.Label+"/"+x.Name)
	}
	want := "z/z/uuid z/z/uuid a/x/hex-id a/x/uuid a/y/uuid b/x/uuid"
	if strings.Join(got, " ") != want {
		t.Errorf("order = %v, want %s", got, want)
	}
	if f[0].Confidence != 0.95 || f[1].DistinctValues != 500 {
		t.Errorf("confidence must rank before distinct values: %+v", f[:2])
	}
}

func TestSuggestions(t *testing.T) {
	r := Build(input())

	s := Suggestions(r, "app_requests_total")
	if len(s) != 1 || s[0].Label != "request_id" || s[0].Heuristic != heuristics.UUID {
		t.Fatalf("suggestions = %+v", s)
	}
	if len(s[0].Options) < 2 || s[0].Recommendation == "" {
		t.Errorf("suggestion lost its content: %+v", s[0])
	}
	if got := Suggestions(r, "app_queue_depth"); got == nil || len(got) != 0 {
		t.Errorf("suggestions for a clean metric = %#v, want empty non-nil", got)
	}
}

func TestRounding(t *testing.T) {
	tests := []struct {
		name string
		got  float64
		want float64
	}{
		{"ratio of nothing", ratio(5, 0), 0},
		{"ratio clamps", ratio(7, 5), 1},
		{"ratio rounds to 6 decimals", ratio(1, 3), 0.333333},
		{"money keeps sub-cent amounts", money(0.00804), 0.008},
		{"money rejects NaN", money(nan()), 0},
		{"money rejects negatives", money(-1), 0},
		{"round rejects Inf", round(inf(), 2), 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Errorf("got %v, want %v", tt.got, tt.want)
			}
		})
	}
}

func nan() float64 { var z float64; return z / z }
func inf() float64 { var z float64; return 1 / z }

func TestJSON_MatchesSchemaAndGolden(t *testing.T) {
	var buf bytes.Buffer
	if err := output.WriteJSON(&buf, Build(input())); err != nil {
		t.Fatal(err)
	}

	validate(t, buf.Bytes())
	golden(t, "report.golden.json", buf.Bytes())
}

func TestSchema_RejectsContractViolations(t *testing.T) {
	var buf bytes.Buffer
	if err := output.WriteJSON(&buf, Build(input())); err != nil {
		t.Fatal(err)
	}
	valid := buf.String()

	tests := []struct {
		name    string
		old     string
		replace string
	}{
		{"wrong schema version", `"schema_version": "1"`, `"schema_version": "2"`},
		{"unknown top-level field", `"schema_version": "1"`, `"schema_version": "1", "surprise": true`},
		{"unknown finding name", `"name": "uuid"`, `"name": "vibes"`},
		{"unknown source type", `"type": "prom-api"`, `"type": "carrier-pigeon"`},
		{"negative series", `"total_series": 2000`, `"total_series": -1`},
		{"share above one", `"share": 0.5`, `"share": 1.5`},
		{"unknown metric type", `"type": "counter"`, `"type": "untyped"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !strings.Contains(valid, tt.old) {
				t.Fatalf("test is stale: %q not in the document", tt.old)
			}
			doc := strings.Replace(valid, tt.old, tt.replace, 1)
			if err := validateErr(t, []byte(doc)); err == nil {
				t.Error("schema accepted an invalid document")
			}
		})
	}
}

func TestWriteAnalyze_Golden(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteAnalyze(&buf, Build(input()), 0); err != nil {
		t.Fatal(err)
	}
	golden(t, "analyze.golden.txt", buf.Bytes())
}

func TestWriteTop_Golden(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteTop(&buf, Build(input()), 0); err != nil {
		t.Fatal(err)
	}
	golden(t, "top.golden.txt", buf.Bytes())
}

func TestWriteTop_LimitsRows(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteTop(&buf, Build(input()), 2); err != nil {
		t.Fatal(err)
	}

	out := buf.String()
	if strings.Contains(out, "app_truncated") {
		t.Error("the third metric must not be ranked with rows=2")
	}
	if !strings.Contains(out, "… 1 more metric not shown") {
		t.Errorf("missing the hidden-rows note:\n%s", out)
	}
}

func TestWriteAnalyze_LimitsRows(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteAnalyze(&buf, Build(input()), 1); err != nil {
		t.Fatal(err)
	}

	out := buf.String()
	if strings.Contains(out, "#2 ") || strings.Contains(out, "app_queue_depth") {
		t.Errorf("only the first metric must be detailed with rows=1:\n%s", out)
	}
	if !strings.Contains(out, "… 2 more metrics not shown") {
		t.Errorf("missing the hidden-rows note:\n%s", out)
	}
	if !strings.Contains(out, "Findings: 1") || !strings.Contains(out, "request_id") {
		t.Errorf("findings must still be listed in full:\n%s", out)
	}
}

func TestTables_MarkEstimatedDistinctCounts(t *testing.T) {
	in := input()
	// The queue label is sketched; give it values that produce a finding.
	in.Snapshot.Metrics[1].Labels[0].Sample = uuidSample()
	in.Snapshot.Metrics[1].Labels[0].Series = 250_000
	r := Build(in)

	var found *Finding
	for i := range r.Findings {
		if r.Findings[i].Label == "queue" {
			found = &r.Findings[i]
		}
	}
	if found == nil {
		t.Fatalf("no finding on the sketched label: %+v", r.Findings)
	}
	if found.DistinctValuesExact {
		t.Error("the finding claims an exact count for a sketched label")
	}
	var buf bytes.Buffer
	if err := WriteTop(&buf, r, 0); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "~250,000") {
		t.Errorf("the estimate is not marked in the table:\n%s", buf.String())
	}
}

func TestTables_NeutraliseHostileText(t *testing.T) {
	in := input()
	hostile := "evil\x1b[31m\nINJECTED\r\u202e"
	in.Target = hostile
	in.Stats.BackendVersion = hostile
	in.Stats.Warnings = []string{hostile}
	in.Snapshot.Metrics[0].Name = hostile
	in.Snapshot.Metrics[0].Labels[0].Name = hostile
	in.Snapshot.Metrics[0].Labels[1].Top[0].Value = hostile
	in.Snapshot.Metrics[0].Owners[0].Owner = hostile
	in.Stats.MetricTypes = map[string]string{hostile: hostile}
	r := Build(in)

	for name, write := range map[string]func(*bytes.Buffer) error{
		"analyze": func(b *bytes.Buffer) error { return WriteAnalyze(b, r, 0) },
		"top":     func(b *bytes.Buffer) error { return WriteTop(b, r, 0) },
	} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := write(&buf); err != nil {
				t.Fatal(err)
			}
			out := buf.String()
			for _, bad := range []string{"\x1b", "\r", "\u202e"} {
				if strings.Contains(out, bad) {
					t.Errorf("output contains raw %q", bad)
				}
			}
			for line := range strings.SplitSeq(out, "\n") {
				if strings.HasPrefix(line, "INJECTED") {
					t.Errorf("hostile text started a line of its own: %q", line)
				}
			}
		})
	}
}

func TestTables_EmptyReport(t *testing.T) {
	in := input()
	in.Snapshot = analyze.Snapshot{}
	in.Stats = source.Stats{}
	in.Warnings = nil
	r := Build(in)

	var analyzeOut, topOut bytes.Buffer
	if err := WriteAnalyze(&analyzeOut, r, 0); err != nil {
		t.Fatal(err)
	}
	if err := WriteTop(&topOut, r, 20); err != nil {
		t.Fatal(err)
	}

	for name, out := range map[string]string{"analyze": analyzeOut.String(), "top": topOut.String()} {
		if !strings.Contains(out, "Findings: 0") {
			t.Errorf("%s: missing header:\n%s", name, out)
		}
		if strings.Contains(out, "\nFINDINGS\n") || strings.Contains(out, "WARNINGS") || strings.Contains(out, "BY OWNER") {
			t.Errorf("%s: empty sections must be omitted:\n%s", name, out)
		}
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, os.ErrClosed }

func TestTables_ReportWriteErrors(t *testing.T) {
	r := Build(input())

	if err := WriteAnalyze(failingWriter{}, r, 0); err == nil {
		t.Error("WriteAnalyze swallowed the write error")
	}
	if err := WriteTop(failingWriter{}, r, 0); err == nil {
		t.Error("WriteTop swallowed the write error")
	}
}

func validate(t *testing.T, doc []byte) {
	t.Helper()
	if err := validateErr(t, doc); err != nil {
		t.Fatalf("document violates %s: %v\n%s", schemaPath, err, doc)
	}
}

func validateErr(t *testing.T, doc []byte) error {
	t.Helper()
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	schema, err := compiler.Compile(schemaPath)
	if err != nil {
		t.Fatalf("compile schema: %v", err)
	}
	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(doc))
	if err != nil {
		t.Fatalf("document is not JSON: %v", err)
	}
	return schema.Validate(instance)
}

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (run with -update to create it): %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the golden file; rerun with -update and review the diff.\n--- got ---\n%s\n--- want ---\n%s", name, got, want)
	}
}

func TestSource_Describe(t *testing.T) {
	tests := []struct {
		in   Source
		want string
	}{
		{Source{Type: "scrape", Target: "stdin"}, "scrape stdin"},
		{Source{Type: "prom-api", Target: "http://p:9090", Backend: "prometheus", BackendVersion: "3.16.0"}, "prom-api http://p:9090 (prometheus 3.16.0)"},
		{Source{Type: "prom-api", Target: "http://m", Backend: "mimir"}, "prom-api http://m (mimir)"},
	}
	for _, tt := range tests {
		if got := tt.in.Describe(); got != tt.want {
			t.Errorf("Describe(%+v) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
