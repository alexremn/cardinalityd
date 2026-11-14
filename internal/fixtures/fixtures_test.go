package fixtures

import (
	"bytes"
	"errors"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/textparse"
)

// parsedSeries is one series as Prometheus' own parser reads it.
type parsedSeries struct {
	metric string
	labels map[string]string
	value  float64
}

func generate(t *testing.T, spec Spec) ([]byte, Truth) {
	t.Helper()
	var buf bytes.Buffer
	truth, err := Generate(&buf, spec)
	if err != nil {
		t.Fatalf("Generate(%+v): %v", spec, err)
	}
	return buf.Bytes(), truth
}

// parseExposition reads b with the text-format parser Prometheus uses and
// returns its series in order plus the families announced by # TYPE lines.
func parseExposition(t *testing.T, b []byte) (series []parsedSeries, types map[string]model.MetricType) {
	t.Helper()
	p, err := textparse.New(b, "text/plain; version=0.0.4", labels.NewSymbolTable(), textparse.ParserOptions{})
	if err != nil {
		t.Fatalf("textparse.New: %v", err)
	}
	types = map[string]model.MetricType{}
	helps := map[string]bool{}
	var lbls labels.Labels
	for {
		entry, err := p.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("parse generated exposition: %v", err)
		}
		switch entry {
		case textparse.EntryType:
			name, typ := p.Type()
			types[string(name)] = typ
		case textparse.EntryHelp:
			name, _ := p.Help()
			helps[string(name)] = true
		case textparse.EntrySeries:
			_, _, v := p.Series()
			p.Labels(&lbls)
			s := parsedSeries{labels: map[string]string{}, value: v}
			lbls.Range(func(l labels.Label) {
				if l.Name == model.MetricNameLabel {
					s.metric = l.Value
					return
				}
				s.labels[l.Name] = l.Value
			})
			series = append(series, s)
		default:
			t.Fatalf("unexpected entry type %v", entry)
		}
	}
	for name := range types {
		if !helps[name] {
			t.Errorf("family %s has # TYPE but no # HELP", name)
		}
	}
	if len(helps) != len(types) {
		t.Errorf("%d # HELP lines but %d # TYPE lines", len(helps), len(types))
	}
	return series, types
}

// recount derives the truth from parsed series, independently of Generate.
func recount(series []parsedSeries) Truth {
	counts := map[string]int{}
	values := map[string]map[string]map[string]bool{}
	for _, s := range series {
		counts[s.metric]++
		if values[s.metric] == nil {
			values[s.metric] = map[string]map[string]bool{}
		}
		for name, v := range s.labels {
			if values[s.metric][name] == nil {
				values[s.metric][name] = map[string]bool{}
			}
			values[s.metric][name][v] = true
		}
	}
	var truth Truth
	for metric, n := range counts {
		m := MetricTruth{Name: metric, Series: n}
		for name, set := range values[metric] {
			m.Labels = append(m.Labels, LabelTruth{Name: name, Distinct: len(set)})
		}
		slices.SortFunc(m.Labels, func(a, b LabelTruth) int { return strings.Compare(a.Name, b.Name) })
		truth.Metrics = append(truth.Metrics, m)
		truth.Series += n
	}
	slices.SortFunc(truth.Metrics, func(a, b MetricTruth) int { return strings.Compare(a.Name, b.Name) })
	return truth
}

// withoutFindings blanks the fields a recount cannot derive.
func withoutFindings(truth Truth) Truth {
	out := Truth{Series: truth.Series}
	for _, m := range truth.Metrics {
		m.Heuristic, m.ExplodingLabel = "", ""
		out.Metrics = append(out.Metrics, m)
	}
	return out
}

func TestGenerate_SameSpecIsByteIdentical(t *testing.T) {
	// Arrange
	spec := Spec{Seed: 42, Scale: 300}

	// Act
	first, firstTruth := generate(t, spec)
	second, secondTruth := generate(t, spec)

	// Assert
	if !bytes.Equal(first, second) {
		t.Fatal("same spec produced different bytes")
	}
	if !reflect.DeepEqual(firstTruth, secondTruth) {
		t.Fatalf("same spec produced different truth:\n%+v\n%+v", firstTruth, secondTruth)
	}
}

func TestGenerate_DifferentSeedChangesBytesNotTruth(t *testing.T) {
	// Act
	one, oneTruth := generate(t, Spec{Seed: 1, Scale: 50})
	two, twoTruth := generate(t, Spec{Seed: 2, Scale: 50})

	// Assert
	if bytes.Equal(one, two) {
		t.Fatal("different seeds produced identical bytes")
	}
	if !reflect.DeepEqual(oneTruth, twoTruth) {
		t.Fatalf("truth depends on the seed:\n%+v\n%+v", oneTruth, twoTruth)
	}
}

func TestGenerate_TruthMatchesParsedOutput(t *testing.T) {
	for _, scale := range []int{1, 3, 200, 5000} {
		t.Run(strconv.Itoa(scale), func(t *testing.T) {
			// Act
			out, truth := generate(t, Spec{Seed: 7, Scale: scale})
			series, _ := parseExposition(t, out)

			// Assert
			got := recount(series)
			if want := withoutFindings(truth); !reflect.DeepEqual(got, want) {
				t.Fatalf("recounted truth differs\n got: %+v\nwant: %+v", got, want)
			}
			if want := 277 + 7*scale; truth.Series != want {
				t.Errorf("truth.Series = %d, want %d", truth.Series, want)
			}
		})
	}
}

func TestGenerate_TruthNamesTheExpectedFindings(t *testing.T) {
	// Arrange
	wantFindings := map[string][2]string{
		"fixture_uuid_requests_total":    {"uuid", "request_id"},
		"fixture_hex_spans_total":        {"hex-id", "trace_id"},
		"fixture_numeric_orders_total":   {"numeric-id", "order_id"},
		"fixture_timestamp_events_total": {"timestamp", "started_at"},
		"fixture_ip_connections":         {"ip-address", "client_ip"},
		"fixture_pod_restarts_total":     {"pod-suffix", "pod"},
		"fixture_path_requests_total":    {"path-with-id", "path"},
	}
	wantControls := map[string]int{
		"fixture_http_requests_total":             120,
		"fixture_build_info":                      1,
		"fixture_queue_depth":                     8,
		"fixture_cpu_seconds_total":               64,
		"fixture_request_duration_seconds_bucket": 72,
		"fixture_request_duration_seconds_sum":    6,
		"fixture_request_duration_seconds_count":  6,
	}

	// Act
	_, truth := generate(t, Spec{Seed: 3, Scale: 10})

	// Assert
	if len(truth.Metrics) != len(wantFindings)+len(wantControls) {
		t.Fatalf("got %d metrics, want %d", len(truth.Metrics), len(wantFindings)+len(wantControls))
	}
	for _, m := range truth.Metrics {
		if want, ok := wantFindings[m.Name]; ok {
			if m.Heuristic != want[0] || m.ExplodingLabel != want[1] || m.Series != 10 {
				t.Errorf("%s: got heuristic=%q label=%q series=%d, want %q %q 10", m.Name, m.Heuristic, m.ExplodingLabel, m.Series, want[0], want[1])
			}
			wantLabels := []LabelTruth{{Name: want[1], Distinct: 10}, {Name: "env", Distinct: 3}}
			slices.SortFunc(wantLabels, func(a, b LabelTruth) int { return strings.Compare(a.Name, b.Name) })
			if !reflect.DeepEqual(m.Labels, wantLabels) {
				t.Errorf("%s labels = %+v, want %+v", m.Name, m.Labels, wantLabels)
			}
			continue
		}
		if want, ok := wantControls[m.Name]; !ok || m.Series != want || m.Heuristic != "" || m.ExplodingLabel != "" {
			t.Errorf("unexpected control %+v (want series %d, known %v)", m, want, ok)
		}
	}
}

func TestGenerate_EnvDistinctIsCappedAtThree(t *testing.T) {
	for scale, want := range map[int]int{1: 1, 2: 2, 3: 3, 4: 3} {
		// Act
		_, truth := generate(t, Spec{Scale: scale})

		// Assert
		for _, m := range truth.Metrics {
			if m.Heuristic == "" {
				continue
			}
			i := slices.IndexFunc(m.Labels, func(l LabelTruth) bool { return l.Name == "env" })
			if i < 0 || m.Labels[i].Distinct != want {
				t.Errorf("scale %d, %s: env truth %+v, want distinct %d", scale, m.Name, m.Labels, want)
			}
		}
	}
}
