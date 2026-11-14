package analyze

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unsafe"

	"github.com/alexremn/cardinalityd/internal/source"
)

// arena hands out strings backed by one mutable buffer, as a zero-copy
// source decoding into a reused buffer would. scribble overwrites every
// string handed out so far.
type arena struct{ buf []byte }

func newArena() *arena { return &arena{buf: make([]byte, 0, 1<<16)} }

func (a *arena) str(s string) string {
	if s == "" {
		return ""
	}
	if len(a.buf)+len(s) > cap(a.buf) {
		panic("arena too small for test")
	}
	start := len(a.buf)
	a.buf = append(a.buf, s...)
	return unsafe.String(&a.buf[start], len(s))
}

func (a *arena) scribble() {
	for i := range a.buf {
		a.buf[i] = '#'
	}
}

// Feeding identical streams to two analyzers, one through strings the caller
// later overwrites, must give identical snapshots, before and after the
// overwrite. The second round after a scribble hits the existing-key paths
// with fresh buffer strings, which is where a map assignment would swap in
// the caller's string as the stored key.
func TestSeries_DoesNotRetainCallerStrings(t *testing.T) {
	for _, exactLimit := range []int{1000, 2} {
		t.Run(fmt.Sprint("exactLimit=", exactLimit), func(t *testing.T) {
			opts := Options{ExactLimit: exactLimit, Owner: func(s source.Series) string { return s.Labels[0].Value }}
			got, want := New(opts), New(opts)
			ar := newArena()
			send := func(values ...string) {
				for _, v := range values {
					mustSeries(t, want, series("up", "job", v))
					mustSeries(t, got, source.Series{
						Metric: ar.str("up"),
						Labels: []source.Label{{Name: ar.str("job"), Value: ar.str(v)}},
					})
				}
			}

			send("a", "b", "c", "a", "b", "a")
			ar.scribble()
			send("a", "d", "b", "a", "c")
			ar.scribble()

			if g, w := got.Snapshot(), want.Snapshot(); !reflect.DeepEqual(g, w) {
				t.Fatalf("snapshot from overwritten buffers = %+v, want %+v", g, w)
			}
		})
	}
}

func TestSummary_DoesNotRetainCallerData(t *testing.T) {
	build := func(str func(string) string) source.MetricSummary {
		return source.MetricSummary{Metric: str("m"), Series: 5, Labels: []source.LabelSummary{{
			Name: str("id"), Series: 5, Distinct: 4,
			Top:    []source.ValueCount{{Value: str("a"), Series: 2}, {Value: str("b"), Series: 1}},
			Sample: []string{str("c"), str("d")},
		}}}
	}
	got, want := New(Options{}), New(Options{})
	ar := newArena()
	in := build(ar.str)
	if err := got.Summary(in); err != nil {
		t.Fatalf("Summary: %v", err)
	}
	if err := want.Summary(build(strings.Clone)); err != nil {
		t.Fatalf("Summary: %v", err)
	}

	ar.scribble()
	in.Labels[0].Top[0] = source.ValueCount{Value: "zzz", Series: 99}
	in.Labels[0].Sample[0] = "zzz"
	in.Labels[0].Name = "zzz"

	if g, w := got.Snapshot(), want.Snapshot(); !reflect.DeepEqual(g, w) {
		t.Fatalf("snapshot after caller mutation = %+v, want %+v", g, w)
	}
}
