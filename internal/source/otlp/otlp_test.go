package otlp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
)

// Helpers that write OTLP JSON the way an exporter does, so that a test
// reads as the document it feeds.

func doc(resource []string, scope string, metrics ...string) string {
	return `{"resourceMetrics":[{"resource":{"attributes":[` + strings.Join(resource, ",") +
		`]},"scopeMetrics":[{"scope":` + scope + `,"metrics":[` + strings.Join(metrics, ",") + `]}]}]}`
}

func metricOf(name, kind string, points ...string) string {
	body := `{"dataPoints":[` + strings.Join(points, ",") + `]}`
	if kind == "counter" {
		kind, body = "sum", `{"dataPoints":[`+strings.Join(points, ",")+`],"aggregationTemporality":2,"isMonotonic":true}`
	}
	return `{"name":` + strconv.Quote(name) + `,"unit":"1",` + strconv.Quote(kind) + `:` + body + `}`
}

func point(attrs ...string) string {
	return `{"attributes":[` + strings.Join(attrs, ",") + `],"timeUnixNano":"1794694942471000000","asDouble":1}`
}

func attr(key, value string) string {
	return `{"key":` + strconv.Quote(key) + `,"value":` + value + `}`
}

func str(v string) string { return `{"stringValue":` + strconv.Quote(v) + `}` }

const noScope = `{}`

// recorder is a sink that keeps a copy of every series it receives.
type recorder struct {
	series []string
	// onSeries runs after a series has been recorded; its error is returned.
	onSeries func(n int) error
}

func (r *recorder) Series(s source.Series) error {
	r.series = append(r.series, notation(s))
	if r.onSeries != nil {
		return r.onSeries(len(r.series))
	}
	return nil
}

func (r *recorder) EndMetric(source.MetricEnd) error {
	return errors.New("EndMetric: an OTLP file does not group a metric's series")
}

func (r *recorder) Summary(source.MetricSummary) error {
	return errors.New("Summary: an OTLP file holds series, not aggregates")
}

// notation writes a series in the Prometheus text notation.
func notation(s source.Series) string {
	parts := make([]string, 0, len(s.Labels))
	for _, l := range s.Labels {
		parts = append(parts, l.Name+"="+strconv.Quote(l.Value))
	}
	return s.Metric + "{" + strings.Join(parts, ",") + "}"
}

func stream(t *testing.T, input string) ([]string, source.Stats, error) {
	t.Helper()
	rec := &recorder{}
	stats, err := streamTo(context.Background(), t, input, rec)
	return rec.series, stats, err
}

func streamTo(ctx context.Context, t *testing.T, input string, sink source.Sink) (source.Stats, error) {
	t.Helper()
	src, err := New(Options{Target: "-", Stdin: strings.NewReader(input)})
	if err != nil {
		t.Fatal(err)
	}
	return src.Stream(ctx, sink)
}

func mustStream(t *testing.T, input string) ([]string, source.Stats) {
	t.Helper()
	series, stats, err := stream(t, input)
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	return series, stats
}

func TestStream_EveryDataKind(t *testing.T) {
	p := point(attr("k", str("v")))
	in := doc(nil, noScope,
		metricOf("g", "gauge", p),
		metricOf("c_total", "counter", p),
		`{"name":"updown","sum":{"dataPoints":[`+p+`],"isMonotonic":false}}`,
		`{"name":"h","histogram":{"dataPoints":[{"attributes":[`+attr("k", str("v"))+`],"count":"3","bucketCounts":["1","2"],"explicitBounds":[1]}]}}`,
		`{"name":"e","exponentialHistogram":{"dataPoints":[{"attributes":[`+attr("k", str("v"))+`],"scale":2,"positive":{"offset":1,"bucketCounts":["1"]}}]}}`,
		`{"name":"s","summary":{"dataPoints":[{"attributes":[`+attr("k", str("v"))+`],"quantileValues":[{"quantile":0.5,"value":1}]}]}}`,
	)

	series, stats := mustStream(t, in)

	want := []string{`g{k="v"}`, `c_total{k="v"}`, `updown{k="v"}`, `h{k="v"}`, `e{k="v"}`, `s{k="v"}`}
	if !slices.Equal(series, want) {
		t.Errorf("series = %q, want %q", series, want)
	}
	wantTypes := map[string]string{
		"g": source.TypeGauge, "c_total": source.TypeCounter, "updown": source.TypeGauge,
		"h": source.TypeHistogram, "e": source.TypeHistogram, "s": source.TypeSummary,
	}
	if len(stats.MetricTypes) != len(wantTypes) {
		t.Errorf("types = %v, want %v", stats.MetricTypes, wantTypes)
	}
	for name, typ := range wantTypes {
		if stats.MetricTypes[name] != typ {
			t.Errorf("type of %s = %q, want %q", name, stats.MetricTypes[name], typ)
		}
	}
	if stats.TotalSeries != 6 || len(stats.Warnings) != 0 {
		t.Errorf("total = %d, warnings = %q", stats.TotalSeries, stats.Warnings)
	}
}

func TestStream_ANameSeenWithTwoKindsKeepsTheFirst(t *testing.T) {
	in := doc(nil, noScope, metricOf("m", "gauge", point()), metricOf("m", "counter", point(attr("a", str("1")))))

	series, stats := mustStream(t, in)

	if stats.MetricTypes["m"] != source.TypeGauge || len(series) != 2 {
		t.Errorf("type = %q, series = %q", stats.MetricTypes["m"], series)
	}
}

func TestStream_LabelsComeFromPointResourceAndScope(t *testing.T) {
	tests := []struct {
		name     string
		resource []string
		scope    string
		attrs    []string
		want     string
	}{
		{"all three, sorted", []string{attr("service.name", str("api"))}, `{"name":"lib","version":"1.2"}`,
			[]string{attr("route", str("/a"))},
			`m{otel.scope.name="lib",otel.scope.version="1.2",route="/a",service.name="api"}`},
		{"empty scope fields are left out", nil, `{"name":"lib","version":""}`, nil, `m{otel.scope.name="lib"}`},
		{"no scope at all", nil, `null`, nil, `m{}`},
		{"the data point wins over the resource", []string{attr("host", str("res"))}, noScope,
			[]string{attr("host", str("point"))}, `m{host="point"}`},
		{"the resource wins over the scope", []string{attr("otel.scope.name", str("res"))}, `{"name":"lib"}`, nil,
			`m{otel.scope.name="res"}`},
		{"the data point wins over the scope", nil, `{"version":"1"}`,
			[]string{attr("otel.scope.version", str("point"))}, `m{otel.scope.version="point"}`},
		{"an empty value that wins hides the others", []string{attr("region", str("eu"))}, noScope,
			[]string{attr("region", str("")), attr("zone", str("a"))}, `m{zone="a"}`},
		{"empty values are dropped", []string{attr("blank", `{}`)}, noScope,
			[]string{attr("empty", str("")), attr("absent", `{}`), attr("ok", str("y"))}, `m{ok="y"}`},
		{"the first of a repeated key wins", nil, noScope,
			[]string{attr("a", str("1")), attr("a", str("2"))}, `m{a="1"}`},
		{"typed values become strings", []string{attr("pid", `{"intValue":"4321"}`)}, noScope,
			[]string{attr("ok", `{"boolValue":true}`), attr("ratio", `{"doubleValue":0.25}`),
				attr("tags", `{"arrayValue":{"values":[{"stringValue":"x"}]}}`)},
			`m{ok="true",pid="4321",ratio="0.25",tags="[\"x\"]"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			series, _ := mustStream(t, doc(tt.resource, tt.scope, metricOf("m", "gauge", point(tt.attrs...))))

			if len(series) != 1 || series[0] != tt.want {
				t.Errorf("series = %q, want %q", series, tt.want)
			}
		})
	}
}

func TestStream_ResourceLabels(t *testing.T) {
	in := doc([]string{attr("service.name", str("api")), attr("host", str("h1")), attr("empty", str(""))},
		`{"name":"lib"}`, metricOf("m", "gauge", point(attr("route", str("/a")))))
	// A key that some data point carries is the instrumentation's, wherever
	// else it also occurs.
	other := doc([]string{attr("route", str("/r"))}, noScope,
		metricOf("n", "gauge", point(attr("host", str("h2")))))

	_, stats := mustStream(t, in+"\n"+other)

	want := []string{"otel.scope.name", "service.name"}
	if !slices.Equal(stats.ResourceLabels, want) {
		t.Errorf("resource labels = %q, want %q", stats.ResourceLabels, want)
	}
}

func TestStream_ResourceLabelsDoNotDependOnOrder(t *testing.T) {
	// The same series, m{a="1"}, once with a from the resource and once from
	// a data point: a is the instrumentation's whichever comes first.
	fromResource := doc([]string{attr("a", str("1"))}, noScope, metricOf("m", "gauge", point()))
	fromPoint := doc(nil, noScope, metricOf("m", "gauge", point(attr("a", str("1")))))

	for name, in := range map[string]string{
		"resource first": fromResource + "\n" + fromPoint,
		"point first":    fromPoint + "\n" + fromResource,
	} {
		series, stats := mustStream(t, in)

		if len(series) != 1 || len(stats.ResourceLabels) != 0 {
			t.Errorf("%s: series = %q, resource labels = %q; want one series and no resource label", name, series, stats.ResourceLabels)
		}
	}
}

func TestStream_ResourceLabelsAreKnownToBeNone(t *testing.T) {
	_, stats := mustStream(t, doc(nil, noScope, metricOf("m", "gauge", point(attr("a", str("1"))))))

	if stats.ResourceLabels == nil || len(stats.ResourceLabels) != 0 {
		t.Errorf("resource labels = %#v, want empty and non-nil: the source can tell", stats.ResourceLabels)
	}
}

func TestStream_RepeatedExportsDeliverEachSeriesOnce(t *testing.T) {
	export := doc([]string{attr("service.name", str("api"))}, `{"name":"lib"}`,
		metricOf("m_total", "counter", point(attr("a", str("1"))), point(attr("a", str("2")))))
	// The second export carries the same int64 once as a string, once as a
	// number.
	asString := doc(nil, noScope, metricOf("n", "gauge", point(attr("id", `{"intValue":"7"}`))))
	asNumber := doc(nil, noScope, metricOf("n", "gauge", point(attr("id", `{"intValue":7}`))))

	series, stats := mustStream(t, strings.Join([]string{export, export, asString, asNumber, export}, "\n"))

	want := []string{
		`m_total{a="1",otel.scope.name="lib",service.name="api"}`,
		`m_total{a="2",otel.scope.name="lib",service.name="api"}`,
		`n{id="7"}`,
	}
	if !slices.Equal(series, want) {
		t.Errorf("series = %q, want %q", series, want)
	}
	if stats.TotalSeries != 3 || len(stats.Warnings) != 0 {
		t.Errorf("total = %d, warnings = %q: repeats are normal in a cumulative stream", stats.TotalSeries, stats.Warnings)
	}
}

func TestStream_DistinctAttributesThatResolveToOneSeriesCountOnce(t *testing.T) {
	// Both points end up as m{host="a"}: the resource's host is hidden by the
	// point's in one, and is the only one in the other.
	in := doc([]string{attr("host", str("a"))}, noScope,
		metricOf("m", "gauge", point(attr("host", str("a"))), point()))

	series, stats := mustStream(t, in)

	if len(series) != 1 || stats.TotalSeries != 1 {
		t.Errorf("series = %q, total = %d", series, stats.TotalSeries)
	}
}

func TestStream_DocumentLayout(t *testing.T) {
	one := doc(nil, noScope, metricOf("a", "gauge", point()))
	two := doc(nil, noScope, metricOf("b", "gauge", point()))
	pretty := "{\n  \"resourceMetrics\": [\n    {\n      \"scopeMetrics\": [{\"metrics\": [{\"name\": \"c\", \"gauge\": {\"dataPoints\": [{}]}}]}]\n    }\n  ]\n}\n"
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{"one per line", one + "\n" + two + "\n", []string{"a{}", "b{}"}},
		{"no final newline", one + "\n" + two, []string{"a{}", "b{}"}},
		{"CRLF and blank lines", one + "\r\n\r\n" + two + "\r\n", []string{"a{}", "b{}"}},
		{"back to back", one + two, []string{"a{}", "b{}"}},
		{"pretty-printed", pretty, []string{"c{}"}},
		{"ExportMetricsServiceRequest with unknown fields at every level",
			`{"resourceMetrics":[{"resource":{"attributes":[],"droppedAttributesCount":3,"entityRefs":[]},"schemaUrl":"x",` +
				`"scopeMetrics":[{"scope":{"name":"","attributes":[{"key":"k","value":{"stringValue":"v"}}]},"schemaUrl":"y",` +
				`"metrics":[{"name":"d","description":"x","unit":"s","metadata":[{"key":"prometheus.type","value":{"stringValue":"gauge"}}],` +
				`"gauge":{"dataPoints":[{"startTimeUnixNano":"1","timeUnixNano":2,"asInt":"not read","flags":1,` +
				`"exemplars":[{"traceId":"5B8EFFF798038103D269B633813FC60C","asDouble":1}]}]}}]}]}],"future":{"x":[1,2]}}`,
			[]string{"d{}"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			series, _ := mustStream(t, tt.in)

			if !slices.Equal(series, tt.want) {
				t.Errorf("series = %q, want %q", series, tt.want)
			}
		})
	}
}

func TestStream_UnnamedMetricsAreSkippedWithOneWarning(t *testing.T) {
	in := doc(nil, noScope, metricOf("", "gauge", point()), metricOf("ok", "gauge", point()), `{"gauge":{"dataPoints":[{}]}}`)

	series, stats := mustStream(t, in)

	if !slices.Equal(series, []string{"ok{}"}) {
		t.Errorf("series = %q", series)
	}
	if len(stats.Warnings) != 1 || stats.Warnings[0] != "2 metrics without a name were skipped" {
		t.Errorf("warnings = %q", stats.Warnings)
	}
}

func TestStream_UnusableAttributeKeysAreIgnoredWithOneWarning(t *testing.T) {
	in := doc([]string{attr("", str("x"))}, noScope,
		metricOf("m", "gauge", point(attr("__name__", str("other")), attr("a", str("1")))))

	series, stats := mustStream(t, in)

	if !slices.Equal(series, []string{`m{a="1"}`}) {
		t.Errorf("series = %q", series)
	}
	want := "2 attributes with an empty key or the reserved key __name__ were ignored"
	if len(stats.Warnings) != 1 || stats.Warnings[0] != want {
		t.Errorf("warnings = %q, want %q", stats.Warnings, want)
	}
}

func TestStream_EmptyInputWarns(t *testing.T) {
	for _, in := range []string{"", " \n\t\n", "{}", `{"resourceMetrics":[]}`, doc(nil, noScope, metricOf("m", "gauge"))} {
		series, stats := mustStream(t, in)

		if len(series) != 0 || stats.TotalSeries != 0 {
			t.Errorf("%q: series = %q, stats = %+v", in, series, stats)
		}
		if len(stats.Warnings) != 1 || stats.Warnings[0] != "the input contains no metric data points" {
			t.Errorf("%q: warnings = %q", in, stats.Warnings)
		}
	}
}

func TestStream_MalformedInput(t *testing.T) {
	valid := doc(nil, noScope, metricOf("m", "gauge", point()))
	inMetric := func(m string) string { return doc(nil, noScope, m) }
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{"binary protobuf, length-prefixed", "\x00\x00\x00\x2a\x0a\x28SECRET", []string{"document 1", "not OTLP JSON", "binary protobuf"}},
		{"zstd", "\x28\xb5\x2f\xfdSECRET", []string{"not OTLP JSON", "compressed"}},
		{"gzip", "\x1f\x8b\x08\x00SECRET", []string{"not OTLP JSON"}},
		{"Prometheus text", "# TYPE SECRET gauge\nSECRET 1\n", []string{"not OTLP JSON", "byte offset 0"}},
		{"garbage after a document", valid + "\nSECRET", []string{"document 2", "not OTLP JSON", "byte offset " + strconv.Itoa(len(valid)+1)}},
		{"truncated document", valid + "\n" + valid[:40], []string{"document 2", "ends inside"}},
		{"top-level array", `["SECRET"]`, []string{"document 1", "the document", "an object"}},
		{"top-level string", `"SECRET"`, []string{"an object"}},
		{"resourceMetrics not an array", `{"resourceMetrics":{"SECRET":1}}`, []string{"field resourceMetrics:", "an array"}},
		{"resource not an object", `{"resourceMetrics":[{"resource":["SECRET"]}]}`, []string{"resourceMetrics.0.resource", "an object", "found an array"}},
		{"attributes not an array", `{"resourceMetrics":[{"resource":{"attributes":{"k":"SECRET"}}}]}`, []string{"resource.attributes", "an array"}},
		{"attribute key a number", `{"resourceMetrics":[{"resource":{"attributes":[{"key":12345678901234567890}]}}]}`, []string{"attributes.0.key", "a string", "found a number"}},
		{"scopeMetrics not an array", `{"resourceMetrics":[{"scopeMetrics":"SECRET"}]}`, []string{"scopeMetrics", "an array"}},
		{"scope name a number", `{"resourceMetrics":[{"scopeMetrics":[{"scope":{"name":98765432109876543210}}]}]}`, []string{"scope.name", "a string"}},
		{"metrics not an array", `{"resourceMetrics":[{"scopeMetrics":[{"metrics":{}}]}]}`, []string{"metrics", "an array"}},
		{"metric name a number", inMetric(`{"name":1}`), []string{"metrics.0.name", "a string"}},
		{"gauge an array", inMetric(`{"name":"m","gauge":[]}`), []string{"gauge", "an object"}},
		{"dataPoints an object", inMetric(`{"name":"m","gauge":{"dataPoints":{}}}`), []string{"dataPoints", "an array"}},
		{"isMonotonic a string", inMetric(`{"name":"m","sum":{"isMonotonic":"SECRET"}}`), []string{"isMonotonic", "true or false"}},
		{"point attributes a string", inMetric(`{"name":"m","gauge":{"dataPoints":[{"attributes":"SECRET"}]}}`), []string{"dataPoints.0.attributes", "an array"}},
		{"attribute value a string", inMetric(metricOf("m", "gauge", point(`{"key":"k","value":"SECRET"}`))), []string{"value", "an object"}},
		{"malformed intValue", inMetric(metricOf("m", "gauge", point(attr("k", `{"intValue":"SECRET"}`)))), []string{"document 1", "intValue"}},
		{"malformed resource value", doc([]string{attr("k", `{"doubleValue":"SECRET"}`)}, noScope), []string{"doubleValue"}},
		{"two data kinds", inMetric(`{"name":"m","gauge":{},"sum":{}}`), []string{`metric "m"`, "more than one of gauge, sum"}},
		{"two value kinds in a point", inMetric(metricOf("m", "gauge", point(attr("k", `{"stringValue":"a","boolValue":true}`)))),
			[]string{`metric "m"`, `attribute "k"`, "more than one"}},
		{"two value kinds in the resource", doc([]string{attr("k", `{"stringValue":"a","boolValue":true}`)}, noScope),
			[]string{`resource attribute "k"`, "more than one"}},
		{"nesting beyond the decoder's depth", `{"resourceMetrics":` + strings.Repeat("[", 10001) + strings.Repeat("]", 10001) + `}`,
			[]string{"not OTLP JSON"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := stream(t, tt.in)

			if err == nil {
				t.Fatal("Stream succeeded on malformed input")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q lacks %q", err, want)
				}
			}
			for _, leak := range []string{"SECRET", "1234567890", "9876543210"} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("error %q repeats the input", err)
				}
			}
		})
	}
}

func TestStream_ErrorsQuoteNamesSafely(t *testing.T) {
	long := strings.Repeat("x", 1000) + "\x1b[2J"
	in := doc(nil, noScope, `{"name":`+strconv.Quote(long)+`,"gauge":{},"sum":{}}`)

	_, _, err := stream(t, in)

	if err == nil || strings.Contains(err.Error(), "\x1b") || len(err.Error()) > 600 {
		t.Errorf("error = %q: a name must be bounded and escaped", err)
	}
}

func TestStream_DocumentSizeLimit(t *testing.T) {
	small := doc(nil, noScope, metricOf("m", "gauge", point()))
	tests := []struct {
		name  string
		limit int64
		in    string
		ok    bool
	}{
		{"a document exactly at the limit", int64(len(small)), small, true},
		{"a document one byte over the limit", int64(len(small)) - 1, small, false},
		{"documents each within the limit, together over it", int64(len(small)) + 1, small + "\n" + small + "\n" + small, true},
		{"whitespace before a document counts toward it", int64(len(small)), "\n" + small, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src, err := New(Options{Target: "-", Stdin: strings.NewReader(tt.in)})
			if err != nil {
				t.Fatal(err)
			}
			src.maxDocument = tt.limit

			_, err = src.Stream(context.Background(), &recorder{})

			if tt.ok && err != nil {
				t.Errorf("Stream: %v", err)
			}
			if !tt.ok && (err == nil || !strings.Contains(err.Error(), "exceeds the limit")) {
				t.Errorf("error = %v, want the size limit", err)
			}
		})
	}
}

func TestStream_RealDocumentLimitIs64MiB(t *testing.T) {
	// A document of spaces one byte past the cap, generated as it is read.
	src, err := New(Options{Target: "-", Stdin: &spaces{n: maxDocumentBytes + 1}})
	if err != nil {
		t.Fatal(err)
	}

	_, err = src.Stream(context.Background(), &recorder{})

	if err == nil || !strings.Contains(err.Error(), "exceeds the limit of 64 MiB") {
		t.Errorf("error = %v, want the 64 MiB limit named", err)
	}
}

// spaces reads as n bytes of whitespace.
type spaces struct{ n int64 }

func (s *spaces) Read(p []byte) (int, error) {
	if s.n == 0 {
		return 0, errors.New("spaces: read past the end")
	}
	n := min(int64(len(p)), s.n)
	for i := range n {
		p[i] = ' '
	}
	s.n -= n
	return int(n), nil
}

func TestStream_File(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.jsonl")
	if err := os.WriteFile(path, []byte(doc(nil, noScope, metricOf("m", "gauge", point()))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	src, err := New(Options{Target: path})
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}

	stats, err := src.Stream(context.Background(), rec)

	if err != nil || stats.TotalSeries != 1 || !slices.Equal(rec.series, []string{"m{}"}) {
		t.Errorf("err = %v, stats = %+v, series = %q", err, stats, rec.series)
	}
}

func TestStream_MissingFile(t *testing.T) {
	src, err := New(Options{Target: filepath.Join(t.TempDir(), "absent.jsonl")})
	if err != nil {
		t.Fatal(err)
	}

	_, err = src.Stream(context.Background(), &recorder{})

	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "absent.jsonl") {
		t.Errorf("error = %v", err)
	}
}

// failingReader returns its data, then err.
type failingReader struct {
	data string
	err  error
}

func (r *failingReader) Read(p []byte) (int, error) {
	if r.data == "" {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func TestStream_ReadErrorsAreReported(t *testing.T) {
	broken := errors.New("disk on fire")
	src, err := New(Options{Target: "-", Stdin: &failingReader{data: `{"resourceMetrics":[`, err: broken}})
	if err != nil {
		t.Fatal(err)
	}

	_, err = src.Stream(context.Background(), &recorder{})

	if !errors.Is(err, broken) || !strings.Contains(err.Error(), "read OTLP input") {
		t.Errorf("error = %v, want the read error", err)
	}
}

func TestStream_AWrappedEOFInsideADocumentIsATruncation(t *testing.T) {
	src, err := New(Options{Target: "-", Stdin: &failingReader{data: `{"resourceMetrics":[`, err: fmt.Errorf("pipe: %w", io.EOF)}})
	if err != nil {
		t.Fatal(err)
	}

	_, err = src.Stream(context.Background(), &recorder{})

	if err == nil || !strings.Contains(err.Error(), "ends inside") {
		t.Errorf("error = %v, want a truncated document, not a clean end", err)
	}
}

func TestStream_SinkErrorStopsTheStream(t *testing.T) {
	stop := errors.New("full")
	rec := &recorder{onSeries: func(int) error { return stop }}

	stats, err := streamTo(context.Background(), t, doc(nil, noScope, metricOf("m", "gauge", point(), point(attr("a", str("1"))))), rec)

	if !errors.Is(err, stop) || len(rec.series) != 1 || stats.TotalSeries != 0 {
		t.Errorf("err = %v, series = %q, total = %d", err, rec.series, stats.TotalSeries)
	}
}

func TestNew_Validates(t *testing.T) {
	tests := []struct {
		name string
		opts Options
	}{
		{"empty target", Options{}},
		{"stdin without a reader", Options{Target: "-"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := New(tt.opts); err == nil {
				t.Error("New accepted invalid options")
			}
		})
	}
}
