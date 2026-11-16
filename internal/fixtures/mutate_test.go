package fixtures

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/heuristics"
)

func TestGenerate_WithoutMutateIsUnchanged(t *testing.T) {
	// The hashes were recorded before Spec.Mutate existed: golden files and
	// the demo depend on these bytes.
	tests := []struct {
		spec        Spec
		exposition  string
		truthAsJSON string
	}{
		{
			Spec{Seed: 1, Scale: 30},
			"d3f871a18fa2e3cee57f40cd5fcdb1ffec66c27c81f0e7a9e7f6f8bf37a2f76d",
			"e1192c1f60429ad57550d8262466d13c662707f8b248f768ac818395bd54bbfb",
		},
		{
			Spec{Seed: 7},
			"b275bc9f0b31897e15ccab21d2e5c333564ec84792524b20d269f248979a478e",
			"75dc830546ebe1039514ac15e98e7dc02f81e8bee02c3745bbb3d89cacb24186",
		},
	}
	for _, tt := range tests {
		// Act
		out, truth := generate(t, tt.spec)
		doc, err := json.Marshal(truth)
		if err != nil {
			t.Fatal(err)
		}

		// Assert
		if got := sha256Hex(out); got != tt.exposition {
			t.Errorf("%+v: exposition sha256 = %s, want %s", tt.spec, got, tt.exposition)
		}
		if got := sha256Hex(doc); got != tt.truthAsJSON {
			t.Errorf("%+v: truth sha256 = %s, want %s", tt.spec, got, tt.truthAsJSON)
		}
	}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestGenerate_MutateAddsOneExplodingLabelPerHeuristic(t *testing.T) {
	// Arrange
	_, plain := generate(t, Spec{Seed: 3, Scale: 10})

	// Act
	out, truth := generate(t, Spec{Seed: 3, Scale: 10, Mutate: true})
	series, _ := parseExposition(t, out)

	// Assert
	if got, want := recount(series), withoutFindings(truth); !reflect.DeepEqual(got, want) {
		t.Fatalf("recounted truth differs\n got: %+v\nwant: %+v", got, want)
	}
	if len(plain.Mutations) != 0 {
		t.Errorf("mutations without Mutate: %+v", plain.Mutations)
	}
	heuristicsSeen := map[string]bool{}
	for i, m := range truth.Mutations {
		heuristicsSeen[m.Heuristic] = true
		if i > 0 && cmp.Or(strings.Compare(truth.Mutations[i-1].Metric, m.Metric), strings.Compare(truth.Mutations[i-1].Label, m.Label)) >= 0 {
			t.Errorf("mutations are not ascending by metric, then label: %+v", truth.Mutations)
		}
		host := metricTruth(t, truth, m.Metric)
		if host.Heuristic != "" {
			t.Errorf("%s hosts a mutation but is an exploding metric", m.Metric)
		}
		if host.Series != metricTruth(t, plain, m.Metric).Series {
			t.Errorf("%s: the mutation changed the series count", m.Metric)
		}
		if hasLabel(metricTruth(t, plain, m.Metric), m.Label) {
			t.Errorf("%s{%s} exists without Mutate", m.Metric, m.Label)
		}
		assertExplodes(t, series, m, host.Series)
	}
	if want := heuristics.Names(); len(heuristicsSeen) != len(want) || len(truth.Mutations) != len(want) {
		t.Errorf("mutations %+v, want one per heuristic of %v", truth.Mutations, want)
	}
	if truth.Series != plain.Series {
		t.Errorf("series = %d, want %d: a mutation adds labels, not series", truth.Series, plain.Series)
	}
}

func TestGenerate_MutateLeavesOtherMetricsAlone(t *testing.T) {
	// Arrange
	plainOut, _ := generate(t, Spec{Seed: 5, Scale: 20})
	mutatedOut, truth := generate(t, Spec{Seed: 5, Scale: 20, Mutate: true})
	hosts := map[string]bool{}
	for _, m := range truth.Mutations {
		hosts[m.Metric] = true
	}

	// Act
	keep := func(out []byte) []parsedSeries {
		var kept []parsedSeries
		all, _ := parseExposition(t, out)
		for _, s := range all {
			if !hosts[s.metric] {
				kept = append(kept, s)
			}
		}
		return kept
	}

	// Assert
	if !reflect.DeepEqual(keep(plainOut), keep(mutatedOut)) {
		t.Error("Mutate changed metrics that host no mutation")
	}
	again, _ := generate(t, Spec{Seed: 5, Scale: 20, Mutate: true})
	if !bytes.Equal(again, mutatedOut) {
		t.Error("the same spec with Mutate produced different bytes")
	}
}

// assertExplodes checks that a mutated label has a fresh value of its
// heuristic's shape on every series, and that the heuristic flags it with
// the default options.
func assertExplodes(t *testing.T, series []parsedSeries, m Mutation, want int) {
	t.Helper()
	seen := map[string]bool{}
	for _, s := range series {
		if s.metric != m.Metric {
			continue
		}
		v := s.labels[m.Label]
		if !shapes[m.Heuristic].MatchString(v) || !shapeExtra(m.Heuristic, v) {
			t.Errorf("%s{%s=%q} does not have the %s shape", m.Metric, m.Label, v, m.Heuristic)
		}
		seen[v] = true
	}
	if len(seen) != want {
		t.Errorf("%s{%s}: %d distinct values, want one per series (%d)", m.Metric, m.Label, len(seen), want)
	}
	found := heuristics.Evaluate(heuristics.Input{
		Metric: m.Metric, Label: m.Label, Series: uint64(want), Distinct: uint64(len(seen)), Sample: slices.Sorted(maps.Keys(seen)),
	}, heuristics.Options{})
	if len(found) != 1 || found[0].Heuristic != m.Heuristic {
		t.Errorf("%s{%s}: findings %+v, want exactly %s", m.Metric, m.Label, found, m.Heuristic)
	}
}

func metricTruth(t *testing.T, truth Truth, name string) MetricTruth {
	t.Helper()
	i := slices.IndexFunc(truth.Metrics, func(m MetricTruth) bool { return m.Name == name })
	if i < 0 {
		t.Fatalf("no metric %s in the truth", name)
	}
	return truth.Metrics[i]
}

func hasLabel(m MetricTruth, name string) bool {
	return slices.ContainsFunc(m.Labels, func(l LabelTruth) bool { return l.Name == name })
}
