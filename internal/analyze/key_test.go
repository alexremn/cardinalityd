package analyze

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cespare/xxhash/v2"

	"github.com/alexremn/cardinalityd/internal/source"
)

func TestAbbreviate(t *testing.T) {
	long := strings.Repeat("a", 300)
	// "é" is two bytes; placing one across byte 200 forces the cut back to 199.
	straddling := strings.Repeat("a", 199) + "é" + strings.Repeat("b", 100)
	tests := []struct {
		name string
		v    string
		want string
	}{
		{name: "short value unchanged", v: "GET /api", want: "GET /api"},
		{name: "exactly MaxValueBytes unchanged", v: strings.Repeat("x", MaxValueBytes), want: strings.Repeat("x", MaxValueBytes)},
		{name: "long value abbreviated", v: long, want: long[:200] + "…" + fmt.Sprintf("%016x", xxhash.Sum64String(long))},
		{name: "cut backs to a rune boundary", v: straddling, want: straddling[:199] + "…" + fmt.Sprintf("%016x", xxhash.Sum64String(straddling))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var k keyer

			got, kept := k.key(tt.v), abbreviate(tt.v)

			if got != tt.want || kept != tt.want {
				t.Fatalf("key = %q, abbreviate = %q, want %q", got, kept, tt.want)
			}
			if len(got) > MaxValueBytes || !utf8.ValidString(got) {
				t.Fatalf("key of %d bytes (valid UTF-8: %v), want valid UTF-8 of at most %d", len(got), utf8.ValidString(got), MaxValueBytes)
			}
			if abbreviate(got) != got {
				t.Fatal("abbreviating a key changed it")
			}
		})
	}
}

func TestAbbreviate_SamePrefixStaysDistinct(t *testing.T) {
	prefix := strings.Repeat("SELECT * FROM t WHERE id = ", 20)

	a, b := abbreviate(prefix+"1"), abbreviate(prefix+"2")

	if a == b {
		t.Fatalf("two long values with the same prefix share key %q", a)
	}
}

func TestKeyer_DoesNotAllocate(t *testing.T) {
	var k keyer
	long := strings.Repeat("v", 4096)

	allocs := testing.AllocsPerRun(100, func() { _ = k.key(long); _ = k.key("short") })

	if allocs != 0 {
		t.Fatalf("key allocates %v times per run, want 0", allocs)
	}
}

func longValue(i int) string {
	return strings.Repeat("q", 300) + fmt.Sprint(i)
}

// Keys alias the keyer's buffer, so a structure that kept one without
// cloning would see it change on the next long value. Alternating several
// long values in both modes catches that.
func TestSeries_LongValuesCountedUnderAbbreviatedKeys(t *testing.T) {
	for _, exactLimit := range []int{1000, 2} {
		t.Run(fmt.Sprint("exactLimit=", exactLimit), func(t *testing.T) {
			a := New(Options{ExactLimit: exactLimit, Owner: func(s source.Series) string { return s.Labels[0].Value }})

			for range 3 {
				for i := range 4 {
					mustSeries(t, a, series("m", "query", longValue(i)))
				}
			}
			m := a.Snapshot().Metrics[0]

			l := m.Labels[0]
			if l.Distinct != 4 || len(l.Top) != 4 || len(l.Sample) != 4 {
				t.Fatalf("label = %+v, want 4 distinct values in Top and Sample", l)
			}
			for i := range 4 {
				key := abbreviate(longValue(i))
				if !slices.ContainsFunc(l.Top, func(vc source.ValueCount) bool { return vc.Value == key }) || !slices.Contains(l.Sample, key) ||
					!slices.ContainsFunc(m.Owners, func(o OwnerCount) bool { return o.Owner == key }) {
					t.Fatalf("abbreviated value %d missing from Top %v, Sample or Owners %v", i, l.Top, m.Owners)
				}
			}
		})
	}
}

func TestSeries_KnownLongValueDoesNotAllocate(t *testing.T) {
	a := New(Options{})
	s := series("m", "a", longValue(1), "b", "short")
	mustSeries(t, a, s)

	allocs := testing.AllocsPerRun(100, func() { _ = a.Series(s) })

	if allocs != 0 {
		t.Fatalf("Series allocates %v times per run for known values, want 0", allocs)
	}
}

func TestSummary_LongValuesAbbreviated(t *testing.T) {
	a := New(Options{})

	err := a.Summary(source.MetricSummary{Metric: "m", Series: 3, Labels: []source.LabelSummary{{
		Name: "q", Series: 3, Distinct: 3,
		Top:    []source.ValueCount{{Value: longValue(1), Series: 2}},
		Sample: []string{longValue(2)},
	}}})
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	l := a.Snapshot().Metrics[0].Labels[0]

	if l.Top[0].Value != abbreviate(longValue(1)) || !slices.Contains(l.Sample, abbreviate(longValue(2))) {
		t.Fatalf("Top %v / Sample %v, want abbreviated values", l.Top, l.Sample)
	}
}

func TestNames_LongerThanLimitAreRejected(t *testing.T) {
	long := strings.Repeat("n", maxNameBytes+1)
	ok := strings.Repeat("n", maxNameBytes)
	tests := []struct {
		name    string
		call    func(a *Analyzer) error
		wantErr bool
	}{
		{name: "series metric name", call: func(a *Analyzer) error { return a.Series(series(long)) }, wantErr: true},
		{name: "series label name", call: func(a *Analyzer) error { return a.Series(series("m", long, "v")) }, wantErr: true},
		{name: "summary metric name", call: func(a *Analyzer) error { return a.Summary(source.MetricSummary{Metric: long}) }, wantErr: true},
		{name: "summary label name", call: func(a *Analyzer) error {
			return a.Summary(source.MetricSummary{Metric: "m", Labels: []source.LabelSummary{{Name: long}}})
		}, wantErr: true},
		{name: "end of metric name", call: func(a *Analyzer) error { return a.EndMetric(source.MetricEnd{Metric: long, Truncated: true}) }, wantErr: true},
		{name: "names at the limit", call: func(a *Analyzer) error { return a.Series(series(ok, ok, "v")) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := New(Options{})

			err := tt.call(a)

			if !tt.wantErr {
				if err != nil {
					t.Fatalf("error %v, want none", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "1024") || errors.Is(err, ErrMemoryLimit) {
				t.Fatalf("error %v, want one naming the 1024-byte limit", err)
			}
			if len(a.Snapshot().Metrics) != 0 {
				t.Fatal("a rejected call left a metric behind")
			}
		})
	}
}
