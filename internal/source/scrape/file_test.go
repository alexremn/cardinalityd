package scrape

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/alexremn/cardinalityd/internal/fixtures"
)

func TestStream_FileTarget(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "metrics.prom")
	if err := os.WriteFile(path, []byte("up{job=\"x\"} 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Act
	got, _, err := streamWith(context.Background(), t, mustNew(t, Options{Target: path}), &recorder{})

	// Assert
	if err != nil || !reflect.DeepEqual(got, []string{`up{job="x"}`}) {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestStream_FileDetectsOpenMetricsByEOF(t *testing.T) {
	// The info type exists only in OpenMetrics, so the text parser rejects it.
	const body = "# TYPE foo info\nfoo_info{a=\"1\"} 1\n"
	tests := []struct {
		name    string
		content string
		wantErr bool
	}{
		{"with # EOF", body + "# EOF\n", false},
		{"without # EOF", body, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "metrics.om")
			if err := os.WriteFile(path, []byte(tt.content), 0o600); err != nil {
				t.Fatal(err)
			}

			// Act
			got, _, err := streamWith(context.Background(), t, mustNew(t, Options{Target: path}), &recorder{})

			// Assert
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && !reflect.DeepEqual(got, []string{`foo_info{a="1"}`}) {
				t.Errorf("got %q", got)
			}
		})
	}
}

func TestStream_MissingFile(t *testing.T) {
	// Arrange
	src := mustNew(t, Options{Target: filepath.Join(t.TempDir(), "absent.prom")})

	// Act
	_, _, err := streamWith(context.Background(), t, src, &recorder{})

	// Assert
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v, want fs.ErrNotExist", err)
	}
}

func TestStream_FileSizeLimit(t *testing.T) {
	// Arrange: "a 1\n" padded with a comment to exactly 10 or 11 bytes.
	tests := []struct {
		content string
		wantErr bool
	}{
		{"a 1\n# 123\n", false},
		{"a 1\n# 1234\n", true},
	}
	for _, tt := range tests {
		path := filepath.Join(t.TempDir(), "metrics.prom")
		if err := os.WriteFile(path, []byte(tt.content), 0o600); err != nil {
			t.Fatal(err)
		}

		// Act
		_, _, err := streamWith(context.Background(), t, mustNew(t, Options{Target: path, MaxBodyBytes: 10}), &recorder{})

		// Assert
		if (err != nil) != tt.wantErr {
			t.Fatalf("%d bytes: err = %v, wantErr %v", len(tt.content), err, tt.wantErr)
		}
		if tt.wantErr && !strings.Contains(err.Error(), "10") {
			t.Errorf("error does not name the limit: %v", err)
		}
	}
}

func TestStream_MaxInt64LimitStillReads(t *testing.T) {
	// Arrange
	src := mustNew(t, Options{Target: "-", Stdin: strings.NewReader("a 1\n"), MaxBodyBytes: math.MaxInt64})

	// Act
	got, _, err := streamWith(context.Background(), t, src, &recorder{})

	// Assert
	if err != nil || !reflect.DeepEqual(got, []string{`a{}`}) {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestStream_ContextCancelledBeforeStart(t *testing.T) {
	// Arrange
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	src := mustNew(t, Options{Target: "-", Stdin: strings.NewReader("a 1\n")})

	// Act
	got, _, err := streamWith(ctx, t, src, &recorder{})

	// Assert
	if !errors.Is(err, context.Canceled) || len(got) != 0 {
		t.Fatalf("got %q, %v; want context.Canceled and nothing delivered", got, err)
	}
}

func TestStream_ChecksContextWhileParsing(t *testing.T) {
	// Arrange
	var body strings.Builder
	for i := range 10_000 {
		fmt.Fprintf(&body, "m{i=\"%d\"} 1\n", i)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src := mustNew(t, Options{Target: "-", Stdin: strings.NewReader(body.String())})
	rec := &recorder{onSeries: func(n int) {
		if n == 1 {
			cancel()
		}
	}}

	// Act
	got, _, err := streamWith(ctx, t, src, rec)

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(got) > ctxCheckEvery {
		t.Errorf("delivered %d series after cancellation, want at most %d", len(got), ctxCheckEvery)
	}
}

func TestStream_FixtureCountsMatchTruth(t *testing.T) {
	// Arrange
	var exposition bytes.Buffer
	truth, err := fixtures.Generate(&exposition, fixtures.Spec{Seed: 1, Scale: 50})
	if err != nil {
		t.Fatal(err)
	}
	src := mustNew(t, Options{Target: "-", Stdin: &exposition})
	rec := &recorder{}

	// Act
	stats, err := src.Stream(context.Background(), rec)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	series := map[string]int{}
	distinct := map[string]map[string]map[string]bool{}
	for _, s := range rec.series {
		series[s.Metric]++
		if distinct[s.Metric] == nil {
			distinct[s.Metric] = map[string]map[string]bool{}
		}
		for _, l := range s.Labels {
			if distinct[s.Metric][l.Name] == nil {
				distinct[s.Metric][l.Name] = map[string]bool{}
			}
			distinct[s.Metric][l.Name][l.Value] = true
		}
	}
	if len(series) != len(truth.Metrics) {
		t.Fatalf("%d metrics, truth has %d", len(series), len(truth.Metrics))
	}
	for _, m := range truth.Metrics {
		if series[m.Name] != m.Series {
			t.Errorf("%s: %d series, truth %d", m.Name, series[m.Name], m.Series)
		}
		if len(distinct[m.Name]) != len(m.Labels) {
			t.Errorf("%s: %d label names, truth %d", m.Name, len(distinct[m.Name]), len(m.Labels))
		}
		for _, l := range m.Labels {
			if got := len(distinct[m.Name][l.Name]); got != l.Distinct {
				t.Errorf("%s/%s: %d distinct, truth %d", m.Name, l.Name, got, l.Distinct)
			}
		}
	}
	if stats.TotalSeries != uint64(truth.Series) {
		t.Errorf("TotalSeries = %d, truth %d", stats.TotalSeries, truth.Series)
	}
}

func TestSniff(t *testing.T) {
	tests := []struct {
		body, wantBody, wantType string
	}{
		{"", "", textType},
		{"a 1\n", "a 1\n", textType},
		{"# EOF", "# EOF", openMetricsType},
		{"a 1\n# EOF", "a 1\n# EOF", openMetricsType},
		{"a 1\n# EOF\n", "a 1\n# EOF", openMetricsType},
		{"a 1\r\n# EOF\r\n \t\n", "a 1\r\n# EOF", openMetricsType},
		{"a 1 # EOF\n", "a 1 # EOF\n", textType},
		{"a 1\n#EOF\n", "a 1\n#EOF\n", textType},
		{"a 1\n# EOF\nb 1\n", "a 1\n# EOF\nb 1\n", textType},
		{"a 1\nx# EOF\n", "a 1\nx# EOF\n", textType},
	}
	for _, tt := range tests {
		body, typ := sniff([]byte(tt.body))
		if string(body) != tt.wantBody || typ != tt.wantType {
			t.Errorf("sniff(%q) = %q, %q; want %q, %q", tt.body, body, typ, tt.wantBody, tt.wantType)
		}
	}
}

func TestStream_OpenMetricsWithTrailingWhitespaceParses(t *testing.T) {
	// Act
	got, _, err := streamStdin(t, "# TYPE foo info\nfoo_info{a=\"1\"} 1\n# EOF\n\n \t\n")

	// Assert
	if err != nil || !reflect.DeepEqual(got, []string{`foo_info{a="1"}`}) {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestStream_StdinHonoursContextWhileBlocked(t *testing.T) {
	// Arrange: a pipe whose writer never writes nor closes until cleanup.
	pr, pw := io.Pipe()
	defer pw.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	src := mustNew(t, Options{Target: "-", Stdin: pr})
	start := time.Now()

	// Act
	_, _, err := streamWith(ctx, t, src, &recorder{})

	// Assert
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("returned after %v", elapsed)
	}
}

func TestSanitize(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"plain", "service unavailable", "service unavailable"},
		{"control characters", "a\x00b\x1b[31mc\x7fd\ne\u0085f", "a b [31mc d e f"},
		{"invalid UTF-8", "a\xffb", "a\uFFFDb"},
		{"format and separator characters", "a\u202eb\u200bc\u2028d\te", "a b c d e"},
		{"non-ASCII letters kept", "Grüße, 日本", "Grüße, 日本"},
		{"truncated", strings.Repeat("x", 300), strings.Repeat("x", maxQuoteBytes)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := sanitize(tt.in)
			if got != tt.want {
				t.Errorf("sanitize(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if !utf8.ValidString(got) {
				t.Errorf("sanitize(%q) is not valid UTF-8", tt.in)
			}
		})
	}
}
