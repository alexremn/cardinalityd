package otlp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"unicode/utf8"

	"github.com/alexremn/cardinalityd/internal/source"
)

// contractSink records the series it gets, in order, and the first one the
// source.Series contract forbids, or that arrives twice.
type contractSink struct {
	seen   map[string]struct{}
	order  []string
	broken error
}

func (c *contractSink) Series(s source.Series) error {
	c.broken = check(s, c.seen)
	c.order = append(c.order, notation(s))
	return c.broken
}

func check(s source.Series, seen map[string]struct{}) error {
	if s.Metric == "" || len(s.Metric) > source.MaxNameBytes || !utf8.ValidString(s.Metric) {
		return fmt.Errorf("series with a metric name the analysis cannot take: %v", s)
	}
	for i, l := range s.Labels {
		if l.Name == "" || l.Name == "__name__" || l.Value == "" || len(l.Name) > source.MaxNameBytes || !utf8.ValidString(l.Name) {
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
	m := `{"name":"m","sum":{"dataPoints":[` + p + `],"isMonotonic":true}}`
	for _, seed := range []string{
		line,
		doc([]string{attr("a", str("r")), attr("c", `{}`)}, `{"name":"s","version":"1"}`, metricOf("m", "counter", p, p)),
		doc(nil, noScope, metricOf("m", "gauge", point(attr("x", `{"arrayValue":{"values":[{"doubleValue":"NaN"},{"bytesValue":"aGk="}]}}`)))),
		doc(nil, noScope, metricOf("", "gauge", point()), `{"name":"h","histogram":{"dataPoints":[{}]}}`),
		"{}\n{}",
		"\x00\x00\x00\x01\x0a",
		`{"resourceSpans":[{"scopeSpans":[]}]}` + "\n" + `{"resource_metrics":[]}`,
		// Each order that holds a value until the field it needs arrives.
		`{"resourceMetrics":[{"scopeMetrics":[{"scope":{"name":"s"},"metrics":[` + m + `]}],"resource":{"attributes":[` + attr("r", str("1")) + `]}}]}`,
		`{"resourceMetrics":[{"resource":{},"scopeMetrics":[{"metrics":[` + m + `],"scope":{"version":"2"}}]}]}`,
		`{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"sum":{"isMonotonic":true,"dataPoints":[` + p + `]},"name":"m"}]}]}]}`,
		doc(nil, noScope, `{"name":"m","gauge":{"dataPoints":[{"attributes":[{"value":{"kvlistValue":{"values":[`+
			`{"key":"b","value":{"intValue":1e1}},{"value":{},"key":"a"}]}},"key":"k"}]}]}}`),
	} {
		f.Add([]byte(seed))
	}
	// Inputs of the reference model's alphabet, which it covers.
	for i := range 8 {
		g := gen{rand.New(rand.NewPCG(uint64(i), 2))}
		f.Add([]byte(g.input(g.docs())))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		whole := streamFuzz(t, bytes.NewReader(data))
		// What the source accepts and the reference model covers, the source
		// delivers as the model does.
		if whole.err == "" {
			if docs, ok := modelInput(data); ok {
				if want, _ := modelSeries(docs); !slices.Equal(whole.series, want) {
					t.Fatalf("series %q, the model %q", whole.series, want)
				}
			}
		}
		// Chunks of any size deliver the same, and fail alike.
		for _, r := range []io.Reader{iotest.OneByteReader(bytes.NewReader(data)), iotest.HalfReader(bytes.NewReader(data))} {
			if got := streamFuzz(t, r); !slices.Equal(got.series, whole.series) || got.err != whole.err {
				t.Fatalf("chunked: %q (%s), whole: %q (%s)", got.series, got.err, whole.series, whole.err)
			}
		}
		// A prefix delivers what the whole input delivers first, and nothing
		// else: a series is built only from complete data.
		if prefix := streamFuzz(t, bytes.NewReader(data[:len(data)/2])); len(prefix.series) > len(whole.series) ||
			!slices.Equal(prefix.series, whole.series[:len(prefix.series)]) {
			t.Fatalf("prefix: %q, whole: %q", prefix.series, whole.series)
		}
	})
}

// fuzzRun is what one stream delivered and how it ended.
type fuzzRun struct {
	series []string
	err    string
}

func streamFuzz(t *testing.T, r io.Reader) fuzzRun {
	t.Helper()
	src, err := New(Options{Target: "-", Stdin: r})
	if err != nil {
		t.Fatal(err)
	}
	sink := &contractSink{seen: map[string]struct{}{}}
	stats, err := src.Stream(context.Background(), sink)
	if sink.broken != nil {
		t.Fatal(sink.broken)
	}
	if err == nil && stats.TotalSeries != uint64(len(sink.order)) {
		t.Errorf("total = %d, delivered %d", stats.TotalSeries, len(sink.order))
	}
	run := fuzzRun{series: sink.order}
	if err != nil {
		run.err = err.Error()
	}
	return run
}

// FuzzScannerSkip holds the scanner to encoding/json: a single value is
// skipped without error exactly when json.Valid accepts it, nesting beyond
// maxDepth aside.
func FuzzScannerSkip(f *testing.F) {
	for _, seed := range []string{
		`{"a":[1,-2.5e+3,true,false,null,"xé\n"]}`, `"\ud800"`, `[]`, `{}`, `0`, `-0.0E-1`, `01`, `1.`, `.5`,
		`"a` + "\x01" + `"`, `{"a" 1}`, `[1,]`, `{"a":1,}`, `nul`, `"\x"`, " [ 1 , 2 ] ", "\xff", `"` + "\xff" + `"`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		// The same input, read whole, a byte at a time and in halves: every
		// refill and every token across a buffer boundary.
		whole := scanFuzz(bytes.NewReader(data))
		for _, r := range []io.Reader{iotest.OneByteReader(bytes.NewReader(data)), iotest.HalfReader(bytes.NewReader(data))} {
			if got := scanFuzz(r); got.err != whole.err || !bytes.Equal(got.captured, whole.captured) || got.text != whole.text {
				t.Fatalf("chunked: %+v, whole: %+v", got, whole)
			}
		}
		if strings.Contains(whole.err, errTooDeep.Error()) {
			return
		}
		valid := json.Valid(data)
		if (whole.err == "") != valid {
			t.Fatalf("scanner: %q, json.Valid: %v, input %q", whole.err, valid, data)
		}
		if !valid {
			return
		}
		// A captured value is the value exactly, without the space around it.
		if trimmed := bytes.Trim(data, " \t\n\r"); !bytes.Equal(whole.captured, trimmed) {
			t.Fatalf("captured %q, the value is %q", whole.captured, trimmed)
		}
		// A string reads as encoding/json decodes it.
		var want string
		if json.Unmarshal(data, &want) == nil && whole.text != want {
			t.Fatalf("string read as %q, encoding/json reads %q", whole.text, want)
		}
	})
}

// scanResult is how the scanner read one value.
type scanResult struct {
	err      string
	captured []byte
	text     string // the value read again as a string, if it is one
}

func scanFuzz(r io.Reader) scanResult {
	sc := newScanner(r, 0)
	raw, err := sc.captured(1<<30, nil)
	if err == nil {
		if _, rest := sc.peek(); !errors.Is(rest, errEndOfInput) {
			err = fmt.Errorf("more after the value: %w", rest)
		}
	}
	if err != nil {
		return scanResult{err: err.Error()}
	}
	res := scanResult{captured: raw}
	if raw[0] == '"' {
		str, _ := newBytesScanner(raw, 0).str(1 << 30)
		res.text = str.text
	}
	return res
}
