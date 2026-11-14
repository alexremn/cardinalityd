// Package otlp reads OpenTelemetry metrics in the OTLP JSON file format —
// what the Collector's file exporter and the SDKs' OTLP file exporters
// write — from a file or stdin, and delivers one series per distinct
// combination of metric name, resource attributes, scope and data point
// attributes.
//
// The decoder is encoding/json on structs that hold only the fields that
// identify a series. Every export of a cumulative stream repeats its series,
// and a metric's series are spread over the whole input, so the source
// never signals the end of a metric.
package otlp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/alexremn/cardinalityd/internal/source"
)

const (
	stdinTarget = "-"
	// maxDocumentBytes caps one JSON document of the input, counting the
	// whitespace before it. The Collector writes one per export.
	maxDocumentBytes = 64 << 20
)

// BytesPerSeries is the memory one distinct series costs the source: an
// entry in the set that delivers every series once. Measured with Go 1.27
// at up to 38.2 bytes while the set grows; limits_test.go keeps the
// constant above the measurement.
const BytesPerSeries = 40

// ErrSeriesLimit ends a stream that has more distinct series than
// Options.MaxSeries.
var ErrSeriesLimit = errors.New("distinct series limit reached")

// Options configures a Source.
type Options struct {
	// Target is a file path, or "-" for Stdin.
	Target string
	// Stdin is read when Target is "-".
	Stdin io.Reader
	// MaxSeries caps the distinct series of the input, which the source
	// remembers, BytesPerSeries each, to deliver every series once. Unlike a
	// scraped body, the input has no size cap. Zero means no cap.
	MaxSeries uint64
}

// Source streams the series of one OTLP JSON file.
type Source struct {
	target      string
	stdin       io.Reader
	maxSeries   uint64
	maxDocument int64
}

var _ source.Source = (*Source)(nil)

// New validates opts and returns a Source. It does no I/O, so a missing file
// only fails Stream.
func New(opts Options) (*Source, error) {
	switch {
	case opts.Target == "":
		return nil, errors.New("otlp target is empty")
	case opts.Target == stdinTarget && opts.Stdin == nil:
		return nil, errors.New("otlp target - needs a stdin reader")
	}
	return &Source{target: opts.Target, stdin: opts.Stdin, maxSeries: opts.MaxSeries, maxDocument: maxDocumentBytes}, nil
}

// Stream decodes the input one document at a time and delivers every
// distinct series to sink. Stats.TotalSeries counts the series delivered and
// Stats.ResourceLabels the labels that came from resources and scopes. A
// stdin source can be streamed only once.
func (s *Source) Stream(ctx context.Context, sink source.Sink) (source.Stats, error) {
	if err := ctx.Err(); err != nil {
		return source.Stats{}, err
	}
	r := s.stdin
	if s.target != stdinTarget {
		f, err := os.Open(s.target)
		if err != nil {
			return source.Stats{}, fmt.Errorf("read OTLP input: %w", err)
		}
		// Closing the file also ends a read the reader goroutine may still
		// have in flight after a cancellation.
		defer f.Close()
		r = f
	}
	docs := startReader(r, s.maxDocument)
	defer docs.stop()
	b := newBuilder(sink, s.maxSeries)
	for n := 1; ; n++ {
		d, err := docs.next(ctx)
		switch {
		case errors.Is(err, io.EOF):
			return b.stats(), nil
		case ctx.Err() != nil:
			return b.stats(), ctx.Err()
		case err != nil:
			return b.stats(), fmt.Errorf("document %d at byte offset %d: %w", n, d.start, describe(err, s.maxDocument))
		}
		if err := b.document(ctx, &d.doc); err != nil {
			if ctx.Err() != nil {
				return b.stats(), err
			}
			return b.stats(), fmt.Errorf("document %d at byte offset %d: %w", n, d.start, err)
		}
	}
}
