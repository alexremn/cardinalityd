package otlp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alexremn/cardinalityd/internal/source"
)

// counting is a sink that only counts.
type counting struct{ n int }

func (c *counting) Series(source.Series) error         { c.n++; return nil }
func (c *counting) EndMetric(source.MetricEnd) error   { return nil }
func (c *counting) Summary(source.MetricSummary) error { return nil }

func resourceOf(n int) []string {
	attrs := make([]string, 0, n)
	for i := range n {
		attrs = append(attrs, attr("k8s.pod.label."+strconv.Itoa(i), str("value-"+strconv.Itoa(i))))
	}
	return attrs
}

// tooLargeResource is the reviewer's shape: 20,000 resource attributes and
// 2,000 empty points, in 335 KB.
func tooLargeResource() string {
	attrs := make([]string, 0, 20_000)
	for i := range 20_000 {
		attrs = append(attrs, `{"key":"k`+strconv.Itoa(i)+`","value":{}}`)
	}
	return doc(attrs, noScope, metricOf("m", "gauge", slices.Repeat([]string{"{}"}, 2000)...))
}

// TestStream_AResourceTooLargeToMultiplyIsRefusedAtOnce: the resource is
// refused while it is read, before any of its points becomes a series. make
// scale times it (TestScaleTooLargeResourceIsRefusedAtOnce).
func TestStream_AResourceTooLargeToMultiplyIsRefusedAtOnce(t *testing.T) {
	series, _, err := stream(t, tooLargeResource())

	if err == nil || !strings.Contains(err.Error(), "more than 512 attributes") {
		t.Errorf("error = %v, want the attribute count limit", err)
	}
	if len(series) != 0 {
		t.Errorf("%d series reached the sink before the refusal", len(series))
	}
}

// largestResource is 512 resource attributes, the most allowed, under
// 20,000 repeated points and 2,000 new series.
func largestResource() string {
	points := slices.Repeat([]string{"{}"}, 20_000)
	for i := range 2000 {
		points = append(points, point(attr("id", str(strconv.Itoa(i)))))
	}
	return doc(resourceOf(maxResourceAttributes), noScope, metricOf("m", "gauge", points...))
}

// TestStream_TheLargestResourceIsRead checks the result only: what reading it
// costs per point is measured by make scale, in TestScaleReadMemory's shapes
// "largest resource, repeated points" and "largest resource, new series".
func TestStream_TheLargestResourceIsRead(t *testing.T) {
	src, err := New(Options{Target: "-", Stdin: strings.NewReader(largestResource())})
	if err != nil {
		t.Fatal(err)
	}
	sink := &counting{}

	_, err = src.Stream(context.Background(), sink)

	if err != nil || sink.n != 2001 {
		t.Fatalf("error = %v, series = %d", err, sink.n)
	}
}

// newSeries reads as head, then data points with an attribute that makes
// every one a new series, without end.
type newSeries struct {
	head string
	i    int
	cur  []byte
}

func (r *newSeries) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		if len(r.cur) == 0 {
			if r.head != "" {
				r.cur, r.head = []byte(r.head), ""
			} else {
				r.cur = []byte(point(attr("id", `{"intValue":"`+strconv.Itoa(r.i)+`"}`)) + ",")
				r.i++
			}
		}
		c := copy(p[n:], r.cur)
		r.cur, n = r.cur[c:], n+c
	}
	return n, nil
}

func TestStream_CancellationIsPromptOnTheCostliestInput(t *testing.T) {
	in := &newSeries{head: `{"resourceMetrics":[{"resource":{"attributes":[` + strings.Join(resourceOf(maxResourceAttributes), ",") +
		`]},"scopeMetrics":[{"scope":{},"metrics":[{"name":"m","gauge":{"dataPoints":[`}
	src, err := New(Options{Target: "-", Stdin: in})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()

	_, err = src.Stream(ctx, &counting{})

	late := time.Since(start) - 300*time.Millisecond
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v", err)
	}
	if late > time.Second {
		t.Errorf("returned %s after the deadline", late)
	}
}

func TestStream_ASinkErrorIsNeverTheEndOfTheInput(t *testing.T) {
	five := doc(nil, noScope, metricOf("m", "gauge", point(attr("a", str("1"))), point(attr("a", str("2"))),
		point(attr("a", str("3"))), point(attr("a", str("4"))), point(attr("a", str("5")))))
	tests := []struct {
		name string
		err  error
		at   int
	}{
		{"io.EOF at the first series", io.EOF, 1},
		{"an error wrapping io.EOF at the first series", fmt.Errorf("sink: %w", io.EOF), 1},
		{"io.EOF at a later series", io.EOF, 3},
		{"an error wrapping io.EOF at a later series", fmt.Errorf("sink: %w", io.EOF), 3},
		{"an error wrapping io.ErrUnexpectedEOF", fmt.Errorf("sink: %w", io.ErrUnexpectedEOF), 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := &recorder{onSeries: func(n int) error {
				if n == tt.at {
					return tt.err
				}
				return nil
			}}

			_, err := streamTo(context.Background(), t, five, rec)

			if !errors.Is(err, tt.err) || len(rec.series) != tt.at {
				t.Errorf("error = %v after %d series, want the sink's error after %d", err, len(rec.series), tt.at)
			}
			if err != nil && strings.Contains(err.Error(), "ends inside") {
				t.Errorf("error %q describes the sink's error as cut-off input", err)
			}
		})
	}
}

func TestStream_AttributesAreReadAsStrictlyAsTheRest(t *testing.T) {
	unknown := "attributes whose value has no known kind were left out of 1 series, for example attribute \"a\""
	tests := []struct {
		name   string
		attr   string
		series []string
		err    string
		warn   string
	}{
		{"keys are matched exactly", `{"key":"a","value":{"stringValue":"x"},"KEY":"b"}`, []string{`m{a="x"}`}, "", ""},
		{"the value before the key", `{"value":{"stringValue":"x"},"key":"a"}`, []string{`m{a="x"}`}, "", ""},
		{"a repeated key", `{"key":"a","key":"b","value":{}}`, nil, "appears twice", ""},
		{"a repeated kind", `{"key":"a","value":{"stringValue":"1","stringValue":"2"}}`, nil, "appears twice", ""},
		{"a snake_case kind", `{"key":"a","value":{"string_value":"x"}}`, []string{"m{}"}, "", unknown},
		{"an unknown kind", `{"key":"a","value":{"futureValue":{"x":1}}}`, []string{"m{}"}, "", unknown},
		{"an empty value is no kind and no problem", `{"key":"a","value":{}}`, []string{"m{}"}, "", ""},
		{"a null kind is an empty value", `{"key":"a","value":{"stringValue":null}}`, []string{"m{}"}, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			series, stats, err := stream(t, doc(nil, noScope, metricOf("m", "gauge", point(tt.attr))))

			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Errorf("error = %v, want %q", err, tt.err)
				}
				return
			}
			if err != nil || !slices.Equal(series, tt.series) {
				t.Fatalf("error = %v, series = %q, want %q", err, series, tt.series)
			}
			var want []string
			if tt.warn != "" {
				want = []string{tt.warn}
			}
			if !slices.Equal(stats.Warnings, want) {
				t.Errorf("warnings = %q, want %q", stats.Warnings, want)
			}
		})
	}
}

func TestStream_KeysThatAreNotValidUTF8DoNotMerge(t *testing.T) {
	// Each key would read as "a�"; none of them is used, and the run
	// says so.
	in := doc(nil, noScope, metricOf("m", "gauge",
		point(`{"key":"a`+"\xff"+`","value":{"stringValue":"1"}}`),
		point(`{"key":"a`+"\xfe"+`","value":{"stringValue":"2"}}`),
		point(`{"key":"a\ud800","value":{"stringValue":"3"}}`)))

	series, stats := mustStream(t, in)

	if !slices.Equal(series, []string{"m{}"}) {
		t.Errorf("series = %q", series)
	}
	want := "attributes with an empty key, the reserved key __name__ or a key that is not valid UTF-8 were left out of 1 series"
	if !slices.Equal(stats.Warnings, []string{want}) {
		t.Errorf("warnings = %q", stats.Warnings)
	}
}

func TestStream_NamesTheAnalysisWouldRefuse(t *testing.T) {
	name := strings.Repeat("n", source.MaxNameBytes)
	escaped := strings.Repeat(`n`, source.MaxNameBytes) // 1024 bytes once decoded
	tests := []struct {
		name string
		in   string
		want string // "" when it is accepted
	}{
		{"a metric name at the limit", doc(nil, noScope, metricOf(name, "gauge", point())), ""},
		{"a metric name at the limit, written with escapes", doc(nil, noScope, `{"name":"`+escaped+`","gauge":{"dataPoints":[{}]}}`), ""},
		{"a metric name one byte longer", doc(nil, noScope, metricOf(name+"n", "gauge", point())),
			"metrics.0.name: a metric name longer than 1024 bytes"},
		{"an attribute key at the limit", doc(nil, noScope, metricOf("m", "gauge", point(attr(name, str("v"))))), ""},
		{"an attribute key one byte longer", doc(nil, noScope, metricOf("m", "gauge", point(attr(name+"n", str("v"))))),
			"attributes.0.key: an attribute key longer than 1024 bytes"},
		{"a resource attribute key one byte longer", doc([]string{attr(name+"n", str("v"))}, noScope, metricOf("m", "gauge", point())),
			"resource.attributes.0.key: an attribute key longer than 1024 bytes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := stream(t, tt.in)

			switch {
			case tt.want == "" && err != nil:
				t.Errorf("error = %v", err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Errorf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestStream_HeldValuesShareNoBuffers(t *testing.T) {
	// 1,000 small metrics written with the data kind before the name.
	metrics := make([]string, 0, 1000)
	for i := range 1000 {
		metrics = append(metrics, `{"gauge":{"dataPoints":[{}]},"name":"m`+strconv.Itoa(i)+`"}`)
	}
	in := doc(nil, noScope, metrics...)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	series, _ := mustStream(t, in)

	runtime.ReadMemStats(&after)
	if len(series) != 1000 {
		t.Fatalf("%d series", len(series))
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 8<<20 {
		t.Errorf("allocated %d MiB for %d bytes of input", allocated>>20, len(in))
	}
}
