package output

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

func TestFirstRows(t *testing.T) {
	items := []int{1, 2, 3}
	tests := []struct {
		rows       int
		wantShown  []int
		wantHidden int
	}{
		{0, items, 0},
		{2, items[:2], 1},
		{3, items, 0},
		{5, items, 0},
	}
	for _, tt := range tests {
		shown, hidden := FirstRows(items, tt.rows)
		if !reflect.DeepEqual(shown, tt.wantShown) || hidden != tt.wantHidden {
			t.Errorf("FirstRows(rows %d) = %v, %d; want %v, %d", tt.rows, shown, hidden, tt.wantShown, tt.wantHidden)
		}
	}
}

func TestNotShown(t *testing.T) {
	tests := []struct {
		hidden int
		want   string
	}{
		{0, ""},
		{1, "… 1 more metric not shown; `--format json` has all of them"},
		{1234, "… 1,234 more metrics not shown; `--format json` has all of them"},
	}
	for _, tt := range tests {
		if got := NotShown(tt.hidden, "metric"); got != tt.want {
			t.Errorf("NotShown(%d) = %q, want %q", tt.hidden, got, tt.want)
		}
	}
}

func TestShortNames(t *testing.T) {
	// Arrange: a name past the limit, holding a line break and a pipe.
	long := strings.Repeat("n", MaxNameRunes) + "\n|"
	cut := strings.Repeat("n", MaxNameRunes-1) + "…"

	// Act + Assert
	for name, got := range map[string][2]string{
		"Short":             {Short(long), cut},
		"Quote":             {Quote("a\nb"), `"a\nb"`},
		"Quote of a long":   {Quote(long), `"` + cut + `"`},
		"MarkdownShortCode": {MarkdownShortCode(long), "`" + cut + "`"},
		"MarkdownShortCell": {MarkdownShortCell("a|" + long), "`a\\|" + strings.Repeat("n", MaxNameRunes-3) + "…`"},
	} {
		if got[0] != got[1] {
			t.Errorf("%s = %q, want %q", name, got[0], got[1])
		}
	}
}

func TestWriteNotShown(t *testing.T) {
	var none, some bytes.Buffer

	WriteNotShown(&none, 0, "metric")
	WriteNotShown(&some, 2, "metric")

	if none.Len() != 0 || some.String() != "\n"+NotShown(2, "metric")+"\n" {
		t.Errorf("wrote %q and %q", none.String(), some.String())
	}
}
