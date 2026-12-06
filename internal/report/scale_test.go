//go:build scale

package report

import (
	"fmt"
	"runtime"
	"runtime/metrics"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// emptyObjects is n copies of {} separated by commas.
func emptyObjects(n int) string { return strings.TrimSuffix(strings.Repeat("{},", n), ",") }

// memoryOf reads doc and returns the most heap memory in use while Read ran
// and what Read kept once it returned, both above what was in use before.
// The peak is sampled every millisecond, so a shorter spike can be missed.
func memoryOf(doc string) (peak, kept uint64, err error) {
	sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	heap := func() uint64 {
		metrics.Read(sample)
		return sample[0].Value.Uint64()
	}
	runtime.GC()
	before := heap()
	var highest atomic.Uint64
	done, sampled := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(sampled)
		for {
			highest.Store(max(highest.Load(), heap()))
			select {
			case <-done:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	r, err := Read(strings.NewReader(doc))
	close(done)
	<-sampled
	runtime.GC()
	after := heap()
	runtime.KeepAlive(r)
	return max(highest.Load(), before) - before, max(after, before) - before, err
}

// TestScaleReadMemory reads two 60 MiB documents that decode to far more
// than their size and checks the peak heap. It samples the heap, so it
// depends on the collector and the host, and runs only with -tags scale.
func TestScaleReadMemory(t *testing.T) {
	const docBytes = 60 << 20
	finding := `{"metric":"m","label":"l","name":"uuid","confidence":0},`
	findings := strings.TrimSuffix(strings.Repeat(finding, docBytes/len(finding)), ",")
	perMetric := (maxElementBytes - 100) / 3
	metric := `{"name":"%s","series":1,"complete":true,"labels":[{"name":"l","distinct_values":1,"top_values":[` +
		emptyObjects(perMetric) + `]}]}`
	topValues := make([]string, 0, docBytes/(3*perMetric))
	for i := range docBytes / (3 * perMetric) {
		topValues = append(topValues, fmt.Sprintf(metric, strconv.Itoa(i)))
	}
	tests := []struct {
		name        string
		doc         string
		wantErr     string
		maxPeak     uint64
		maxKept     uint64
		description string
	}{
		// Measured with make scale: peaks of 417 to 426 MiB in four runs (417, 420, 426
		// and 424 MiB), 195 MiB kept.
		{"minimal findings", withArray(t, "findings", findings), "", 1536 << 20, 400 << 20, "decoded"},
		// Measured with make scale: peaks of 415 to 456 MiB, nothing kept.
		{"empty top values", withArray(t, "metrics", strings.Join(topValues, ",")),
			"report has more than 5,000,000 array elements", 768 << 20, 16 << 20, "refused"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			peak, kept, err := memoryOf(tt.doc)

			// Assert
			if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || err.Error() != tt.wantErr) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
			t.Logf("%d MiB document %s: peak heap %d MiB, kept %d MiB", len(tt.doc)>>20, tt.description, peak>>20, kept>>20)
			if peak > tt.maxPeak || kept > tt.maxKept {
				t.Errorf("peak %d MiB, kept %d MiB; want at most %d and %d", peak>>20, kept>>20, tt.maxPeak>>20, tt.maxKept>>20)
			}
		})
	}
}
