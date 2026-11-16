package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/alexremn/cardinalityd/internal/diff"
	"github.com/alexremn/cardinalityd/internal/fixtures"
	"github.com/alexremn/cardinalityd/internal/report"
)

const diffSchemaPath = "../../schema/diff.v1.schema.json"

// validateSchema is validate for any published schema.
func validateSchema(t *testing.T, schemaFile, doc string) {
	t.Helper()
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	schema, err := compiler.Compile(schemaFile)
	if err != nil {
		t.Fatalf("compile schema: %v", err)
	}
	instance, err := jsonschema.UnmarshalJSON(strings.NewReader(doc))
	if err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, doc)
	}
	if err := schema.Validate(instance); err != nil {
		t.Fatalf("output violates %s: %v", schemaFile, err)
	}
}

// fixtureReport analyses a generated exposition and returns the report's
// JSON with the truth.
func fixtureReport(t *testing.T, spec fixtures.Spec) (string, fixtures.Truth) {
	t.Helper()
	var buf bytes.Buffer
	truth, err := fixtures.Generate(&buf, spec)
	if err != nil {
		t.Fatal(err)
	}
	return mustRun(t, buf.String(), "analyze", "--source", "scrape", "--target", "-", "--format", "json"), truth
}

// reportFiles writes the reports of the plain and the mutated fixture.
func reportFiles(t *testing.T) (base, head string, truth fixtures.Truth) {
	t.Helper()
	dir := t.TempDir()
	base, head = filepath.Join(dir, "base.json"), filepath.Join(dir, "head.json")
	baseDoc, _ := fixtureReport(t, fixtures.Spec{Seed: 1, Scale: 30})
	headDoc, truth := fixtureReport(t, fixtures.Spec{Seed: 1, Scale: 30, Mutate: true})
	writeFile(t, base, baseDoc)
	writeFile(t, head, headDoc)
	return base, head, truth
}

func decodeDiff(t *testing.T, doc string) diff.Result {
	t.Helper()
	validateSchema(t, diffSchemaPath, doc)
	var r diff.Result
	dec := json.NewDecoder(strings.NewReader(doc))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		t.Fatalf("decode diff: %v\n%s", err, doc)
	}
	return r
}

func TestAnalyze_FlagsEveryMutation(t *testing.T) {
	doc, truth := fixtureReport(t, fixtures.Spec{Seed: 1, Scale: 30, Mutate: true})
	r := decode(t, doc)

	for _, m := range truth.Mutations {
		if !slices.ContainsFunc(r.Findings, func(f report.Finding) bool {
			return f.Metric == m.Metric && f.Label == m.Label && f.Name == m.Heuristic
		}) {
			t.Errorf("no %s finding on %s{%s}", m.Heuristic, m.Metric, m.Label)
		}
	}
	if len(truth.Mutations) != 7 || len(r.Findings) != 14 {
		t.Errorf("%d mutations, %d findings: want 7 mutations, flagged on top of the 7 exploding metrics", len(truth.Mutations), len(r.Findings))
	}
}

func TestDiff_MutatedFixtureGolden(t *testing.T) {
	base, head, truth := reportFiles(t)

	table := mustRun(t, "", "diff", base, head)
	doc := mustRun(t, "", "diff", base, head, "--format", "json")
	markdown := mustRun(t, "", "diff", base, head, "--format", "markdown")

	golden(t, "diff_mutated.golden.txt", table)
	golden(t, "diff_mutated.golden.json", doc)
	golden(t, "diff_mutated.golden.md", markdown)
	r := decodeDiff(t, doc)
	var addedLabels []fixtures.Mutation
	addedFindings := make([]fixtures.Mutation, 0, len(r.FindingsAdded))
	for _, m := range r.Metrics {
		if m.Status != diff.Changed || m.SeriesDelta != 0 {
			t.Errorf("metric %+v: a mutation changes a metric's labels, not its series", m)
		}
		for _, l := range m.Labels {
			if l.Status != diff.Added {
				t.Errorf("%s{%s} is %s, want added", m.Name, l.Name, l.Status)
			}
			addedLabels = append(addedLabels, fixtures.Mutation{Metric: m.Name, Label: l.Name})
		}
	}
	for _, f := range r.FindingsAdded {
		addedFindings = append(addedFindings, fixtures.Mutation{Metric: f.Metric, Label: f.Label, Heuristic: f.Name})
	}
	slices.SortFunc(addedLabels, compareMutations)
	slices.SortFunc(addedFindings, compareMutations)
	want := make([]fixtures.Mutation, 0, len(truth.Mutations))
	for _, m := range truth.Mutations {
		want = append(want, fixtures.Mutation{Metric: m.Metric, Label: m.Label})
	}
	if !reflect.DeepEqual(addedLabels, want) {
		t.Errorf("labels added = %+v, want the mutations %+v", addedLabels, want)
	}
	if !reflect.DeepEqual(addedFindings, truth.Mutations) || len(r.FindingsResolved) != 0 {
		t.Errorf("findings added = %+v, resolved = %+v, want the mutations %+v and none", addedFindings, r.FindingsResolved, truth.Mutations)
	}
}

func compareMutations(a, b fixtures.Mutation) int {
	return strings.Compare(a.Metric+"\x00"+a.Label, b.Metric+"\x00"+b.Label)
}

func TestDiff_IdenticalReportsChangeNothing(t *testing.T) {
	base, _, _ := reportFiles(t)

	table := mustRun(t, "", "diff", base, base)
	r := decodeDiff(t, mustRun(t, "", "diff", base, base, "--format", "json"))

	if !strings.Contains(table, "No metric, label or finding changed.") {
		t.Errorf("the table does not say that nothing changed:\n%s", table)
	}
	if want := (diff.Summary{MetricsUnchanged: 14}); r.Summary != want {
		t.Errorf("summary = %+v, want %+v", r.Summary, want)
	}
}

func TestDiff_ReadsEitherSideFromStdin(t *testing.T) {
	base, head, _ := reportFiles(t)
	want := mustRun(t, "", "diff", base, head)
	baseDoc, err := os.ReadFile(base)
	if err != nil {
		t.Fatal(err)
	}
	headDoc, err := os.ReadFile(head)
	if err != nil {
		t.Fatal(err)
	}

	if got := mustRun(t, string(baseDoc), "diff", "-", head); got != want {
		t.Errorf("base from stdin:\n%s", got)
	}
	if got := mustRun(t, string(headDoc), "diff", base, "-"); got != want {
		t.Errorf("head from stdin:\n%s", got)
	}
}

func TestDiff_LimitCutsTablesNotJSON(t *testing.T) {
	base, head, _ := reportFiles(t)

	for _, format := range []string{"table", "markdown"} {
		out := mustRun(t, "", "diff", base, head, "--format", format, "--limit", "1")

		for _, want := range []string{
			"… 2 more metrics not shown; `--format json` has all of them",
			"… 6 more findings not shown; `--format json` has all of them",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: lacks %q:\n%s", format, want, out)
			}
		}
		if all := mustRun(t, "", "diff", base, head, "--format", format, "--limit", "0"); strings.Contains(all, "not shown") {
			t.Errorf("%s --limit 0 cut something:\n%s", format, all)
		}
	}
	r := decodeDiff(t, mustRun(t, "", "diff", base, head, "--format", "json", "--limit", "1"))
	if len(r.Metrics) != 3 || len(r.FindingsAdded) != 7 {
		t.Errorf("JSON has %d metrics and %d findings, want all 3 and 7", len(r.Metrics), len(r.FindingsAdded))
	}
}

func TestDiff_JSONAlsoPrintsWarnings(t *testing.T) {
	base, head, _ := reportFiles(t)
	doc, err := os.ReadFile(head)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, head, strings.Replace(string(doc), `"type": "scrape"`, `"type": "otlp"`, 1))
	want := "warning: base and head were read from different kinds of source"

	got := runOK(t, "", "diff", base, head, "--format", "json")
	table := runOK(t, "", "diff", base, head)

	if !strings.HasPrefix(got.stderr, want) || len(decodeDiff(t, got.stdout).Warnings) != 1 {
		t.Errorf("stderr %q: with JSON on stdout the warning must also be printed", got.stderr)
	}
	if table.stderr != "" || !strings.Contains(table.stdout, "WARNINGS") {
		t.Errorf("table: stderr %q, stdout:\n%s", table.stderr, table.stdout)
	}
}

func TestDiff_Errors(t *testing.T) {
	base, _, _ := reportFiles(t)
	dir := t.TempDir()
	file := func(name, content string) string {
		path := filepath.Join(dir, name)
		writeFile(t, path, content)
		return path
	}
	baseDoc, err := os.ReadFile(base)
	if err != nil {
		t.Fatal(err)
	}
	diffDoc := file("diff.json", mustRun(t, "", "diff", base, base, "--format", "json"))
	missing := filepath.Join(dir, "missing.json")
	tests := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"one argument", []string{"diff", base}, ExitUsage, "accepts 2 arg(s)"},
		{"three arguments", []string{"diff", base, base, base}, ExitUsage, "accepts 2 arg(s)"},
		{"both from stdin", []string{"diff", "-", "-"}, ExitUsage, "only one of BASE and HEAD can be - (stdin)"},
		{"unknown format", []string{"diff", base, base, "--format", "github"}, ExitUsage, `unknown --format "github": use table, json or markdown`},
		{"negative limit", []string{"diff", base, base, "--limit", "-1"}, ExitUsage, "--limit must not be negative"},
		{"unknown flag", []string{"diff", base, base, "--strict"}, ExitUsage, "unknown flag: --strict"},
		{"a missing file", []string{"diff", base, missing}, ExitError, `read report "` + missing + `": no such file or directory`},
		{"JSON that is no report", []string{"diff", file("other.json", `{"name": "x"}`), base}, ExitError,
			`read report "` + filepath.Join(dir, "other.json") + `": not a cardinalityd report: "schema_version" is missing`},
		{"a diff result", []string{"diff", base, diffDoc}, ExitError,
			`read report "` + diffDoc + `": this is a cardinalityd diff result, not a report`},
		{"a check result", []string{"diff", file("check.json", `{"schema_version": "1", "kind": "check"}`), base}, ExitError,
			"this is a cardinalityd check result, not a report"},
		{"a later schema version", []string{"diff", base, file("v2.json", strings.Replace(string(baseDoc), `"schema_version": "1"`, `"schema_version": "2"`, 1))},
			ExitError, `report schema version "2" is not supported: this cardinalityd reads version 1`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := run(t, "", nil, tt.args...)

			if got.code != tt.code || !strings.Contains(got.stderr, tt.want) {
				t.Errorf("exit %d, stderr %q; want exit %d and %q", got.code, got.stderr, tt.code, tt.want)
			}
			if got.stdout != "" {
				t.Errorf("stdout = %q, want nothing on failure", got.stdout)
			}
		})
	}
}

func TestDiff_Help(t *testing.T) {
	help := run(t, "", nil, "diff", "--help").stdout
	root := run(t, "", nil, "--help").stdout

	for _, want := range []string{"diff BASE.json HEAD.json", "--format", "--limit", "markdown", "analyze --source", "--format json > head.json"} {
		if !strings.Contains(help, want) {
			t.Errorf("diff --help lacks %q:\n%s", want, help)
		}
	}
	if !strings.Contains(root, "diff ") {
		t.Errorf("the root help does not list diff:\n%s", root)
	}
}
