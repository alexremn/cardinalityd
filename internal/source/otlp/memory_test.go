//go:build scale

package otlp

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
)

// The peak memory of decoding one document just under the cap, in Docker:
//
//	docker run --rm -v "$PWD":/src -w /src golang:1.27.4-bookworm \
//	  go test -count=1 -tags scale -run TestDecodeMemory -v ./internal/source/otlp/
func TestDecodeMemory(t *testing.T) {
	shapes := []struct {
		name  string
		point func(i int) string
	}{
		// The smallest data point that is still a series of its own: the most
		// decoded structures per byte.
		{"minimal points", func(i int) string { return point(attr("id", str(strconv.Itoa(i)))) }},
		// What the Collector writes for a scraped counter.
		{"collector-like points", func(i int) string {
			return `{"attributes":[` + attr("code", str("200")) + "," + attr("handler", str("/api/v1/orders")) + "," +
				attr("request_id", str("req-"+strconv.Itoa(i))) +
				`],"startTimeUnixNano":"1794694942471000000","timeUnixNano":"1794694942471000000","asDouble":1}`
		}},
	}
	for _, shape := range shapes {
		t.Run(shape.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "big.jsonl")
			size, points := writeDocument(t, path, maxDocumentBytes-(1<<20), shape.point)
			resetPeakRSS(t)
			src, err := New(Options{Target: path})
			if err != nil {
				t.Fatal(err)
			}

			stats, err := src.Stream(context.Background(), discard{})
			peak := peakRSS(t)

			if err != nil {
				t.Fatal(err)
			}
			if stats.TotalSeries != uint64(points) {
				t.Errorf("series = %d, want %d", stats.TotalSeries, points)
			}
			t.Logf("one document of %.1f MiB, %d data points: peak RSS %d MiB (%.1f× the document)",
				float64(size)/(1<<20), points, peak>>20, float64(peak)/float64(size))
			if peak > 8*uint64(maxDocumentBytes) {
				t.Errorf("peak RSS %d MiB, more than 8× the document cap", peak>>20)
			}
		})
	}
}

// writeDocument writes one document of data points up to about size bytes
// and returns its size and number of points.
func writeDocument(t *testing.T, path string, size int, point func(int) string) (written, points int) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriter(f)
	head := `{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"name":"big","gauge":{"dataPoints":[`
	tail := "]}}]}]}]}\n"
	written, _ = w.WriteString(head)
	for ; ; points++ {
		p := point(points)
		if written+len(p)+1+len(tail) > size {
			break
		}
		if points > 0 {
			written += must(w.WriteString(","))
		}
		written += must(w.WriteString(p))
	}
	written += must(w.WriteString(tail))
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return written, points
}

func must(n int, err error) int {
	if err != nil {
		panic(err)
	}
	return n
}

type discard struct{}

func (discard) Series(source.Series) error         { return nil }
func (discard) EndMetric(source.MetricEnd) error   { return nil }
func (discard) Summary(source.MetricSummary) error { return nil }

// resetPeakRSS sets the kernel's high-water mark back to the current RSS.
func resetPeakRSS(t *testing.T) {
	t.Helper()
	if err := os.WriteFile("/proc/self/clear_refs", []byte("5"), 0); err != nil {
		t.Skipf("peak RSS needs Linux /proc (run in Docker): %v", err)
	}
}

// peakRSS reads the process high-water mark from the kernel.
func peakRSS(t *testing.T) uint64 {
	t.Helper()
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatalf("peak RSS needs Linux /proc: %v", err)
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if rest, ok := strings.CutPrefix(line, "VmHWM:"); ok {
			kb, err := strconv.ParseUint(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "kB")), 10, 64)
			if err != nil {
				t.Fatalf("parse %q: %v", line, err)
			}
			return kb << 10
		}
	}
	t.Fatal("VmHWM not found in /proc/self/status")
	return 0
}
