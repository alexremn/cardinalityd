package otlp

import (
	"context"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
)

// canonical is the series every spelling of the order test describes.
const canonical = `m_total{a="1",otel.scope.name="lib",service.name="api"}`

func TestStream_FieldOrders(t *testing.T) {
	res := `{"attributes":[` + attr("service.name", str("api")) + `]}`
	sc := `{"name":"lib"}`
	pt := point(attr("a", str("1")))
	sum := `{"dataPoints":[` + pt + `],"aggregationTemporality":2,"isMonotonic":true}`
	m := `{"name":"m_total","sum":` + sum + `}`
	tests := []struct {
		name string
		in   string
	}{
		{"as exporters write it", `{"resourceMetrics":[{"resource":` + res + `,"scopeMetrics":[{"scope":` + sc + `,"metrics":[` + m + `]}]}]}`},
		{"resource after scopeMetrics", `{"resourceMetrics":[{"scopeMetrics":[{"scope":` + sc + `,"metrics":[` + m + `]}],"resource":` + res + `}]}`},
		{"scope after metrics", `{"resourceMetrics":[{"resource":` + res + `,"scopeMetrics":[{"metrics":[` + m + `],"scope":` + sc + `}]}]}`},
		{"name after the data kind", `{"resourceMetrics":[{"resource":` + res + `,"scopeMetrics":[{"scope":` + sc +
			`,"metrics":[{"sum":` + sum + `,"name":"m_total"}]}]}]}`},
		{"isMonotonic before dataPoints", `{"resourceMetrics":[{"resource":` + res + `,"scopeMetrics":[{"scope":` + sc +
			`,"metrics":[{"name":"m_total","sum":{"isMonotonic":true,"dataPoints":[` + pt + `]}}]}]}]}`},
		{"attributes after the values of a point", `{"resourceMetrics":[{"resource":` + res + `,"scopeMetrics":[{"scope":` + sc +
			`,"metrics":[{"name":"m_total","sum":{"dataPoints":[{"asDouble":1,"timeUnixNano":"1","attributes":[` +
			attr("a", str("1")) + `]}],"isMonotonic":true}}]}]}]}`},
		{"everything reversed", `{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"sum":{"isMonotonic":true,"dataPoints":[` + pt +
			`]},"name":"m_total"}],"scope":` + sc + `}],"resource":` + res + `}]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			series, stats := mustStream(t, tt.in)

			if !slices.Equal(series, []string{canonical}) {
				t.Errorf("series = %q, want %q", series, canonical)
			}
			if stats.MetricTypes["m_total"] != source.TypeCounter {
				t.Errorf("type = %q, want counter", stats.MetricTypes["m_total"])
			}
		})
	}
}

func TestStream_MissingResourceOrScope(t *testing.T) {
	m := metricOf("m", "gauge", point(attr("a", str("1"))))
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"no resource", `{"resourceMetrics":[{"scopeMetrics":[{"scope":{"name":"lib"},"metrics":[` + m + `]}]}]}`, `m{a="1",otel.scope.name="lib"}`},
		{"no scope", `{"resourceMetrics":[{"resource":{"attributes":[` + attr("r", str("x")) + `]},"scopeMetrics":[{"metrics":[` + m + `]}]}]}`, `m{a="1",r="x"}`},
		{"null resource and scope", `{"resourceMetrics":[{"resource":null,"scopeMetrics":[{"scope":null,"metrics":[` + m + `]}]}]}`, `m{a="1"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			series, _ := mustStream(t, tt.in)

			if !slices.Equal(series, []string{tt.want}) {
				t.Errorf("series = %q, want %q", series, tt.want)
			}
		})
	}
}

// manyPoints is a list of n data points of about 60 bytes each.
func manyPoints(n int) string {
	points := make([]string, 0, n)
	for i := range n {
		points = append(points, point(attr("id", str(strconv.Itoa(i)))))
	}
	return strings.Join(points, ",")
}

func TestStream_OrdersThatWouldNeedUnboundedBuffering(t *testing.T) {
	// More than the 1 MiB that is held while the field that must come first
	// has not arrived.
	big := manyPoints(20_000)
	metrics := `[{"name":"m","gauge":{"dataPoints":[` + big + `]}}]`
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"scopeMetrics before resource", `{"resourceMetrics":[{"scopeMetrics":[{"scope":{},"metrics":` + metrics + `}],"resource":{}}]}`,
			"field resourceMetrics.0.resource must come before scopeMetrics"},
		{"metrics before scope", `{"resourceMetrics":[{"resource":{},"scopeMetrics":[{"metrics":` + metrics + `,"scope":{}}]}]}`,
			"field resourceMetrics.0.scopeMetrics.0.scope must come before metrics"},
		{"data kind before name", `{"resourceMetrics":[{"resource":{},"scopeMetrics":[{"scope":{},"metrics":[{"gauge":{"dataPoints":[` +
			big + `]},"name":"m"}]}]}]}`, "field resourceMetrics.0.scopeMetrics.0.metrics.0.name must come before gauge"},
		// Left out altogether, a resource or scope is known to be empty only
		// at the end of the object that would hold it.
		{"no resource at all", `{"resourceMetrics":[{"scopeMetrics":[{"scope":{},"metrics":` + metrics + `}]}]}`,
			"field resourceMetrics.0.resource must come before scopeMetrics"},
		{"no scope at all", `{"resourceMetrics":[{"resource":{},"scopeMetrics":[{"metrics":` + metrics + `}]}]}`,
			"field resourceMetrics.0.scopeMetrics.0.scope must come before metrics"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			series, _, err := stream(t, tt.in)

			if err == nil || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), "1 MiB") {
				t.Errorf("error = %v, want %q and the 1 MiB limit", err, tt.want)
			}
			if len(series) != 0 {
				t.Errorf("%d series delivered without the field that identifies them", len(series))
			}
		})
	}
}

func TestStream_ElementLimits(t *testing.T) {
	long := strings.Repeat("x", 70<<10)
	huge := strings.Repeat("x", 300<<10)
	quarter := strings.Repeat("x", 250<<10)
	empties := strings.Repeat("{},", 400_000) + "{}"
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{"metric name", doc(nil, noScope, metricOf(long, "gauge", point())), []string{"metrics.0.name", "1024 bytes"}},
		{"scope name", doc(nil, `{"name":"`+huge+`"}`, metricOf("m", "gauge", point())), []string{"scope.name", "256 KiB"}},
		{"scope version", doc(nil, `{"version":"`+huge+`"}`, metricOf("m", "gauge", point())), []string{"scope.version", "256 KiB"}},
		{"one attribute", doc(nil, noScope, metricOf("m", "gauge", point(attr("k", str(huge))))), []string{"dataPoints.0.attributes.0", "256 KiB"}},
		{"a resource's attributes", doc([]string{attr("a", str(quarter)), attr("b", str(quarter)), attr("c", str(quarter)),
			attr("d", str(quarter)), attr("e", str(quarter))}, noScope, metricOf("m", "gauge", point())), []string{"resource.attributes", "1 MiB"}},
		{"a data point's attributes of empty elements", doc(nil, noScope, metricOf("m", "gauge", `{"attributes":[`+empties+`]}`)),
			[]string{"dataPoints.0.attributes", "1 MiB"}},
		{"nesting", doc(nil, noScope, `{"name":"m","future":`+strings.Repeat("[", 200)+strings.Repeat("]", 200)+`}`),
			[]string{"nested deeper than 128 levels"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := stream(t, tt.in)

			if err == nil {
				t.Fatal("Stream succeeded")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q lacks %q", err, want)
				}
			}
			if strings.Contains(err.Error(), "xxxx") {
				t.Errorf("error %q repeats the input", err)
			}
		})
	}
}

// generated reads as head, then n copies of fill, then tail, without
// holding more than one copy.
type generated struct {
	parts []string
	fill  string
	n     int
	cur   string
}

func newGenerated(head, fill string, n int, tail string) *generated {
	return &generated{parts: []string{head, tail}, fill: fill, n: n}
}

// Read fills p as a file would.
func (g *generated) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		if g.cur == "" && !g.advance() {
			break
		}
		c := copy(p[n:], g.cur)
		g.cur = g.cur[c:]
		n += c
	}
	if n == 0 {
		return 0, io.EOF
	}
	return n, nil
}

func (g *generated) advance() bool {
	switch {
	case len(g.parts) == 2:
		g.cur, g.parts = g.parts[0], g.parts[1:]
	case g.n > 0:
		g.cur = g.fill
		g.n--
	case len(g.parts) == 1:
		g.cur, g.parts = g.parts[0], nil
	default:
		return false
	}
	return true
}

func TestStream_DocumentsOfAnySizeStream(t *testing.T) {
	// 66 MiB, past what one document could be when documents were decoded
	// whole, in one string and one array that are skipped: neither is held.
	chunk := strings.Repeat("abcdefgh", 128)
	head := `{"resourceMetrics":[{"resource":{},"scopeMetrics":[{"scope":{},"metrics":[{"name":"m","description":"`
	mid := `","gauge":{"dataPoints":[` + point(attr("a", str("1"))) + `],"future":[`
	tail := `0]}}]}]}]}`
	in := io.MultiReader(newGenerated(head, chunk, 34<<10, mid), newGenerated("", "123456789,", 32<<17, tail))
	src, err := New(Options{Target: "-", Stdin: in})
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}

	_, err = src.Stream(context.Background(), rec)

	if err != nil || !slices.Equal(rec.series, []string{`m{a="1"}`}) {
		t.Errorf("error = %v, series = %q", err, rec.series)
	}
}

func TestStream_TypesOnlyForDeliveredSeries(t *testing.T) {
	metrics := make([]string, 0, 1000)
	for i := range 1000 {
		metrics = append(metrics, metricOf("empty_"+strconv.Itoa(i), "gauge"))
	}
	in := doc(nil, noScope, append(metrics, metricOf("m", "gauge", point()))...)

	_, stats := mustStream(t, in)

	if len(stats.MetricTypes) != 1 || stats.MetricTypes["m"] != source.TypeGauge {
		t.Errorf("types = %d entries, m = %q; want only the metric with a series", len(stats.MetricTypes), stats.MetricTypes["m"])
	}
}

func TestStream_EscapedKeysAndNames(t *testing.T) {
	// Keys are matched after their escapes are decoded, as encoding/json
	// does, and names keep what the escapes say.
	in := `{"resourceMetrics":[{"resource":{},"scopeMetrics":[{"scope":{"name":"lib\/v2"},"metrics":[` +
		`{"name":"café_total","gauge":{"dataPoints":[{}]}}]}]}]}`

	series, _ := mustStream(t, in)

	if !slices.Equal(series, []string{`café_total{otel.scope.name="lib/v2"}`}) {
		t.Errorf("series = %q", series)
	}
}

func TestStream_DuplicateFields(t *testing.T) {
	for _, in := range []string{
		doc(nil, noScope, `{"name":"a","gauge":{},"gauge":{}}`),
		doc(nil, noScope, `{"name":"a","name":"b","gauge":{"dataPoints":[{}]}}`),
		doc(nil, noScope, `{"name":"a","gauge":{"dataPoints":[{"attributes":[],"attributes":[]}]}}`),
		`{"resourceMetrics":[{"resource":{},"resource":{}}]}`,
	} {
		_, _, err := stream(t, in)

		if err == nil || !strings.Contains(err.Error(), "appears twice") {
			t.Errorf("%s: error = %v, want a repeated field", in, err)
		}
	}
}

func TestStream_NullIsNotADocument(t *testing.T) {
	_, _, err := stream(t, "null")

	if err == nil || !strings.Contains(err.Error(), "expected an object, found null") {
		t.Errorf("error = %v", err)
	}
}
