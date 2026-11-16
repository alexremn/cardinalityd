package output

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func render(t *testing.T, tb *Table) string {
	t.Helper()
	var buf bytes.Buffer
	if err := tb.Write(&buf); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	return buf.String()
}

func TestTable_AlignsTruncatesAndFillsMissingCells(t *testing.T) {
	// Arrange
	tb := NewTable(
		Column{Header: "NAME"},
		Column{Header: "COUNT", Align: Right},
		Column{Header: "NOTE", MaxWidth: 5},
	)
	tb.Row("alpha", "1", "short")
	tb.Row("b", "1,000", "much longer text")
	tb.Row("c")
	want := "NAME   COUNT  NOTE\n" +
		"alpha      1  short\n" +
		"b      1,000  much…\n" +
		"c\n"

	// Act
	got := render(t, tb)

	// Assert
	if got != want {
		t.Errorf("Write() =\n%s\nwant\n%s", got, want)
	}
}

func TestTable_RightAlignedLastColumn(t *testing.T) {
	tb := NewTable(Column{Header: "KEY"}, Column{Header: "N", Align: Right})
	tb.Row("a", "12345")
	tb.Row("bb", "")
	want := "KEY      N\n" +
		"a    12345\n" +
		"bb\n"

	if got := render(t, tb); got != want {
		t.Errorf("Write() =\n%q\nwant\n%q", got, want)
	}
}

func TestTable_WidthCountsRunes(t *testing.T) {
	tb := NewTable(Column{Header: "K"}, Column{Header: "V"})
	tb.Row("日本語", "x")
	tb.Row("ab", "y")
	want := "K    V\n" +
		"日本語  x\n" +
		"ab   y\n"

	if got := render(t, tb); got != want {
		t.Errorf("Write() =\n%q\nwant\n%q", got, want)
	}
}

func TestTable_SanitizesHostileCells(t *testing.T) {
	// Arrange
	tb := NewTable(Column{Header: "K\x1b[2J"}, Column{Header: "V"})
	tb.Row("evil\nK  V\nforged", "\x1b]8;;http://x\x07link")
	tb.Row("ok", "a\u202Eb")

	// Act
	got := render(t, tb)

	// Assert
	if n := strings.Count(got, "\n"); n != 3 {
		t.Errorf("output has %d lines, want 3:\n%s", n, got)
	}
	if strings.ContainsAny(got, "\x1b\x07\r\u202E") {
		t.Errorf("output keeps control characters: %q", got)
	}
	if !strings.HasPrefix(got, "K"+fffd+"[2J") {
		t.Errorf("header not sanitized: %q", got)
	}
}

func TestTable_NoLineIsAWorkflowCommand(t *testing.T) {
	// Arrange
	tb := NewTable(Column{Header: "A"}, Column{Header: "B"})
	tb.Row("::add-mask::s", "x")
	tb.Row("", "::error::x")
	tb.Row("  ::warning::y")

	// Act
	out := render(t, tb)

	// Assert
	for line := range strings.SplitSeq(strings.TrimSuffix(out, "\n"), "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, " "), "::") {
			t.Errorf("line %q starts with ::", line)
		}
	}
	if !strings.Contains(out, "\uFFFD:add-mask::s") || !strings.Contains(out, "\uFFFD:error::x") {
		t.Errorf("the commands are not defused:\n%s", out)
	}
}

func TestDefuseLeadingCommand(t *testing.T) {
	tests := []struct{ in, want string }{
		{"::x", "\uFFFD:x"},
		{"   ::x", "   \uFFFD:x"},
		{" a::x", " a::x"},
		{":", ":"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := defuseLeadingCommand(tt.in); got != tt.want {
			t.Errorf("defuseLeadingCommand(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestTable_NoTrailingSpaces(t *testing.T) {
	tb := NewTable(Column{Header: "A"}, Column{Header: "B"}, Column{Header: "C"})
	tb.Row("x", "", "")
	tb.Row("", "y ", "")
	tb.Row("long value", "", "z")

	for i, line := range strings.Split(strings.TrimSuffix(render(t, tb), "\n"), "\n") {
		if strings.HasSuffix(line, " ") {
			t.Errorf("line %d has trailing spaces: %q", i, line)
		}
	}
}

func TestTable_EmptyTableWritesHeaderOnly(t *testing.T) {
	tb := NewTable(Column{Header: "NAME"}, Column{Header: "COUNT", Align: Right})

	if got, want := render(t, tb), "NAME  COUNT\n"; got != want {
		t.Errorf("Write() = %q, want %q", got, want)
	}
}

func TestTable_ZeroColumnsWritesNothing(t *testing.T) {
	tb := NewTable()
	tb.Row()

	if got := render(t, tb); got != "" {
		t.Errorf("Write() = %q, want nothing", got)
	}
}

func TestTable_ExtraCellsAreAnError(t *testing.T) {
	// Arrange
	tb := NewTable(Column{Header: "A"})
	tb.Row("1")
	tb.Row("1", "2")
	tb.Row("1", "2", "3")
	var buf bytes.Buffer

	// Act
	err := tb.Write(&buf)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "row 2") {
		t.Errorf("Write() error = %v, want an error naming row 2", err)
	}
	if buf.Len() != 0 {
		t.Errorf("Write() wrote %q despite the error", buf.String())
	}
}

func TestTable_ReturnsWriteError(t *testing.T) {
	boom := errors.New("boom")
	tb := NewTable(Column{Header: "A"})
	tb.Row("1")

	if err := tb.Write(failingWriter{boom}); !errors.Is(err, boom) {
		t.Errorf("Write() error = %v, want %v", err, boom)
	}
}

func TestTable_KeepsOwnCopyOfInput(t *testing.T) {
	cols := []Column{{Header: "A"}}
	cells := []string{"before"}
	tb := NewTable(cols...)
	tb.Row(cells...)

	cols[0].Header = "CHANGED"
	cells[0] = "changed"

	if got, want := render(t, tb), "A\nbefore\n"; got != want {
		t.Errorf("Write() = %q, want %q", got, want)
	}
}

func FuzzTable(f *testing.F) {
	f.Add("a|b|c|d", uint8(2), uint8(0))
	f.Add("x\ny|\x1b[31m|\u202E", uint8(3), uint8(2))
	f.Add("", uint8(1), uint8(1))
	f.Add("||||", uint8(4), uint8(7))
	f.Fuzz(func(t *testing.T, data string, ncols, width uint8) {
		// Arrange
		cols := make([]Column, int(ncols%4)+1)
		for i := range cols {
			cols[i] = Column{Header: "H", Align: Align(i % 2), MaxWidth: int(width % 8)}
		}
		tb := NewTable(cols...)
		rows := 0
		if data != "" {
			cells := strings.Split(data, "|")
			for start := 0; start < len(cells); start += len(cols) {
				tb.Row(cells[start:min(start+len(cols), len(cells))]...)
				rows++
			}
		}
		var buf bytes.Buffer

		// Act
		if err := tb.Write(&buf); err != nil {
			t.Fatalf("Write() error = %v", err)
		}

		// Assert
		out := buf.String()
		if n := strings.Count(out, "\n"); n != rows+1 {
			t.Fatalf("output has %d lines for %d rows:\n%q", n, rows, out)
		}
		if !utf8.ValidString(out) {
			t.Fatalf("output is not valid UTF-8: %q", out)
		}
		for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
			if strings.HasSuffix(line, " ") || strings.IndexFunc(line, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
				t.Fatalf("unsafe or padded line %q", line)
			}
			if strings.Contains(line, "##[") || strings.HasPrefix(strings.TrimLeft(line, " "), "::") {
				t.Fatalf("line %q is a workflow command", line)
			}
		}
	})
}
