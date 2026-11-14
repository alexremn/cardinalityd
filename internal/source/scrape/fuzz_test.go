package scrape

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
)

// invariantSink records the first series that breaks the source.Series
// contract.
type invariantSink struct {
	recorder
	violation error
}

func (s *invariantSink) Series(series source.Series) error {
	if series.Metric == "" {
		s.violation = fmt.Errorf("empty metric name: %+v", series)
	}
	for i, l := range series.Labels {
		if l.Name == "__name__" || l.Value == "" {
			s.violation = fmt.Errorf("label %+v not allowed: %+v", l, series)
		}
		if i > 0 && series.Labels[i-1].Name >= l.Name {
			s.violation = fmt.Errorf("labels not strictly sorted: %+v", series)
		}
	}
	if s.violation != nil {
		return s.violation
	}
	return s.recorder.Series(series)
}

// checkTypes fails unless every typed name was delivered and every type is
// one of the source.Type constants.
func checkTypes(t *testing.T, contentType string, types map[string]string, series []source.Series) {
	t.Helper()
	if types != nil && len(types) == 0 {
		t.Fatalf("%s: empty, non-nil types", contentType)
	}
	delivered := map[string]bool{}
	for _, s := range series {
		delivered[s.Metric] = true
	}
	for name, typ := range types {
		if !delivered[name] || source.TypeOf(map[string]string{name: typ}, name) != typ {
			t.Fatalf("%s: type %q for %q, which was delivered: %v", contentType, typ, name, delivered[name])
		}
	}
}

func FuzzStream(f *testing.F) {
	for _, seed := range []string{
		"",
		"a 1\n",
		"# HELP m Help.\n# TYPE m counter\nm{a=\"1\",b=\"\"} 1 1700000000000\n",
		`{"utf8.metric","my.label"="v"} 1` + "\n",
		`m{a="x\"y",b="back\\slash",c="new\nline"} 1` + "\n",
		"# TYPE h histogram\nh_bucket{le=\"1\"} 1\nh_bucket{le=\"+Inf\"} 2\nh_sum 3\nh_count 2\n",
		"m{a=\"1\",a=\"2\"} 1\n",
		"{\"m\",__name__=\"n\"} 1\n",
		"m{\"\xff\"=\"1\"} 1\n",
		"bad{ 2\n",
		"m{a=\"1\"} 1\nm{a=\"1\"} 2\n",
		"# TYPE c counter\nc_total 1\nc_created 1\n# TYPE i info\ni_info 1\n# TYPE u unknown\nu 1\n# EOF\n",
	} {
		f.Add([]byte(seed))
	}
	// The text format is the contract; OpenMetrics is what sniffing picks for
	// files, and a server may answer with protobuf whatever we accept.
	contentTypes := []string{textType, openMetricsType, "application/vnd.google.protobuf"}
	f.Fuzz(func(t *testing.T, body []byte) {
		for _, contentType := range contentTypes {
			sink := &invariantSink{}
			stats, err := parse(context.Background(), body, contentType, sink)
			if sink.violation != nil {
				t.Fatalf("%s: %v", contentType, sink.violation)
			}
			if sink.aggregates != 0 {
				t.Fatalf("%s: EndMetric/Summary called", contentType)
			}
			// A known content type never falls back, so the only warnings
			// left are those for repeated series, no series and too many
			// declared families.
			if err == nil {
				for _, warning := range stats.Warnings {
					if !strings.Contains(warning, "duplicate series ignored") && warning != "the exposition contains no series" &&
						!strings.Contains(warning, "metric families; the types of the rest are unknown") {
						t.Fatalf("%s: unexpected warning for a known content type: %q", contentType, warning)
					}
				}
			}
			if stats.TotalSeries != uint64(len(sink.series)) {
				t.Fatalf("%s: TotalSeries = %d, delivered %d", contentType, stats.TotalSeries, len(sink.series))
			}
			seen := map[string]bool{}
			for _, line := range render(sink.series) {
				if seen[line] {
					t.Fatalf("%s: series delivered twice: %s", contentType, line)
				}
				seen[line] = true
			}
			checkTypes(t, contentType, stats.MetricTypes, sink.series)
		}
	})
}
