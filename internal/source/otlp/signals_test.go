package otlp

import (
	"slices"
	"strings"
	"testing"
)

func TestStream_SnakeCaseNamesAreAnError(t *testing.T) {
	for _, in := range []string{
		`{"resource_metrics":[{"scope_metrics":[{"metrics":[{"name":"m","gauge":{"data_points":[{}]}}]}]}]}`,
		// Both spellings: the document is still not what an exporter writes.
		`{"resourceMetrics":[],"resource_metrics":[]}`,
	} {
		_, _, err := stream(t, in)

		if err == nil {
			t.Fatalf("%s: Stream succeeded", in)
		}
		for _, want := range []string{"document 1", "lowerCamelCase", "resourceMetrics", "resource_metrics"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q lacks %q", err, want)
			}
		}
	}
}

func TestStream_OtherSignalsAreSkippedWithOneWarning(t *testing.T) {
	traces := `{"resourceSpans":[{"scopeSpans":[{"spans":[{"name":"GET /"}]}]}]}`
	logs := `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"body":{"stringValue":"hi"}}]}]}]}`
	profiles := `{"resourceProfiles":[]}`
	metrics := doc(nil, noScope, metricOf("m", "gauge", point()))
	tests := []struct {
		name     string
		in       string
		series   []string
		warnings []string
	}{
		{"mixed with metrics", strings.Join([]string{traces, metrics, logs, profiles}, "\n"), []string{"m{}"},
			[]string{"3 documents of traces, logs or profiles were skipped"}},
		{"nothing but traces", traces + "\n" + traces, nil,
			[]string{"2 documents of traces, logs or profiles were skipped", "the input contains no metric data points"}},
		{"a null signal is no signal", `{"resourceSpans":null}` + "\n" + metrics, []string{"m{}"}, nil},
		{"metrics next to another signal count as metrics", `{"resourceSpans":[],"resourceMetrics":[{"scopeMetrics":[{"metrics":[` +
			metricOf("m", "gauge", point()) + `]}]}]}`, []string{"m{}"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			series, stats := mustStream(t, tt.in)

			if !slices.Equal(series, tt.series) {
				t.Errorf("series = %q, want %q", series, tt.series)
			}
			if !slices.Equal(stats.Warnings, tt.warnings) {
				t.Errorf("warnings = %q, want %q", stats.Warnings, tt.warnings)
			}
		})
	}
}
