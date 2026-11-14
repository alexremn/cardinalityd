package analyze

import (
	"fmt"
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
)

// BenchmarkSeries measures the steady state of exact mode: ten labels whose
// values have all been seen, so the hot path must not allocate.
func BenchmarkSeries(b *testing.B) {
	stream := make([]source.Series, 4096)
	for i := range stream {
		s := source.Series{Metric: "http_requests_total", Labels: make([]source.Label, 10)}
		for j := range s.Labels {
			s.Labels[j] = source.Label{Name: fmt.Sprint("label_", j), Value: fmt.Sprint("value-", i%(3+j*j*40))}
		}
		stream[i] = s
	}
	a := New(Options{})
	for _, s := range stream {
		if err := a.Series(s); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()

	i := 0
	for b.Loop() {
		if err := a.Series(stream[i%len(stream)]); err != nil {
			b.Fatal(err)
		}
		i++
	}
}

// BenchmarkSeriesHighCardinality measures one label in sketch mode with far
// more distinct values than Space-Saving counters, so most observations
// replace a counter.
func BenchmarkSeriesHighCardinality(b *testing.B) {
	stream := make([]source.Series, 1<<16)
	for i := range stream {
		stream[i] = source.Series{Metric: "requests", Labels: []source.Label{{Name: "request_id", Value: fmt.Sprintf("%016x", uint64(i)*0x9e3779b97f4a7c15)}}}
	}
	a := New(Options{ExactLimit: 1000})
	for _, s := range stream {
		if err := a.Series(s); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()

	i := 0
	for b.Loop() {
		if err := a.Series(stream[i%len(stream)]); err != nil {
			b.Fatal(err)
		}
		i++
	}
}
