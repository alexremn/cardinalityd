//go:build scale

package otlp

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alexremn/cardinalityd/internal/source"
)

// documentBytes is the size of each measured document: what one document
// could be at most before the input was read token by token.
const documentBytes = 63 << 20

// maxReadTime is the ceiling of reading one measured document. The slowest
// shape logged takes 2.7 s ("largest resource, new series"); a reader that
// handled the resource's 512 attributes again on every one of the 22 million
// repeated points would take minutes.
const maxReadTime = 30 * time.Second

// shape is a measured document: the points of one gauge under a resource.
type shape struct {
	name     string
	resource int // attributes of the resource
	point    func(i int) string
	fails    bool // the document is refused once a limit is reached
}

func shapes() []shape {
	empties := strings.Repeat("{},", 300_000) + "{}" // 900 KiB of empty attributes
	// 240 KiB, under the attribute limit.
	nested := `{"key":"k","value":{"arrayValue":{"values":[` + strings.Repeat("{},", 80_000) + `{}]}}}`
	return []shape{
		// The smallest data point that is still a series of its own.
		{"minimal points", 0, func(i int) string { return point(attr("id", str(strconv.Itoa(i)))) }, false},
		// What the Collector writes for a scraped counter.
		{"collector-like points", 0, func(i int) string {
			return `{"attributes":[` + attr("code", str("200")) + "," + attr("handler", str("/api/v1/orders")) + "," +
				attr("request_id", str("req-"+strconv.Itoa(i))) +
				`],"startTimeUnixNano":"1794694942471000000","timeUnixNano":"1794694942471000000","asDouble":1}`
		}, false},
		// Hostile: empty data points.
		{"empty points", 0, func(int) string { return "{}" }, false},
		// Hostile: attribute lists of empty elements, past the count limit.
		{"empty attributes", 0, func(int) string { return `{"attributes":[` + empties + `]}` }, true},
		// Hostile: skipped values of empty elements.
		{"empty skipped values", 0, func(int) string { return `{"exemplars":[` + empties + `]}` }, false},
		// Hostile: one attribute just under its limit, nested empty values.
		{"nested empty values", 0, func(int) string { return `{"attributes":[` + nested + `]}` }, false},
		// The largest resource allowed, and points that repeat one series.
		{"largest resource, repeated points", maxResourceAttributes, func(int) string { return "{}" }, false},
		// The largest resource allowed, and a new series on every point.
		{"largest resource, new series", maxResourceAttributes, func(i int) string {
			return point(attr("id", `{"intValue":"`+strconv.Itoa(i)+`"}`))
		}, false},
		// The largest resource and data point allowed, the point repeated.
		{"largest point, repeated", maxResourceAttributes, func(int) string { return widest(-1) }, false},
		// The largest resource and data point allowed, a new series each time.
		{"largest point, new series", maxResourceAttributes, widest, false},
	}
}

// widest is a data point with the most attributes allowed; one of them
// differs per point unless i is negative.
func widest(i int) string {
	attrs := make([]string, 0, maxPointAttributes)
	for a := range maxPointAttributes - 1 {
		attrs = append(attrs, attr("attribute."+strconv.Itoa(a), str("value")))
	}
	return point(append(attrs, attr("id", str(strconv.Itoa(max(i, 0)))))...)
}

// The peak memory and time of reading one large document, each shape in a
// process of its own, in Docker:
//
//	docker run --rm -v "$PWD":/src -w /src golang:1.27.4-bookworm \
//	  go test -count=1 -tags scale -run 'TestScaleReadMemory/<shape>' -v ./internal/source/otlp/
func TestScaleReadMemory(t *testing.T) {
	for _, sh := range shapes() {
		t.Run(sh.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "big.jsonl")
			size, points := writeDocument(t, path, sh)
			measure(t, path, size, points, sh.fails)
		})
	}
	// Metrics written with the data kind before the name, each held until
	// its name arrives. This shape comes closest to the bound, and it is not
	// a leak: each of its 1.4 million data points is a metric of a new name,
	// and the source keeps, for the whole run, the key of each series
	// (36 MiB) and the type of each metric under its name (101 MiB), about
	// 140 MiB live. Under GOGC=100 alone the heap may reach twice that
	// between collections, which measured 217 to 263 MiB; under the soft
	// limit of measure it stays under the bound. The
	// sink here keeps nothing; the analysis would keep and count every one
	// of those names against its own half of --memory-limit, which a run of
	// ever new names reaches first.
	t.Run("held metrics", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "big.jsonl")
		size, metrics := writeHeld(t, path)
		measure(t, path, size, metrics, false)
	})
}

// softLimit is the runtime memory limit a measurement runs under, so that
// the test checks what the source needs, live and in transient peaks, not
// how far an unconstrained collector lets the heap drift (GOGC=100 lets it
// reach twice what is live). It is tighter than the binary, whose
// softenHeapGrowth in internal/cli sets a limit for the whole process, 960
// MiB at the default --memory-limit: a source that needed more than the
// bound would make the collector run without end and the peak pass the
// bound all the same. It is the bound less room for the test binary itself
// and the memory outside the Go heap.
const softLimit = 224 << 20

func measure(t *testing.T, path string, size, points int, fails bool) {
	t.Helper()
	defer debug.SetMemoryLimit(debug.SetMemoryLimit(softLimit))
	resetPeakRSS(t)
	before := peakRSS(t)
	src, err := New(Options{Target: path})
	if err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	stats, err := src.Stream(context.Background(), discard{})
	elapsed := time.Since(start)
	peak := peakRSS(t)

	if fails != (err != nil) {
		t.Fatalf("error = %v", err)
	}
	t.Logf("%.1f MiB, %d data points, %d series: peak RSS %d MiB (%d MiB before), %s, %s per point; error: %v",
		float64(size)/(1<<20), points, stats.TotalSeries, peak>>20, before>>20, elapsed.Round(time.Millisecond),
		(elapsed / time.Duration(max(points, 1))).Round(time.Nanosecond), err)
	// The bound for every shape: 256 MiB, the source's half of the default
	// --memory-limit of 512 MiB.
	if peak > 256<<20 {
		t.Errorf("peak RSS %d MiB", peak>>20)
	}
	if elapsed > maxReadTime {
		t.Errorf("took %s, more than %s", elapsed, maxReadTime)
	}
}

// TestScaleTooLargeResourceIsRefusedAtOnce times the refusal of a resource
// of 20,000 attributes, which the default test run checks happens before
// any of its points is read.
func TestScaleTooLargeResourceIsRefusedAtOnce(t *testing.T) {
	const ceiling = 2 * time.Second
	start := time.Now()

	_, _, err := stream(t, tooLargeResource())

	elapsed := time.Since(start)
	t.Logf("a resource of 20,000 attributes refused in %s: %v", elapsed.Round(time.Microsecond), err)
	if err == nil || elapsed > ceiling {
		t.Errorf("error = %v after %s, want a refusal within %s", err, elapsed, ceiling)
	}
}

// TestScaleCancellationReaction measures how long a stream takes to return once
// its context ends, on the inputs that cost the most per byte.
func TestScaleCancellationReaction(t *testing.T) {
	for _, sh := range shapes()[6:] {
		t.Run(sh.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "big.jsonl")
			writeDocument(t, path, sh)
			src, err := New(Options{Target: path})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancelled := make(chan time.Time, 1)
			timer := time.AfterFunc(200*time.Millisecond, func() { cancelled <- time.Now(); cancel() })
			defer timer.Stop()

			_, err = src.Stream(ctx, discard{})
			select {
			case at := <-cancelled:
				t.Logf("returned %s after the cancellation: %v", time.Since(at).Round(time.Microsecond), err)
			default:
				t.Logf("finished before the cancellation: %v", err)
			}
		})
	}
}

// writeDocument writes one document of documentBytes and returns its size
// and number of points.
func writeDocument(t *testing.T, path string, sh shape) (written, points int) {
	t.Helper()
	head := `{"resourceMetrics":[{"resource":{"attributes":[` + strings.Join(resourceOf(sh.resource), ",") +
		`]},"scopeMetrics":[{"scope":{},"metrics":[{"name":"big","gauge":{"dataPoints":[`
	tail := "]}}]}]}]}\n"
	return write(t, path, head, tail, sh.point)
}

// writeHeld writes one document of small metrics, each with its data kind
// before its name.
func writeHeld(t *testing.T, path string) (written, metrics int) {
	t.Helper()
	head := `{"resourceMetrics":[{"resource":{},"scopeMetrics":[{"scope":{},"metrics":[`
	return write(t, path, head, "]}]}]}\n", func(i int) string {
		return `{"gauge":{"dataPoints":[{}]},"name":"m` + strconv.Itoa(i) + `"}`
	})
}

func write(t *testing.T, path, head, tail string, element func(int) string) (written, n int) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriter(f)
	written = must(w.WriteString(head))
	for ; written+len(element(n))+1+len(tail) <= documentBytes; n++ {
		if n > 0 {
			written += must(w.WriteString(","))
		}
		written += must(w.WriteString(element(n)))
	}
	written += must(w.WriteString(tail))
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return written, n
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
