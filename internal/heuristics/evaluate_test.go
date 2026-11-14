package heuristics

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const (
	uuidA = "550e8400-e29b-41d4-a716-446655440000"
	uuidB = "6ba7b810-9dad-11d1-80b4-00c04fd430c8"
	uuidC = "f47ac10b-58cc-4372-a567-0e02b2c3d479"
)

// uuids returns n distinct UUIDs.
func uuids(n int) []string {
	out := make([]string, 0, n)
	for i := range n {
		out = append(out, fmt.Sprintf("%08x-0000-4000-8000-%012x", i, i))
	}
	return out
}

// numbers returns n decimal values starting at from, step apart.
func numbers(from, n, step int) []string {
	out := make([]string, 0, n)
	for i := range n {
		out = append(out, fmt.Sprint(from+i*step))
	}
	return out
}

// podNames returns n Deployment pod names with distinct generated suffixes.
func podNames(n int) []string {
	const alphabet = "bcdfghjklmnpqrstvwxz2456789"
	out := make([]string, 0, n)
	for i := range n {
		var suffix strings.Builder
		for k, v := 0, i; k < 5; k, v = k+1, v/len(alphabet) {
			suffix.WriteByte(alphabet[v%len(alphabet)])
		}
		out = append(out, "web-7d4b9c6f5-"+suffix.String())
	}
	return out
}

// shas returns n distinct 40-character git revisions.
func shas(n int) []string {
	out := make([]string, 0, n)
	for i := range n {
		out = append(out, fmt.Sprintf("%040x", 0xabc0+i))
	}
	return out
}

// assertSingle checks that Evaluate yields no finding (want == 0) or exactly
// one finding of heuristic h with confidence want.
func assertSingle(t *testing.T, in Input, opts Options, h string, want float64) {
	t.Helper()
	got := Evaluate(in, opts)
	switch {
	case want == 0 && len(got) != 0:
		t.Errorf("%s{%s} D=%d S=%d: want no finding, got %+v", in.Metric, in.Label, in.Distinct, in.Series, got)
	case want != 0 && (len(got) != 1 || got[0].Heuristic != h || got[0].Confidence != want):
		t.Errorf("%s{%s} D=%d S=%d: want %s %v, got %+v", in.Metric, in.Label, in.Distinct, in.Series, h, want, got)
	}
}

func TestEvaluate_EveryHeuristicFiresOnTwoValuesOnTwoSeries(t *testing.T) {
	cases := []struct {
		label  string
		sample []string
		want   Finding
	}{
		{"request_id", []string{uuidB, uuidA}, Finding{UUID, 0.68, 1, []string{uuidA, uuidB}, ActionDropLabel,
			"100% of 2 sampled values look like UUIDs"}},
		{"started_at", []string{"2024-01-03", "1700000000"}, Finding{Timestamp, 0.64, 1, []string{"1700000000", "2024-01-03"},
			ActionDropLabel, "100% of 2 sampled values look like timestamps"}},
		{"client", []string{"10.0.0.2", "10.0.0.1:9100"}, Finding{IPAddress, 0.61, 1, []string{"10.0.0.1:9100", "10.0.0.2"},
			ActionDropLabel, "100% of 2 sampled values look like IP addresses"}},
		{"trace", []string{"cafe1234", "a1b2c3d4"}, Finding{HexID, 0.61, 1, []string{"a1b2c3d4", "cafe1234"}, ActionDropLabel,
			"100% of 2 sampled values look like hexadecimal IDs"}},
		{"order_id", []string{"77120", "48213"}, Finding{NumericID, 0.53, 1, []string{"48213", "77120"}, ActionDropLabel,
			"100% of 2 sampled values look like numeric IDs"}},
		{"pod", []string{"web-7d4b9c6f5-x2k8p", "web-7d4b9c6f5-b7q2z"}, Finding{PodSuffix, 0.64, 1,
			[]string{"web-7d4b9c6f5-b7q2z", "web-7d4b9c6f5-x2k8p"}, ActionDropLabel,
			"100% of 2 sampled values look like Kubernetes pod names with generated suffixes"}},
		{"path", []string{"/api/users/42", "/api/users/43"}, Finding{PathWithID, 0.61, 1, []string{"/api/users/42", "/api/users/43"},
			ActionNormalizeLabel, "100% of 2 sampled values look like paths containing IDs"}},
	}
	for _, c := range cases {
		t.Run(c.want.Heuristic, func(t *testing.T) {
			got := Evaluate(Input{Metric: "app_requests_total", Label: c.label, Series: 2, Distinct: 2, Sample: c.sample}, Options{})
			if want := []Finding{c.want}; !reflect.DeepEqual(got, want) {
				t.Errorf("Evaluate = %+v\nwant      %+v", got, want)
			}
		})
	}
}

func TestEvaluate_Gates(t *testing.T) {
	sample := []string{uuidA, uuidB, uuidC}
	cases := []struct {
		name     string
		metric   string
		series   uint64
		distinct uint64
		want     float64
	}{
		{"one value adds no series", "m", 1, 1, 0},
		{"two values pass", "m", 2, 2, 0.68},
		{"one value with unknown series", "m", 0, 1, 0},
		{"D=99 just below 100 series per value", "m", 9899, 99, 0.95},
		{"D=99 at 100 series per value is a dimension", "m", 9900, 99, 0},
		{"D=100 below 100 series per value", "m", 9999, 100, 0.95},
		{"D=100 is never a dimension", "m", 10000, 100, 0.95},
		{"unknown series disables the dimension gate", "m", 0, 3, 0.71},
		{"info metric with 99 values", "x_info", 0, 99, 0},
		{"info metric with 100 values", "x_info", 0, 100, 0.95},
		{"info gate needs the _info suffix", "x_information", 3, 3, 0.71},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := Input{Metric: c.metric, Label: "id", Series: c.series, Distinct: c.distinct, Sample: sample[:min(3, int(c.distinct))]}
			assertSingle(t, in, Options{}, UUID, c.want)
		})
	}
}

func TestEvaluate_IgnoreLabels(t *testing.T) {
	cases := []struct {
		name   string
		label  string
		ignore []string
		want   int
	}{
		{"nil uses the defaults", "le", nil, 0},
		{"defaults cover job", "job", nil, 0},
		{"defaults leave other labels alone", "request_id", nil, 1},
		{"empty non-nil ignores nothing", "le", []string{}, 1},
		{"explicit list replaces the defaults", "le", []string{"request_id"}, 1},
		{"explicit list is honoured", "request_id", []string{"request_id"}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := Input{Metric: "m", Label: c.label, Series: 2, Distinct: 2, Sample: []string{uuidA, uuidB}}
			if got := Evaluate(in, Options{IgnoreLabels: c.ignore}); len(got) != c.want {
				t.Errorf("got %d findings, want %d: %+v", len(got), c.want, got)
			}
		})
	}
}

func TestEvaluate_EmptySampleYieldsNothing(t *testing.T) {
	if got := Evaluate(Input{Metric: "m", Label: "request_id", Distinct: 10}, Options{}); got != nil {
		t.Errorf("Evaluate = %+v, want nil", got)
	}
}

func TestEvaluate_MinConfidenceComparesTheUnroundedValue(t *testing.T) {
	half := Input{Metric: "m", Label: "request_id", Distinct: 50, Sample: []string{uuidA, "x"}} // 0.475
	// 11 UUIDs among 21 values: 0.4976, which rounds to 0.50.
	almost := Input{Metric: "m", Label: "request_id", Distinct: 50, Sample: append(uuids(11), numbers(0, 10, 1)...)}
	cases := []struct {
		name string
		in   Input
		min  float64
		want float64
	}{
		{"zero means the default 0.5", half, 0, 0},
		{"lower threshold keeps it, rounded", half, 0.4, 0.48},
		{"threshold above the unrounded value drops it", half, 0.48, 0},
		{"0.4976 is below 0.5 although it rounds to 0.50", almost, 0, 0},
		{"0.4976 passes a lower threshold as 0.50", almost, 0.49, 0.5},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assertSingle(t, c.in, Options{MinConfidence: c.min}, UUID, c.want)
		})
	}
}

func TestEvaluate_MixedSample(t *testing.T) {
	in := Input{Metric: "m", Label: "request_id", Distinct: 50, Sample: []string{uuidA, "GET", uuidB, "POST", uuidC}}

	got := Evaluate(in, Options{})

	want := []Finding{{UUID, 0.57, 0.6, []string{uuidA, uuidB, uuidC}, ActionDropLabel,
		"60% of 5 sampled values look like UUIDs"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Evaluate = %+v\nwant      %+v", got, want)
	}
}

func TestEvaluate_PodSuffixEvidence(t *testing.T) {
	weak := []string{"api-https", "web-x2k8p", "job-b7q2z", "dns-x7v2k"}
	cases := []struct {
		name     string
		sample   []string
		distinct uint64
		want     float64
	}{
		{"weak only, 4 distinct", weak, 4, 0},
		{"weak only, 5 distinct", weak, 5, 0.56},
		{"one strong of two, 2 distinct", []string{"web-7d4b9c6f5-x2k8p", "web-x2k8p"}, 2, 0.57},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := Input{Metric: "m", Label: "pod", Distinct: c.distinct, Sample: c.sample}
			assertSingle(t, in, Options{MinConfidence: -1}, PodSuffix, c.want)
		})
	}
}

func TestEvaluate_OrdersByConfidenceThenName(t *testing.T) {
	cases := []struct {
		name   string
		sample []string
		want   []string
	}{
		{"higher confidence first", []string{uuidA, uuidB, uuidC, "cafe1234", "a1b2c3d4"}, []string{UUID, HexID}},
		{"ties by name", []string{"10.0.0.1", "cafe1234"}, []string{HexID, IPAddress}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := Input{Metric: "m", Label: "x", Distinct: uint64(len(c.sample)), Sample: c.sample}
			got := Evaluate(in, Options{MinConfidence: 0.1})
			names := make([]string, 0, len(got))
			for _, f := range got {
				names = append(names, f.Heuristic)
			}
			if !slices.Equal(names, c.want) {
				t.Errorf("order = %v, want %v (%+v)", names, c.want, got)
			}
		})
	}
}

func TestEvaluate_Rounding(t *testing.T) {
	in := Input{Metric: "m", Label: "x", Distinct: 50, Sample: []string{uuidA, uuidB, "cafe1234"}}

	got := Evaluate(in, Options{MinConfidence: 0.1})

	if len(got) != 2 {
		t.Fatalf("got %+v, want two findings", got)
	}
	if got[0].Confidence != 0.63 || got[0].MatchRatio != 0.6667 {
		t.Errorf("uuid = %v/%v, want 0.63/0.6667", got[0].Confidence, got[0].MatchRatio)
	}
	if got[1].Confidence != 0.28 || got[1].MatchRatio != 0.3333 {
		t.Errorf("hex-id = %v/%v, want 0.28/0.3333", got[1].Confidence, got[1].MatchRatio)
	}
	if got[0].Reason != "67% of 3 sampled values look like UUIDs" {
		t.Errorf("reason = %q", got[0].Reason)
	}
}

func TestEvaluate_ExamplesAreTheThreeSmallestDistinctMatches(t *testing.T) {
	in := Input{Metric: "m", Label: "order_id", Distinct: 50, Sample: []string{"9", "30", "100", "20", "20", "GET"}}

	got := Evaluate(in, Options{})

	if len(got) != 1 || !slices.Equal(got[0].Examples, []string{"100", "20", "30"}) {
		t.Errorf("Evaluate = %+v, want examples [100 20 30]", got)
	}
}

func TestEvaluate_ConfidenceStaysInOpenUnitInterval(t *testing.T) {
	cases := map[string]Input{
		"no evidence":    {Metric: "m", Label: "pod", Distinct: 4, Sample: []string{"api-https"}},
		"rounds to 0.00": {Metric: "m", Label: "x", Distinct: 1000, Sample: append([]string{uuidA}, numbers(0, 999, 1)...)},
	}
	for name, in := range cases {
		for _, f := range Evaluate(in, Options{MinConfidence: -1}) {
			if f.Confidence <= 0 || f.Confidence >= 1 {
				t.Errorf("%s: confidence %v outside (0,1): %+v", name, f.Confidence, f)
			}
		}
	}
}

func TestEvaluate_ShuffledSampleGivesSameResult(t *testing.T) {
	sample := []string{
		uuidA, uuidB, uuidC, "cafe1234", "a1b2c3d4", "10.0.0.1", "/api/users/42",
		"web-7d4b9c6f5-x2k8p", "web-x2k8p", "8231", "2024-01-02", "GET", "",
	}
	in := Input{Metric: "m", Label: "x_id", Series: 13, Distinct: 13, Sample: sample}
	want := Evaluate(in, Options{MinConfidence: 0.01})
	if len(want) < 5 {
		t.Fatalf("want several findings to compare, got %+v", want)
	}
	rng := rand.New(rand.NewPCG(1, 2))
	for range 50 {
		shuffled := slices.Clone(sample)
		rng.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		in.Sample = shuffled

		if got := Evaluate(in, Options{MinConfidence: 0.01}); !reflect.DeepEqual(got, want) {
			t.Fatalf("shuffled %v:\ngot  %+v\nwant %+v", shuffled, got, want)
		}
	}
}

func TestNames_SortedAndComplete(t *testing.T) {
	want := []string{HexID, IPAddress, NumericID, PathWithID, PodSuffix, Timestamp, UUID}

	got := Names()

	if !slices.Equal(got, want) || !slices.IsSorted(got) {
		t.Errorf("Names() = %v, want %v", got, want)
	}
}

func TestDefaultIgnoreLabels_ReturnsFreshCopy(t *testing.T) {
	first := DefaultIgnoreLabels()
	first[0] = "mutated"

	got := DefaultIgnoreLabels()

	if !slices.Equal(got, []string{"le", "quantile", "instance", "job"}) {
		t.Errorf("DefaultIgnoreLabels() = %v after mutating a previous result", got)
	}
}

func FuzzClassify(f *testing.F) {
	for _, tc := range classifyTable {
		for _, v := range tc.positives {
			f.Add(v)
		}
	}
	f.Add("\xff")
	f.Fuzz(func(t *testing.T, v string) {
		if got := Classify(v); got != "" && !slices.Contains(Names(), got) {
			t.Errorf("Classify(%q) = %q, not a heuristic name", v, got)
		}
	})
}
