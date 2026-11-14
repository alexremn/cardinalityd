//go:build scale

package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alexremn/cardinalityd/internal/report"
)

// The targets the tool is held to for a five-million-series backend.
const (
	scaleWallBudget = 60 * time.Second
	scaleRSSBudget  = 1 << 30
)

type scaleMetric struct {
	name   string
	series int
}

// scaleMetrics adds up to five million series: four metrics large enough to
// push a label past the exact-counting limit, and ten ordinary large ones.
func scaleMetrics() []scaleMetric {
	metrics := make([]scaleMetric, 0, 14)
	for i := range 4 {
		metrics = append(metrics, scaleMetric{name: fmt.Sprintf("scale_big_%d_total", i), series: 1_000_000})
	}
	for i := range 10 {
		metrics = append(metrics, scaleMetric{name: fmt.Sprintf("scale_mid_%d_total", i), series: 100_000})
	}
	return metrics
}

// scaleServer streams synthetic series without holding them in memory, so
// the measurement reflects the tool rather than the fake.
func scaleServer(t *testing.T, metrics []scaleMetric) *httptest.Server {
	t.Helper()
	byName := map[string]int{}
	total := 0
	for _, m := range metrics {
		byName[m.name] = m.series
		total += m.series
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/status/buildinfo", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"status":"success","data":{"version":"3.16.0"}}`)
	})
	mux.HandleFunc("GET /api/v1/status/tsdb", func(w http.ResponseWriter, _ *http.Request) {
		counts := make([]map[string]any, 0, len(metrics))
		for _, m := range metrics {
			counts = append(counts, map[string]any{"name": m.name, "value": m.series})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{
			"headStats":               map[string]int{"numSeries": total},
			"seriesCountByMetricName": counts,
		}})
	})
	mux.HandleFunc("POST /api/v1/series", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("series: %v", err)
		}
		selector := r.Form.Get("match[]")
		quoted := strings.TrimSuffix(strings.TrimPrefix(selector, "{__name__="), "}")
		name, err := strconv.Unquote(quoted)
		if err != nil {
			t.Errorf("selector %q: %v", selector, err)
		}
		writeScaleSeries(w, name, byName[name])
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func writeScaleSeries(w http.ResponseWriter, name string, n int) {
	bw := bufio.NewWriterSize(w, 1<<16)
	defer bw.Flush() // a broken connection shows up as a failed run

	bw.WriteString(`{"status":"success","data":[`)
	buf := make([]byte, 0, 256)
	for i := range n {
		buf = buf[:0]
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = append(buf, `{"__name__":"`...)
		buf = append(buf, name...)
		buf = append(buf, `","id":"req-`...)
		buf = strconv.AppendInt(buf, int64(i), 10)
		buf = append(buf, `","pod":"web-`...)
		buf = strconv.AppendInt(buf, int64(i%500), 10)
		buf = append(buf, `","namespace":"ns-`...)
		buf = strconv.AppendInt(buf, int64(i%20), 10)
		buf = append(buf, `","code":"`...)
		buf = strconv.AppendInt(buf, int64(200+i%5), 10)
		buf = append(buf, `","instance":"10.0.0.`...)
		buf = strconv.AppendInt(buf, int64(i%50), 10)
		buf = append(buf, `:9100","job":"app"}`...)
		bw.Write(buf) // bufio keeps the first error for Flush
	}
	bw.WriteString(`]}`)
}

// peakRSS reads the process high-water mark from the kernel.
func peakRSS(t *testing.T) uint64 {
	t.Helper()
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatalf("peak RSS needs Linux /proc (run through `make scale`): %v", err)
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

func TestScale(t *testing.T) {
	metrics := scaleMetrics()
	server := scaleServer(t, metrics)
	var stdout, stderr bytes.Buffer

	start := time.Now()
	code := Execute(context.Background(),
		[]string{"analyze", "--source", "prom-api", "--target", server.URL, "--limit", "0", "--format", "json", "--timeout", "5m"},
		IO{
			Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: &stderr,
			Getenv: func(string) string { return "" }, Now: time.Now,
		})
	elapsed := time.Since(start)
	rss := peakRSS(t)

	if code != ExitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var r report.Report
	if err := json.Unmarshal(stdout.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d series in %d metrics: %s wall, %d MiB peak RSS (budget %s, %d MiB)",
		r.Summary.AnalyzedSeries, len(r.Metrics), elapsed.Round(10*time.Millisecond), rss>>20,
		scaleWallBudget, uint64(scaleRSSBudget)>>20)

	if r.Summary.AnalyzedSeries != 5_000_000 || len(r.Metrics) != len(metrics) {
		t.Errorf("analyzed %d series in %d metrics, want 5,000,000 in %d", r.Summary.AnalyzedSeries, len(r.Metrics), len(metrics))
	}
	if len(r.Warnings) != 0 {
		t.Errorf("warnings: %q", r.Warnings)
	}
	for _, m := range r.Metrics {
		assertScaleMetric(t, m)
	}
	if elapsed > scaleWallBudget {
		t.Errorf("took %s, budget %s", elapsed, scaleWallBudget)
	}
	if rss > scaleRSSBudget {
		t.Errorf("peak RSS %d MiB, budget %d MiB", rss>>20, uint64(scaleRSSBudget)>>20)
	}
}

func assertScaleMetric(t *testing.T, m report.Metric) {
	t.Helper()
	if !m.Complete {
		t.Errorf("%s: incomplete", m.Name)
	}
	want := map[string]uint64{"id": m.Series, "pod": 500, "instance": 50, "namespace": 20, "code": 5, "job": 1}
	for _, l := range m.Labels {
		distinct, ok := want[l.Name]
		if !ok {
			t.Errorf("%s: unexpected label %s", m.Name, l.Name)
			continue
		}
		if l.Name != "id" || m.Series <= 100_000 {
			if !l.DistinctValuesExact || !l.DistributionExact || l.DistinctValues != distinct {
				t.Errorf("%s{%s}: %d distinct (exact=%v), want exactly %d", m.Name, l.Name, l.DistinctValues, l.DistinctValuesExact, distinct)
			}
			continue
		}
		// One million identifiers: past the exact limit, so an estimate.
		low, high := distinct-distinct/33, distinct+distinct/33
		if l.DistinctValuesExact || l.DistributionExact || l.DistinctValues < low || l.DistinctValues > high {
			t.Errorf("%s{id}: %d distinct (exact=%v), want an estimate within 3%% of %d", m.Name, l.DistinctValues, l.DistinctValuesExact, distinct)
		}
		if l.EntropyScore < 0.95 {
			t.Errorf("%s{id}: entropy score %v, want near 1", m.Name, l.EntropyScore)
		}
	}
	if len(m.Labels) != len(want) {
		t.Errorf("%s: %d labels, want %d", m.Name, len(m.Labels), len(want))
	}
}
