package scrape

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/prometheus/common/model"

	"github.com/alexremn/cardinalityd/internal/source"
)

func TestStream_MetricTypes(t *testing.T) {
	tests := []struct {
		name string
		body string
		want map[string]string
	}{
		{
			name: "text format",
			body: "# TYPE http_requests_total counter\nhttp_requests_total{code=\"200\"} 1\n" +
				"# TYPE temperature gauge\ntemperature 21\n" +
				"# TYPE latency_seconds histogram\nlatency_seconds_bucket{le=\"+Inf\"} 1\nlatency_seconds_sum 2\nlatency_seconds_count 1\n" +
				"# TYPE rpc_seconds summary\nrpc_seconds{quantile=\"0.5\"} 1\nrpc_seconds_sum 2\nrpc_seconds_count 1\n" +
				"# TYPE legacy untyped\nlegacy 1\n" +
				"undeclared_total 1\n" +
				"# TYPE declared_without_samples counter\n" +
				"# TYPE \"utf8.metric\" gauge\n{\"utf8.metric\"} 1\n",
			want: map[string]string{
				"http_requests_total":    source.TypeCounter,
				"temperature":            source.TypeGauge,
				"latency_seconds_bucket": source.TypeHistogram,
				"latency_seconds_sum":    source.TypeHistogram,
				"latency_seconds_count":  source.TypeHistogram,
				"rpc_seconds":            source.TypeSummary,
				"rpc_seconds_sum":        source.TypeSummary,
				"rpc_seconds_count":      source.TypeSummary,
				"utf8.metric":            source.TypeGauge,
			},
		},
		{
			name: "OpenMetrics",
			body: "# TYPE http_requests counter\nhttp_requests_total 1\nhttp_requests_created 1700000000\n" +
				"# TYPE build info\nbuild_info{version=\"1\"} 1\n" +
				"# TYPE feature stateset\nfeature{feature=\"a\"} 1\nfeature{feature=\"b\"} 0\n" +
				"# TYPE queue gaugehistogram\nqueue_bucket{le=\"+Inf\"} 2\nqueue_gcount 2\nqueue_gsum 3\n" +
				"# TYPE latency histogram\nlatency_bucket{le=\"+Inf\"} 2\nlatency_count 2\nlatency_sum 3\nlatency_created 1700000000\n" +
				"# TYPE mystery unknown\nmystery 1\n" +
				"# EOF\n",
			want: map[string]string{
				"http_requests_total":   source.TypeCounter,
				"http_requests_created": source.TypeCounter,
				"build_info":            source.TypeInfo,
				"feature":               source.TypeStateSet,
				"queue_bucket":          source.TypeGaugeHistogram,
				"queue_gcount":          source.TypeGaugeHistogram,
				"queue_gsum":            source.TypeGaugeHistogram,
				"latency_bucket":        source.TypeHistogram,
				"latency_count":         source.TypeHistogram,
				"latency_sum":           source.TypeHistogram,
				"latency_created":       source.TypeHistogram,
			},
		},
		{name: "no declarations", body: "a 1\nb_total 2\n", want: nil},
		{name: "only unknown declarations", body: "# TYPE a untyped\na 1\n", want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, stats, err := streamStdin(t, tt.body)

			// Assert
			if err != nil {
				t.Fatalf("Stream: %v", err)
			}
			if !maps.Equal(stats.MetricTypes, tt.want) || (tt.want == nil) != (stats.MetricTypes == nil) {
				t.Errorf("types\n got: %v\nwant: %v", stats.MetricTypes, tt.want)
			}
		})
	}
}

func TestTypeIndex_CapsTheDeclaredFamilies(t *testing.T) {
	// Arrange
	x := newTypeIndex()
	for i := range maxFamilies {
		x.declare([]byte("f"+strconv.Itoa(i)), model.MetricTypeGauge)
	}
	if x.overflow {
		t.Fatalf("overflow after exactly %d declarations", maxFamilies)
	}

	// Act
	x.declare([]byte("f0"), model.MetricTypeCounter)
	redeclared := !x.overflow
	x.declare([]byte("one_too_many"), model.MetricTypeCounter)

	// Assert
	if !redeclared || x.families["f0"] != source.TypeCounter {
		t.Errorf("redeclaring a known family at the cap: overflow %v, type %q", !redeclared, x.families["f0"])
	}
	if _, kept := x.families["one_too_many"]; kept || !x.overflow || len(x.families) != maxFamilies {
		t.Errorf("past the cap: kept %v, overflow %v, %d families", kept, x.overflow, len(x.families))
	}
}

// declarations writes n TYPE lines, f0 to f(n-1), and one sample each of f0
// and of the last family.
func declarations(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "# TYPE f%d gauge\n", i)
	}
	fmt.Fprintf(&b, "f0 1\nf%d 1\n", n-1)
	return b.String()
}

func TestStream_FamilyDeclarationsAreCapped(t *testing.T) {
	warning := fmt.Sprintf("the exposition declares more than %d metric families; the types of the rest are unknown", maxFamilies)
	tests := []struct {
		name      string
		families  int
		wantWarn  bool
		wantTypes map[string]string
	}{
		{"at the cap", maxFamilies, false,
			map[string]string{"f0": source.TypeGauge, "f" + strconv.Itoa(maxFamilies-1): source.TypeGauge}},
		{"one past the cap", maxFamilies + 1, true, map[string]string{"f0": source.TypeGauge}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, stats, err := streamStdin(t, declarations(tt.families))

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if got := slices.Contains(stats.Warnings, warning); got != tt.wantWarn || len(stats.Warnings) != len(slices.Compact(stats.Warnings)) {
				t.Errorf("warnings = %q; want the cap warning once: %v", stats.Warnings, tt.wantWarn)
			}
			if !maps.Equal(stats.MetricTypes, tt.wantTypes) {
				t.Errorf("types = %v, want %v", stats.MetricTypes, tt.wantTypes)
			}
		})
	}
}

func TestStream_MetricTypesFromTheContentType(t *testing.T) {
	// Arrange: a server that says OpenMetrics is parsed as OpenMetrics, where
	// the counter family is named without its _total suffix.
	body := []byte("# TYPE jobs counter\njobs_total 1\n# EOF\n")

	// Act
	stats, err := parse(context.Background(), body, openMetricsType, &recorder{})

	// Assert
	if err != nil || stats.MetricTypes["jobs_total"] != source.TypeCounter || len(stats.MetricTypes) != 1 {
		t.Errorf("types = %v, err = %v", stats.MetricTypes, err)
	}
}
