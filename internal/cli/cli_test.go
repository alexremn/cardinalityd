package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/alexremn/cardinalityd/internal/fixtures"
	"github.com/alexremn/cardinalityd/internal/report"
)

var update = flag.Bool("update", false, "rewrite golden files")

const schemaPath = "../../schema/report.v1.schema.json"

var fixedNow = time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)

type result struct {
	code   int
	stdout string
	stderr string
}

// run executes the command line in-process with a fixed clock.
func run(t *testing.T, stdin string, env map[string]string, args ...string) result {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Execute(context.Background(), args, IO{
		Stdin:  strings.NewReader(stdin),
		Stdout: &stdout,
		Stderr: &stderr,
		Getenv: func(key string) string { return env[key] },
		Now:    func() time.Time { return fixedNow },
	})
	return result{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// mustRun fails the test unless the command succeeds.
func mustRun(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	got := run(t, stdin, nil, args...)
	if got.code != ExitOK {
		t.Fatalf("%v: exit %d\nstderr: %s", args, got.code, got.stderr)
	}
	if got.stderr != "" {
		t.Errorf("%v: unexpected stderr: %s", args, got.stderr)
	}
	return got.stdout
}

func fixture(t *testing.T, scale int) (string, fixtures.Truth) {
	t.Helper()
	var buf bytes.Buffer
	truth, err := fixtures.Generate(&buf, fixtures.Spec{Seed: 1, Scale: scale})
	if err != nil {
		t.Fatal(err)
	}
	return buf.String(), truth
}

func decode(t *testing.T, doc string) report.Report {
	t.Helper()
	validate(t, doc)
	var r report.Report
	dec := json.NewDecoder(strings.NewReader(doc))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		t.Fatalf("decode report: %v\n%s", err, doc)
	}
	return r
}

func validate(t *testing.T, doc string) {
	t.Helper()
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	schema, err := compiler.Compile(schemaPath)
	if err != nil {
		t.Fatalf("compile schema: %v", err)
	}
	instance, err := jsonschema.UnmarshalJSON(strings.NewReader(doc))
	if err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, doc)
	}
	if err := schema.Validate(instance); err != nil {
		t.Fatalf("output violates the published schema: %v", err)
	}
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (run with -update to create it): %v", err)
	}
	if got != string(want) {
		t.Errorf("%s differs from the golden file; rerun with -update and review the diff.\n--- got ---\n%s", name, got)
	}
}

func metricByName(r report.Report, name string) (report.Metric, bool) {
	for _, m := range r.Metrics {
		if m.Name == name {
			return m, true
		}
	}
	return report.Metric{}, false
}

// assertTruth checks a report against what the fixture generator says it
// wrote: series per metric, distinct values per label, and exactly the
// expected finding on each exploding label and none anywhere else.
func assertTruth(t *testing.T, r report.Report, truth fixtures.Truth) {
	t.Helper()
	if len(r.Metrics) != len(truth.Metrics) {
		t.Errorf("metrics = %d, want %d", len(r.Metrics), len(truth.Metrics))
	}
	for _, want := range truth.Metrics {
		got, ok := metricByName(r, want.Name)
		if !ok {
			t.Errorf("metric %s is missing", want.Name)
			continue
		}
		if got.Series != uint64(want.Series) || !got.Complete {
			t.Errorf("%s: series = %d complete = %v, want %d complete", want.Name, got.Series, got.Complete, want.Series)
		}
		if len(got.Labels) != len(want.Labels) {
			t.Errorf("%s: labels = %d, want %d", want.Name, len(got.Labels), len(want.Labels))
		}
		for _, wantLabel := range want.Labels {
			found := false
			for _, gotLabel := range got.Labels {
				if gotLabel.Name != wantLabel.Name {
					continue
				}
				found = true
				if gotLabel.DistinctValues != uint64(wantLabel.Distinct) {
					t.Errorf("%s{%s}: distinct = %d, want %d", want.Name, wantLabel.Name, gotLabel.DistinctValues, wantLabel.Distinct)
				}
			}
			if !found {
				t.Errorf("%s: label %s is missing", want.Name, wantLabel.Name)
			}
		}
	}
	assertFindings(t, r, truth)
}

func assertFindings(t *testing.T, r report.Report, truth fixtures.Truth) {
	t.Helper()
	want := expectedFindings(truth)
	got := map[string]string{}
	for i := range r.Findings {
		f := &r.Findings[i]
		key := f.Metric + "/" + f.Label
		if previous, dup := got[key]; dup {
			t.Errorf("%s: two findings (%s and %s), want one", key, previous, f.Name)
		}
		got[key] = f.Name
	}
	for key, heuristic := range want {
		if got[key] != heuristic {
			t.Errorf("%s: finding = %q, want %q", key, got[key], heuristic)
		}
	}
	for key, heuristic := range got {
		if _, expected := want[key]; !expected {
			t.Errorf("%s: false positive %q on a healthy label", key, heuristic)
		}
	}
	if r.Summary.Findings != len(r.Findings) {
		t.Errorf("summary.findings = %d, want %d", r.Summary.Findings, len(r.Findings))
	}
}

// expectedFindings lists the finding each exploding label must get. A label
// with a single value adds no series and is never flagged, so a fixture of
// scale 1 expects nothing.
func expectedFindings(truth fixtures.Truth) map[string]string {
	want := map[string]string{}
	for _, m := range truth.Metrics {
		if m.Heuristic == "" {
			continue
		}
		for _, l := range m.Labels {
			if l.Name == m.ExplodingLabel && l.Distinct >= 2 {
				want[m.Name+"/"+m.ExplodingLabel] = m.Heuristic
			}
		}
	}
	return want
}

func TestAnalyze_ScrapeGolden(t *testing.T) {
	text, _ := fixture(t, 30)

	table := mustRun(t, text, "analyze", "--source", "scrape", "--target", "-")
	doc := mustRun(t, text, "analyze", "--source", "scrape", "--target", "-", "--format", "json")

	golden(t, "analyze_scrape.golden.txt", table)
	validate(t, doc)
	golden(t, "analyze_scrape.golden.json", doc)
}

func TestTop_ScrapeGolden(t *testing.T) {
	text, _ := fixture(t, 30)

	table := mustRun(t, text, "top", "--source", "scrape", "--target", "-", "--limit", "8")

	golden(t, "top_scrape.golden.txt", table)
}

func TestFix_Golden(t *testing.T) {
	text, _ := fixture(t, 30)
	tests := []struct {
		golden string
		metric string
	}{
		{"fix_drop_label.golden.yaml", "fixture_uuid_requests_total"},
		{"fix_normalize_label.golden.yaml", "fixture_path_requests_total"},
		{"fix_no_findings.golden.yaml", "fixture_http_requests_total"},
	}
	for _, tt := range tests {
		t.Run(tt.metric, func(t *testing.T) {
			out := mustRun(t, text, "fix", tt.metric, "--source", "scrape", "--target", "-")
			golden(t, tt.golden, out)
		})
	}
}

func TestAnalyze_ScrapeMatchesFixtureTruth(t *testing.T) {
	// Scale 2 is what a CI scrape of a fresh process looks like: an unbounded
	// label must be caught as soon as it has a second value. Scale 1 must
	// stay silent, because one value proves nothing.
	for _, scale := range []int{1, 2, 30, 1000} {
		t.Run(fmt.Sprintf("scale=%d", scale), func(t *testing.T) {
			text, truth := fixture(t, scale)

			r := decode(t, mustRun(t, text, "analyze", "--source", "scrape", "--target", "-", "--format", "json"))

			assertTruth(t, r, truth)
			if wantFindings := map[int]int{1: 0, 2: 7, 30: 7, 1000: 7}[scale]; len(r.Findings) != wantFindings {
				t.Errorf("findings = %d, want %d", len(r.Findings), wantFindings)
			}
			if r.Summary.TotalSeries != uint64(truth.Series) || r.Summary.AnalyzedSeries != uint64(truth.Series) {
				t.Errorf("summary = %+v, want %d series", r.Summary, truth.Series)
			}
			if r.Source.Type != "scrape" || r.Source.Target != "stdin" {
				t.Errorf("source = %+v", r.Source)
			}
		})
	}
}

func TestAnalyze_SketchModeStaysCloseToTruth(t *testing.T) {
	text, truth := fixture(t, 3000)

	r := decode(t, mustRun(t, text, "analyze", "--source", "scrape", "--target", "-", "--format", "json", "--exact-limit", "500"))

	for _, want := range truth.Metrics {
		if want.ExplodingLabel == "" {
			continue
		}
		got, _ := metricByName(r, want.Name)
		for _, l := range got.Labels {
			if l.Name != want.ExplodingLabel {
				continue
			}
			if l.DistinctValuesExact || l.DistributionExact {
				t.Errorf("%s{%s}: exact with 3000 values over a limit of 500", want.Name, l.Name)
			}
			if diff := float64(l.DistinctValues) - 3000; diff < -90 || diff > 90 {
				t.Errorf("%s{%s}: estimated %d distinct values, want 3000 ±3%%", want.Name, l.Name, l.DistinctValues)
			}
			if l.EntropyScore < 0.95 {
				t.Errorf("%s{%s}: entropy score %v, want near 1 for one value per series", want.Name, l.Name, l.EntropyScore)
			}
		}
	}
	assertFindings(t, r, truth)
}

func TestAnalyze_FileAndURLTargets(t *testing.T) {
	text, truth := fixture(t, 5)
	path := filepath.Join(t.TempDir(), "metrics.prom")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		fmt.Fprint(w, text)
	}))
	defer server.Close()

	for _, target := range []string{path, server.URL + "/metrics?token=hunter2"} {
		r := decode(t, mustRun(t, "", "analyze", "--source", "scrape", "--target", target, "--format", "json"))

		assertTruth(t, r, truth)
		if strings.Contains(r.Source.Target, "hunter2") {
			t.Errorf("target %q leaks the query string", r.Source.Target)
		}
	}
}

func TestAnalyze_ScrapeSelection(t *testing.T) {
	text, truth := fixture(t, 30)
	base := []string{"analyze", "--source", "scrape", "--target", "-", "--format", "json"}

	t.Run("limit keeps the largest metrics", func(t *testing.T) {
		r := decode(t, mustRun(t, text, append(base, "--limit", "3")...))

		if len(r.Metrics) != 3 || r.Metrics[0].Name != "fixture_http_requests_total" {
			t.Fatalf("metrics = %+v", r.Metrics)
		}
		if r.Summary.TotalSeries != uint64(truth.Series) || r.Summary.AnalyzedSeries >= r.Summary.TotalSeries {
			t.Errorf("summary = %+v: total must still cover the whole scrape", r.Summary)
		}
	})
	t.Run("limit zero keeps everything", func(t *testing.T) {
		r := decode(t, mustRun(t, text, append(base, "--limit", "0")...))

		if len(r.Metrics) != len(truth.Metrics) {
			t.Errorf("metrics = %d, want %d", len(r.Metrics), len(truth.Metrics))
		}
	})
	t.Run("metric selects by name", func(t *testing.T) {
		r := decode(t, mustRun(t, text, append(base, "--metric", "fixture_queue_depth", "--metric", "fixture_uuid_requests_total")...))

		if len(r.Metrics) != 2 || r.Summary.AnalyzedSeries != 38 {
			t.Fatalf("metrics = %d, analyzed = %d, want 2 metrics with 38 series", len(r.Metrics), r.Summary.AnalyzedSeries)
		}
		if r.Summary.TotalSeries != uint64(truth.Series) {
			t.Errorf("total = %d, want the whole scrape (%d)", r.Summary.TotalSeries, truth.Series)
		}
		if len(r.Findings) != 1 || r.Findings[0].Metric != "fixture_uuid_requests_total" {
			t.Errorf("findings = %+v", r.Findings)
		}
	})
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
