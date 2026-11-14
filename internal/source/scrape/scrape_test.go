package scrape

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/alexremn/cardinalityd/internal/source"
)

// recorder is a sink that copies every series it is handed.
type recorder struct {
	series     []source.Series
	failAt     int // 1-based series number whose delivery fails; 0 never
	err        error
	onSeries   func(n int)
	aggregates int
}

func (r *recorder) Series(s source.Series) error {
	r.series = append(r.series, source.Series{Metric: s.Metric, Labels: slices.Clone(s.Labels)})
	if r.onSeries != nil {
		r.onSeries(len(r.series))
	}
	if r.failAt == len(r.series) {
		return r.err
	}
	return nil
}

func (r *recorder) EndMetric(source.MetricEnd) error {
	r.aggregates++
	return nil
}

func (r *recorder) Summary(source.MetricSummary) error {
	r.aggregates++
	return nil
}

// render formats series as metric{name="value",...} for readable comparisons.
func render(series []source.Series) []string {
	out := make([]string, 0, len(series))
	for _, s := range series {
		var b strings.Builder
		b.WriteString(s.Metric)
		b.WriteByte('{')
		for i, l := range s.Labels {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, "%s=%q", l.Name, l.Value)
		}
		b.WriteByte('}')
		out = append(out, b.String())
	}
	return out
}

func mustNew(t *testing.T, opts Options) *Source {
	t.Helper()
	src, err := New(opts)
	if err != nil {
		t.Fatalf("New(%+v): %v", opts, err)
	}
	return src
}

// streamWith runs src against a fresh recorder and checks that no
// aggregate-only sink method was called.
func streamWith(ctx context.Context, t *testing.T, src *Source, rec *recorder) ([]string, source.Stats, error) {
	t.Helper()
	stats, err := src.Stream(ctx, rec)
	if rec.aggregates != 0 {
		t.Errorf("EndMetric/Summary called %d times", rec.aggregates)
	}
	return render(rec.series), stats, err
}

func streamStdin(t *testing.T, body string) ([]string, source.Stats, error) {
	t.Helper()
	src := mustNew(t, Options{Target: "-", Stdin: strings.NewReader(body)})
	return streamWith(context.Background(), t, src, &recorder{})
}

func TestNew_Validation(t *testing.T) {
	stdin := strings.NewReader("")
	tests := []struct {
		name    string
		opts    Options
		wantErr bool
	}{
		{"empty target", Options{}, true},
		{"ftp scheme", Options{Target: "ftp://host/metrics"}, true},
		{"file scheme", Options{Target: "file:///tmp/metrics.prom"}, true},
		{"no host", Options{Target: "http:///metrics"}, true},
		{"port without host", Options{Target: "http://:9100/metrics"}, true},
		{"unparsable URL", Options{Target: "http://[::1/metrics"}, true},
		{"stdin without reader", Options{Target: "-"}, true},
		{"negative limit", Options{Target: "metrics.prom", MaxBodyBytes: -1}, true},
		{"http URL", Options{Target: "http://localhost:9100/metrics"}, false},
		{"https URL", Options{Target: "https://example.com/metrics"}, false},
		{"upper-case scheme", Options{Target: "HTTP://EXAMPLE.com/metrics"}, false},
		{"IPv6 host", Options{Target: "http://[::1]:9100/metrics"}, false},
		{"relative file", Options{Target: "metrics.prom"}, false},
		{"missing file is not checked", Options{Target: "/does/not/exist.prom"}, false},
		{"stdin", Options{Target: "-", Stdin: stdin}, false},
		{"explicit limit", Options{Target: "-", Stdin: stdin, MaxBodyBytes: 1}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			src, err := New(tt.opts)

			// Assert
			if (err != nil) != tt.wantErr {
				t.Fatalf("New(%+v) error = %v, wantErr %v", tt.opts, err, tt.wantErr)
			}
			if (src == nil) != tt.wantErr {
				t.Fatalf("New(%+v) source = %v", tt.opts, src)
			}
		})
	}
}

func TestNew_AppliesDefaults(t *testing.T) {
	// Act
	src := mustNew(t, Options{Target: "http://localhost/metrics"})

	// Assert
	if src.client == nil || src.client.Timeout != 30*time.Second {
		t.Errorf("default client = %+v, want a 30s timeout", src.client)
	}
	if src.userAgent != "cardinalityd" {
		t.Errorf("default user agent = %q", src.userAgent)
	}
	if src.maxBody != DefaultMaxBodyBytes || DefaultMaxBodyBytes != 256<<20 {
		t.Errorf("default limit = %d", src.maxBody)
	}
}

func TestStream_LabelHandling(t *testing.T) {
	tests := []struct {
		name string
		body string
		want []string
	}{
		{"name excluded and labels sorted", "m{z=\"1\",a=\"2\"} 1\n", []string{`m{a="2",z="1"}`}},
		{"empty values dropped", "m{a=\"\",b=\"1\"} 1\n", []string{`m{b="1"}`}},
		{"only empty values", "m{a=\"\"} 1\n", []string{`m{}`}},
		{"no labels", "m 1\n", []string{`m{}`}},
		{"escaped values decoded", `m{a="x\"y",b="back\\slash",c="new\nline"} 1` + "\n",
			[]string{`m{a="x\"y",b="back\\slash",c="new\nline"}`}},
		{"UTF-8 names", `{"utf8.metric","my.label"="v"} 1` + "\n", []string{`utf8.metric{my.label="v"}`}},
		{"whitespace inside braces", "m{ a=\"1\" , b=\"2\" } 1\n", []string{`m{a="1",b="2"}`}},
		{"metadata, comments, timestamps", "# HELP m Help.\n# TYPE m counter\n# a comment\n\nm{a=\"1\"} 1 1700000000000\n",
			[]string{`m{a="1"}`}},
		{"histogram", "# TYPE req_seconds histogram\n" +
			"req_seconds_bucket{le=\"0.1\"} 1\nreq_seconds_bucket{le=\"1\"} 2\nreq_seconds_bucket{le=\"+Inf\"} 3\n" +
			"req_seconds_sum 1.5\nreq_seconds_count 3\n",
			[]string{`req_seconds_bucket{le="0.1"}`, `req_seconds_bucket{le="1.0"}`, `req_seconds_bucket{le="+Inf"}`,
				`req_seconds_sum{}`, `req_seconds_count{}`}},
		{"summary", "# TYPE rpc_seconds summary\n" +
			"rpc_seconds{quantile=\"0.5\"} 1\nrpc_seconds{quantile=\"0.99\"} 2\nrpc_seconds_sum 10\nrpc_seconds_count 5\n",
			[]string{`rpc_seconds{quantile="0.5"}`, `rpc_seconds{quantile="0.99"}`, `rpc_seconds_sum{}`, `rpc_seconds_count{}`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, stats, err := streamStdin(t, tt.body)

			// Assert
			if err != nil {
				t.Fatalf("Stream: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("series\n got: %q\nwant: %q", got, tt.want)
			}
			if stats.TotalSeries != uint64(len(tt.want)) || stats.Backend != "" || stats.BackendVersion != "" || len(stats.Warnings) != 0 {
				t.Errorf("stats = %+v", stats)
			}
		})
	}
}

func TestStream_RejectsInvalidSeries(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{"missing metric name", "ok 1\n{a=\"1\"} 1\nafter 1\n"},
		{"empty quoted metric name", "ok 1\n{\"\",a=\"1\"} 1\nafter 1\n"},
		{"duplicate label name", "ok 1\nm{a=\"1\",a=\"2\"} 1\nafter 1\n"},
		{"duplicate metric name", "ok 1\n{\"m\",__name__=\"n\"} 1\nafter 1\n"},
		{"duplicate label name, one value empty", "ok 1\nm{a=\"\",a=\"x\"} 1\nafter 1\n"},
		{"invalid UTF-8 label name", "ok 1\nm{\"\xff\"=\"1\"} 1\nafter 1\n"},
		{"empty label name", "ok 1\n{\"m\",\"\"=\"1\"} 1\nafter 1\n"},
		{"malformed line", "ok 1\nbad{ 2\nafter 1\n"},
		{"bad value", "ok 1\nm x\nafter 1\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, stats, err := streamStdin(t, tt.body)

			// Assert
			if err == nil || !strings.HasPrefix(err.Error(), "parse exposition: ") {
				t.Fatalf("err = %v, want a parse error", err)
			}
			if want := []string{`ok{}`}; !reflect.DeepEqual(got, want) {
				t.Errorf("delivered %q, want only %q", got, want)
			}
			if stats.TotalSeries != 1 {
				t.Errorf("TotalSeries = %d, want 1", stats.TotalSeries)
			}
		})
	}
}

func TestStream_ParseErrorIsBoundedAndKeepsCause(t *testing.T) {
	// Arrange
	body := "m{a=\"" + strings.Repeat("v", 10_000) + "\x01\"} x\n"

	// Act
	_, _, err := streamStdin(t, body)

	// Assert
	if err == nil {
		t.Fatal("want a parse error")
	}
	if msg := err.Error(); len(msg) > len("parse exposition: ")+maxQuoteBytes || strings.ContainsFunc(msg, unicode.IsControl) {
		t.Errorf("unbounded or unsanitised error (%d bytes): %.80q", len(msg), msg)
	}
	var numErr *strconv.NumError
	if !errors.As(err, &numErr) {
		t.Errorf("cause lost: %v", err)
	}
}

func TestStream_SinkErrorIsReturnedUnchanged(t *testing.T) {
	// Arrange
	errSink := errors.New("sink full")
	src := mustNew(t, Options{Target: "-", Stdin: strings.NewReader("a 1\nb 1\nc 1\n")})
	rec := &recorder{failAt: 2, err: errSink}

	// Act
	got, stats, err := streamWith(context.Background(), t, src, rec)

	// Assert
	if !errors.Is(err, errSink) {
		t.Fatalf("err = %v, want %v", err, errSink)
	}
	if want := []string{`a{}`, `b{}`}; !reflect.DeepEqual(got, want) {
		t.Errorf("delivered %q, want %q", got, want)
	}
	if stats.TotalSeries != 1 {
		t.Errorf("TotalSeries = %d, want 1", stats.TotalSeries)
	}
}

// reuseChecker records where each delivered label slice lives and copies it.
type reuseChecker struct {
	recorder
	backing []*source.Label
}

func (r *reuseChecker) Series(s source.Series) error {
	if len(s.Labels) > 0 {
		r.backing = append(r.backing, &s.Labels[0])
	}
	return r.recorder.Series(s)
}

func TestStream_ReusesLabelBufferAndCopiesStayCorrect(t *testing.T) {
	// Arrange
	body := "a{x=\"1\",y=\"2\"} 1\nb{x=\"3\"} 1\nc{p=\"4\",q=\"5\",r=\"6\"} 1\n"
	src := mustNew(t, Options{Target: "-", Stdin: strings.NewReader(body)})
	rec := &reuseChecker{}

	// Act
	stats, err := src.Stream(context.Background(), rec)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	want := []string{`a{x="1",y="2"}`, `b{x="3"}`, `c{p="4",q="5",r="6"}`}
	if got := render(rec.series); !reflect.DeepEqual(got, want) {
		t.Fatalf("copies\n got: %q\nwant: %q", got, want)
	}
	if rec.backing[0] != rec.backing[1] {
		t.Error("label buffer was not reused between series")
	}
	if stats.TotalSeries != 3 {
		t.Errorf("TotalSeries = %d", stats.TotalSeries)
	}
}

func TestStream_DuplicateSeriesAreDeliveredOnce(t *testing.T) {
	// Arrange: Prometheus keeps one sample per series per scrape, so a
	// repeated series must not be counted twice.
	const body = "m{a=\"1\"} 1\nm{a=\"2\"} 1\nm{a=\"1\"} 5\nn 1\nm{a=\"1\"} 7\nm{a=\"2\",b=\"\"} 3\n"

	// Act
	got, stats, err := streamStdin(t, body)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	want := []string{`m{a="1"}`, `m{a="2"}`, `n{}`}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("series = %q, want %q", got, want)
	}
	if stats.TotalSeries != 3 {
		t.Errorf("TotalSeries = %d, want 3", stats.TotalSeries)
	}
	if len(stats.Warnings) != 1 || !strings.Contains(stats.Warnings[0], "3 duplicate series") {
		t.Errorf("warnings = %q, want one naming the 3 duplicates", stats.Warnings)
	}
}

func TestStream_NoDuplicateWarningForUniqueSeries(t *testing.T) {
	// Act
	_, stats, err := streamStdin(t, "m{a=\"1\"} 1\nm{a=\"2\"} 1\nm{b=\"1\"} 1\n")

	// Assert
	if err != nil || len(stats.Warnings) != 0 {
		t.Errorf("warnings = %q, err = %v, want none", stats.Warnings, err)
	}
}

func TestStream_EmptyExpositionIsReported(t *testing.T) {
	for _, body := range []string{"", "# HELP m Help.\n# TYPE m counter\n"} {
		// Act
		got, stats, err := streamStdin(t, body)

		// Assert
		if err != nil || len(got) != 0 {
			t.Fatalf("%q: series %q, err %v", body, got, err)
		}
		if len(stats.Warnings) != 1 || stats.Warnings[0] != "the exposition contains no series" {
			t.Errorf("%q: warnings = %q, want the empty exposition reported", body, stats.Warnings)
		}
	}
}
