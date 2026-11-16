package output

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

const columnGap = "  "

// Align is the horizontal alignment of a column.
type Align int

const (
	// Left aligns cells to the left edge of the column.
	Left Align = iota
	// Right aligns cells to the right edge of the column, for numbers.
	Right
)

// Column describes one table column.
type Column struct {
	Header string
	Align  Align
	// MaxWidth truncates cells to this many runes; zero means unlimited.
	MaxWidth int
}

// Table collects rows and renders them as aligned text.
type Table struct {
	columns []Column
	rows    [][]string
	err     error
}

// NewTable returns an empty table with the given columns.
func NewTable(columns ...Column) *Table {
	return &Table{columns: slices.Clone(columns)}
}

// Row appends a row. Missing cells are empty; extra cells are an error
// returned by Write.
func (t *Table) Row(cells ...string) {
	if len(cells) > len(t.columns) {
		if t.err == nil {
			t.err = fmt.Errorf("table row %d has %d cells for %d columns", len(t.rows)+1, len(cells), len(t.columns))
		}
		return
	}
	t.rows = append(t.rows, slices.Clone(cells))
}

// Write renders the table: header row, one line per row, columns separated
// by two spaces, no trailing spaces, every cell passed through Sanitize.
func (t *Table) Write(w io.Writer) error {
	if t.err != nil {
		return t.err
	}
	if len(t.columns) == 0 {
		return nil
	}
	lines := make([][]string, 0, len(t.rows)+1)
	header := make([]string, len(t.columns))
	for i, c := range t.columns {
		header[i] = Sanitize(c.Header)
	}
	lines = append(lines, header)
	for _, row := range t.rows {
		lines = append(lines, t.cells(row))
	}
	// ponytail: width counts runes, so East Asian wide characters and
	// combining marks misalign; a display-width library would fix that.
	widths := make([]int, len(t.columns))
	for _, line := range lines {
		for i, cell := range line {
			widths[i] = max(widths[i], utf8.RuneCountInString(cell))
		}
	}
	var b strings.Builder
	for _, line := range lines {
		t.writeLine(&b, line, widths)
	}
	if _, err := io.WriteString(w, b.String()); err != nil {
		return fmt.Errorf("write table: %w", err)
	}
	return nil
}

// cells sanitizes and truncates a row, filling missing cells with "".
func (t *Table) cells(row []string) []string {
	out := make([]string, len(t.columns))
	for i, cell := range row {
		out[i] = Sanitize(cell)
		if t.columns[i].MaxWidth > 0 {
			out[i] = Truncate(out[i], t.columns[i].MaxWidth)
		}
	}
	return out
}

func (t *Table) writeLine(b *strings.Builder, line []string, widths []int) {
	var l strings.Builder
	for i, cell := range line {
		if i > 0 {
			l.WriteString(columnGap)
		}
		pad := strings.Repeat(" ", widths[i]-utf8.RuneCountInString(cell))
		if t.columns[i].Align == Right {
			l.WriteString(pad)
			l.WriteString(cell)
		} else {
			l.WriteString(cell)
			l.WriteString(pad)
		}
	}
	// Trimming covers the unpadded last column and empty trailing cells.
	// Cells are sanitized one by one, so the line as a whole is checked for a
	// workflow command again: padding or an empty first cell must not make one.
	b.WriteString(defuseLeadingCommand(strings.TrimRight(l.String(), " ")))
	b.WriteByte('\n')
}
