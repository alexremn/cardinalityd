package otlp

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// countingReader records how often it is read.
type countingReader struct{ reads atomic.Int64 }

func (r *countingReader) Read([]byte) (int, error) {
	r.reads.Add(1)
	return 0, io.EOF
}

func TestStream_CancelledContextReadsNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	in := &countingReader{}
	src, err := New(Options{Target: "-", Stdin: in})
	if err != nil {
		t.Fatal(err)
	}

	_, err = src.Stream(ctx, &recorder{})

	if !errors.Is(err, context.Canceled) || in.reads.Load() != 0 {
		t.Errorf("error = %v after %d reads; want context.Canceled and no read", err, in.reads.Load())
	}
}

func TestStream_CancelWhileAReadBlocks(t *testing.T) {
	// A pipe that stays open and silent, as stdin of `tail -f` on a quiet file.
	r, w := io.Pipe()
	defer w.Close()
	src, err := New(Options{Target: "-", Stdin: r})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)

	go func() {
		_, err := src.Stream(ctx, &recorder{})
		done <- err
	}()

	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("error = %v, want the deadline", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stream did not return after its context ended")
	}
}

func TestStream_CancelBetweenDocuments(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := &recorder{onSeries: func(int) error { cancel(); return nil }}
	first := doc(nil, noScope, metricOf("a", "gauge", point()))
	second := doc(nil, noScope, metricOf("b", "gauge", point()))

	_, err := streamTo(ctx, t, first+"\n"+second, rec)

	if !errors.Is(err, context.Canceled) || len(rec.series) != 1 {
		t.Errorf("error = %v, series = %q; want to stop before the second document", err, rec.series)
	}
}

func TestStream_ChecksTheContextWithinADocument(t *testing.T) {
	// Every data point is work, so the context is checked at the latest
	// after workPerCheck of them.
	points := make([]string, 0, 3*workPerCheck)
	for i := range 3 * workPerCheck {
		points = append(points, point(attr("id", str(strconv.Itoa(i)))))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := &recorder{onSeries: func(int) error { cancel(); return nil }}

	_, err := streamTo(ctx, t, doc(nil, noScope, metricOf("m", "gauge", points...)), rec)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if len(rec.series) > workPerCheck {
		t.Errorf("%d series delivered after cancellation, want at most %d", len(rec.series), workPerCheck)
	}
}

func TestStream_CancelWhileADocumentIsDecoded(t *testing.T) {
	// The reader holds the decoder inside one document until the test ends.
	r, w := io.Pipe()
	defer w.Close()
	go func() { _, _ = io.Copy(w, strings.NewReader(`{"resourceMetrics":[`)) }()
	src, err := New(Options{Target: "-", Stdin: r})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err = src.Stream(ctx, &recorder{})

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want the deadline", err)
	}
}
