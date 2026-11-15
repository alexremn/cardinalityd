package otlp

import (
	"slices"
	"strings"
	"testing"
)

func TestStream_WarningsSaySomethingActionable(t *testing.T) {
	gauge := metricOf("m", "gauge", point())
	counter := metricOf("m", "counter", point(attr("a", str("1"))))
	badPoint := metricOf("b", "gauge", point(attr("", str("x")), attr("k", str("1"))), point(attr("__name__", str("y"))))
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{"a metric without a data kind", doc(nil, noScope, `{"name":"typo","sparkline":{"dataPoints":[{}]}}`, `{"name":"bare"}`, gauge),
			[]string{`2 metrics with none of the data kinds gauge, sum, histogram, exponentialHistogram and summary were skipped ` +
				`(counted in every export that carries them), for example "typo"`}},
		{"an object without a known key", `{"resourceMetric":[]}` + "\n" + `{"x":1}` + "\n" + doc(nil, noScope, gauge),
			[]string{"2 documents without resourceMetrics, resourceSpans, resourceLogs or resourceProfiles were ignored"}},
		{"one name, two types", doc(nil, noScope, gauge, counter, metricOf("n", "gauge", point()), metricOf("n", "counter")),
			[]string{`1 metric was sent with two different types and keeps the one it was first seen with, for example "m"`}},
		{"unusable keys, counted per series and not per export", doc(nil, noScope, badPoint) + "\n" + doc(nil, noScope, badPoint),
			[]string{"attributes with an empty key, the reserved key __name__ or a key that is not valid UTF-8 were left out of 2 series"}},
		{"unusable resource keys", doc([]string{attr("", str("x"))}, noScope, metricOf("r", "gauge", point(), point(attr("a", str("1"))))),
			[]string{"attributes with an empty key, the reserved key __name__ or a key that is not valid UTF-8 were left out of 2 series"}},
		{"metrics without a name", doc(nil, noScope, metricOf("", "gauge", point()), gauge) + "\n" + doc(nil, noScope, metricOf("", "gauge", point())),
			[]string{"2 metrics without a name were skipped (counted in every export that carries them)"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, stats := mustStream(t, tt.in)

			if !slices.Equal(stats.Warnings, tt.want) {
				t.Errorf("warnings = %q\nwant       %q", stats.Warnings, tt.want)
			}
		})
	}
}

func TestStream_ResourceAttributesAreConvertedOncePerResource(t *testing.T) {
	// Two scopes under one resource with an unusable key: one resource, two
	// series, so the count is of series, whatever the number of scopes.
	in := `{"resourceMetrics":[{"resource":{"attributes":[` + attr("", str("x")) + `]},"scopeMetrics":[` +
		`{"scope":{"name":"a"},"metrics":[` + metricOf("m", "gauge", point()) + `]},` +
		`{"scope":{"name":"b"},"metrics":[` + metricOf("m", "gauge", point()) + `]}]}]}`

	_, stats := mustStream(t, in)

	want := "attributes with an empty key, the reserved key __name__ or a key that is not valid UTF-8 were left out of 2 series"
	if len(stats.Warnings) != 1 || !strings.Contains(stats.Warnings[0], want) {
		t.Errorf("warnings = %q", stats.Warnings)
	}
}
