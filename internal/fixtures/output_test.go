package fixtures

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/common/model"
)

func TestGenerate_HistogramIsCumulativeAndMatchesCount(t *testing.T) {
	// Arrange
	out, _ := generate(t, Spec{Scale: 1})
	series, types := parseExposition(t, out)
	if types["fixture_request_duration_seconds"] != model.MetricTypeHistogram {
		t.Fatalf("histogram family type = %q", types["fixture_request_duration_seconds"])
	}

	// Act
	buckets := map[string][]float64{}
	counts := map[string]float64{}
	for _, s := range series {
		switch s.metric {
		case "fixture_request_duration_seconds_bucket":
			buckets[s.labels["handler"]] = append(buckets[s.labels["handler"]], s.value)
			if s.labels["le"] == "+Inf" {
				counts[s.labels["handler"]+"/inf"] = s.value
			}
		case "fixture_request_duration_seconds_count":
			counts[s.labels["handler"]] = s.value
		}
	}

	// Assert
	if len(buckets) != 6 {
		t.Fatalf("%d handlers with buckets, want 6", len(buckets))
	}
	for handler, bs := range buckets {
		if !slices.IsSorted(bs) {
			t.Errorf("%s: buckets not cumulative: %v", handler, bs)
		}
		if counts[handler] == 0 || counts[handler] != counts[handler+"/inf"] {
			t.Errorf("%s: _count %v != +Inf bucket %v", handler, counts[handler], counts[handler+"/inf"])
		}
	}
}

func TestGenerate_EveryFamilyIsTyped(t *testing.T) {
	// Arrange
	out, _ := generate(t, Spec{Scale: 2})

	// Act
	series, types := parseExposition(t, out)

	// Assert
	if want := 12; len(types) != want {
		t.Errorf("%d typed families, want %d", len(types), want)
	}
	for _, s := range series {
		family := s.metric
		if strings.HasPrefix(family, "fixture_request_duration_seconds_") {
			family = "fixture_request_duration_seconds"
		}
		if _, ok := types[family]; !ok {
			t.Errorf("series %s has no # TYPE", s.metric)
		}
	}
	if !bytes.HasSuffix(out, []byte("\n")) {
		t.Error("output does not end with a newline")
	}
}

func TestGenerate_ScaleZeroMeansDefault(t *testing.T) {
	// Act
	zero, zeroTruth := generate(t, Spec{Seed: 9})
	def, defTruth := generate(t, Spec{Seed: 9, Scale: DefaultScale})

	// Assert
	if !bytes.Equal(zero, def) || !reflect.DeepEqual(zeroTruth, defTruth) {
		t.Fatal("Scale 0 differs from DefaultScale")
	}
	if want := 277 + 7*DefaultScale; zeroTruth.Series != want {
		t.Errorf("Series = %d, want %d", zeroTruth.Series, want)
	}
}

func TestGenerate_RejectsInvalidScale(t *testing.T) {
	for _, scale := range []int{-1, maxScale + 1} {
		// Arrange
		var buf bytes.Buffer

		// Act
		truth, err := Generate(&buf, Spec{Scale: scale})

		// Assert
		if err == nil {
			t.Errorf("Scale %d: want error", scale)
		}
		if !reflect.DeepEqual(truth, Truth{}) || buf.Len() != 0 {
			t.Errorf("Scale %d: wrote %d bytes, truth %+v", scale, buf.Len(), truth)
		}
	}
}

var errWrite = errors.New("disk full")

// failingWriter accepts limit bytes, then fails every write.
type failingWriter struct{ limit int }

func (w *failingWriter) Write(p []byte) (int, error) {
	if len(p) > w.limit {
		n := w.limit
		w.limit = 0
		return n, errWrite
	}
	w.limit -= len(p)
	return len(p), nil
}

func TestGenerate_ReturnsWriteErrors(t *testing.T) {
	// The limits fail the write in the controls, the histogram and the
	// exploding metrics respectively.
	for _, limit := range []int{0, 5000, 14_000, 200_000} {
		// Act
		truth, err := Generate(&failingWriter{limit: limit}, Spec{Scale: 2000})

		// Assert
		if !errors.Is(err, errWrite) {
			t.Errorf("limit %d: err = %v, want %v", limit, err, errWrite)
		}
		if !reflect.DeepEqual(truth, Truth{}) {
			t.Errorf("limit %d: truth returned alongside an error", limit)
		}
	}
}

// countingWriter records the size of every write.
type countingWriter struct{ sizes []int }

func (w *countingWriter) Write(p []byte) (int, error) {
	w.sizes = append(w.sizes, len(p))
	return len(p), nil
}

func TestGenerate_StreamsInBoundedWrites(t *testing.T) {
	// Arrange
	w := &countingWriter{}

	// Act
	if _, err := Generate(w, Spec{Scale: 5000}); err != nil {
		t.Fatal(err)
	}

	// Assert
	if len(w.sizes) < 10 {
		t.Fatalf("only %d writes: output is not streamed", len(w.sizes))
	}
	if biggest := slices.Max(w.sizes); biggest > 64<<10 {
		t.Errorf("largest write %d bytes: output is buffered whole", biggest)
	}
}

func TestAppendEscaped(t *testing.T) {
	tests := []struct{ in, want string }{
		{"plain", "plain"},
		{`back\slash`, `back\\slash`},
		{`say "hi"`, `say \"hi\"`},
		{"two\nlines", `two\nlines`},
		{"", ""},
	}
	for _, tt := range tests {
		if got := string(appendEscaped(nil, tt.in)); got != tt.want {
			t.Errorf("appendEscaped(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
