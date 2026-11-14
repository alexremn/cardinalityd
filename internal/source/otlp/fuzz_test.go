package otlp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
)

// contractSink records the first series the source.Series contract forbids,
// or that arrives twice.
type contractSink struct {
	seen   map[string]struct{}
	broken error
}

func (c *contractSink) Series(s source.Series) error {
	c.broken = check(s, c.seen)
	return c.broken
}

func check(s source.Series, seen map[string]struct{}) error {
	if s.Metric == "" {
		return fmt.Errorf("series without a metric name: %v", s)
	}
	for i, l := range s.Labels {
		if l.Name == "" || l.Name == "__name__" || l.Value == "" {
			return fmt.Errorf("label %q=%q breaks the contract", l.Name, l.Value)
		}
		if i > 0 && s.Labels[i-1].Name >= l.Name {
			return fmt.Errorf("labels not strictly sorted: %v", s.Labels)
		}
	}
	key := notation(s)
	if _, dup := seen[key]; dup {
		return fmt.Errorf("series delivered twice: %s", key)
	}
	seen[key] = struct{}{}
	return nil
}

func (c *contractSink) EndMetric(source.MetricEnd) error {
	c.broken = errors.New("EndMetric called")
	return c.broken
}

func (c *contractSink) Summary(source.MetricSummary) error {
	c.broken = errors.New("Summary called")
	return c.broken
}

func FuzzStream(f *testing.F) {
	capture, err := os.ReadFile(collectorCapture)
	if err != nil {
		f.Fatal(err)
	}
	line, _, _ := strings.Cut(string(capture), "\n")
	p := point(attr("a", str("1")), attr("a", str("")), attr("b", `{"intValue":"2"}`))
	for _, seed := range []string{
		line,
		doc([]string{attr("a", str("r")), attr("c", `{}`)}, `{"name":"s","version":"1"}`, metricOf("m", "counter", p, p)),
		doc(nil, noScope, metricOf("m", "gauge", point(attr("x", `{"arrayValue":{"values":[{"doubleValue":"NaN"},{"bytesValue":"aGk="}]}}`)))),
		doc(nil, noScope, metricOf("", "gauge", point()), `{"name":"h","histogram":{"dataPoints":[{}]}}`),
		"{}\n{}",
		"\x00\x00\x00\x01\x0a",
		`{"resourceSpans":[{"scopeSpans":[]}]}` + "\n" + `{"resource_metrics":[]}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		src, err := New(Options{Target: "-", Stdin: strings.NewReader(string(data))})
		if err != nil {
			t.Fatal(err)
		}
		sink := &contractSink{seen: map[string]struct{}{}}

		stats, err := src.Stream(context.Background(), sink)

		if sink.broken != nil {
			t.Fatal(sink.broken)
		}
		if err == nil && stats.TotalSeries != uint64(len(sink.seen)) {
			t.Errorf("total = %d, delivered %d", stats.TotalSeries, len(sink.seen))
		}
	})
}
