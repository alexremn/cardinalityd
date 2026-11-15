//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alexremn/cardinalityd/internal/cli"
	"github.com/alexremn/cardinalityd/internal/fixtures"
	"github.com/alexremn/cardinalityd/internal/report"
)

// TestOTLPCollectorFile checks the tool against what a real OpenTelemetry
// Collector wrote while its prometheus receiver scraped the fixture
// (demo/otelcol.yaml). E2E_OTLP_FILE names the file; E2E_SEED and E2E_SCALE
// the fixture.
func TestOTLPCollectorFile(t *testing.T) {
	// A missing variable fails, as in e2e_test.go: skipping would let a
	// misconfigured run pass without checking the OTLP path.
	path := os.Getenv("E2E_OTLP_FILE")
	if path == "" {
		t.Fatal("E2E_OTLP_FILE is not set: run these tests through demo/e2e.sh, " +
			"or point it at the output of the Collector's file exporter")
	}
	want := otlpTruth(t)

	r := otlpAnalyze(t, path)

	if r.Source.Type != "otlp" {
		t.Errorf("source = %+v", r.Source)
	}
	got := map[string]report.Metric{}
	for _, m := range r.Metrics {
		got[m.Name] = m
	}
	for _, wm := range want.Metrics {
		if family, ok := histogramPart(want, wm.Name); ok {
			// The receiver makes one histogram metric of _bucket, _sum and
			// _count, with one series per label set of _count.
			if wm.Name == family+"_count" && got[family].Series != uint64(wm.Series) {
				t.Errorf("%s: series = %d, want %d", family, got[family].Series, wm.Series)
			}
			continue
		}
		gm, ok := got[wm.Name]
		if !ok {
			t.Errorf("metric %s is missing", wm.Name)
			continue
		}
		if gm.Series != uint64(wm.Series) || !gm.Complete {
			t.Errorf("%s: series = %d complete = %v, want %d complete", wm.Name, gm.Series, gm.Complete, wm.Series)
		}
		for _, wl := range wm.Labels {
			if gl := otlpLabel(gm, wl.Name); gl.DistinctValues != uint64(wl.Distinct) {
				t.Errorf("%s{%s}: distinct = %d, want %d", wm.Name, wl.Name, gl.DistinctValues, wl.Distinct)
			}
		}
	}
	assertOTLPFindings(t, r, want)
}

func otlpTruth(t *testing.T) fixtures.Truth {
	t.Helper()
	seed, err := strconv.ParseUint(os.Getenv("E2E_SEED"), 10, 64)
	if err != nil {
		t.Fatalf("E2E_SEED: %v", err)
	}
	scale, err := strconv.Atoi(os.Getenv("E2E_SCALE"))
	if err != nil {
		t.Fatalf("E2E_SCALE: %v", err)
	}
	truth, err := fixtures.Generate(io.Discard, fixtures.Spec{Seed: seed, Scale: scale})
	if err != nil {
		t.Fatal(err)
	}
	return truth
}

func otlpAnalyze(t *testing.T, path string) report.Report {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var stdout, stderr bytes.Buffer
	code := cli.Execute(ctx, []string{"analyze", "--source", "otlp", "--target", path, "--format", "json"}, cli.IO{
		Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: &stderr,
		Getenv: func(string) string { return "" }, Now: time.Now,
	})
	if code != cli.ExitOK {
		t.Fatalf("analyze: exit %d: %s", code, stderr.String())
	}
	var r report.Report
	dec := json.NewDecoder(&stdout)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return r
}

// histogramPart reports whether name is the _bucket, _sum or _count series
// of a histogram family of the fixture, and returns the family.
func histogramPart(truth fixtures.Truth, name string) (string, bool) {
	for _, suffix := range []string{"_bucket", "_sum", "_count"} {
		family, ok := strings.CutSuffix(name, suffix)
		if !ok {
			continue
		}
		for _, m := range truth.Metrics {
			if m.Name == family+"_bucket" {
				return family, true
			}
		}
	}
	return "", false
}

func otlpLabel(m report.Metric, name string) report.Label {
	for _, l := range m.Labels {
		if l.Name == name {
			return l
		}
	}
	return report.Label{}
}

// assertOTLPFindings wants exactly the fixture's findings, each with its
// recommendation and without relabel rules.
func assertOTLPFindings(t *testing.T, r report.Report, truth fixtures.Truth) {
	t.Helper()
	expected := map[string]string{}
	for _, m := range truth.Metrics {
		if m.Heuristic != "" && m.Series >= 2 {
			expected[m.Name+"/"+m.ExplodingLabel] = m.Heuristic
		}
	}
	for i := range r.Findings {
		f := &r.Findings[i]
		key := f.Metric + "/" + f.Label
		if expected[key] != f.Name {
			t.Errorf("%s: finding %q, want %q", key, f.Name, expected[key])
		}
		if len(f.SuggestedFix.Options) != 0 || f.SuggestedFix.Recommendation == "" {
			t.Errorf("%s: fix = %+v, want a recommendation and no relabel rules", key, f.SuggestedFix)
		}
		delete(expected, key)
	}
	for key, name := range expected {
		t.Errorf("%s: no finding, want %q", key, name)
	}
}
