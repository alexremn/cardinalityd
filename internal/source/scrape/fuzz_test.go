package scrape

import (
	"context"
	"fmt"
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
	return s.violation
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
			if err == nil && len(stats.Warnings) != 0 {
				t.Fatalf("%s: warnings for a known content type: %q", contentType, stats.Warnings)
			}
		}
	})
}
