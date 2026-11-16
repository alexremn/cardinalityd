package output

import (
	"fmt"
	"io"
	"strconv"
)

// MaxNameRunes is where the human views and the messages shorten a name;
// JSON carries names whole.
const MaxNameRunes = 120

// Short makes an untrusted name safe and short enough for a line of text.
func Short(s string) string { return Truncate(Sanitize(s), MaxNameRunes) }

// Quote shortens an untrusted name and quotes it as Go source does, for a
// message: the quotes show where it starts and ends, the escapes what it holds.
func Quote(s string) string { return strconv.Quote(Truncate(s, MaxNameRunes)) }

// MarkdownShortCode is MarkdownCode of a shortened name.
func MarkdownShortCode(s string) string { return MarkdownCode(Truncate(s, MaxNameRunes)) }

// MarkdownShortCell is MarkdownCell of a shortened name.
func MarkdownShortCell(s string) string { return MarkdownCell(Truncate(s, MaxNameRunes)) }

// FirstRows returns at most rows items, all of them when rows is zero, and
// how many it left out.
func FirstRows[T any](items []T, rows int) (shown []T, hidden int) {
	if rows > 0 && len(items) > rows {
		return items[:rows], len(items) - rows
	}
	return items, 0
}

// NotShown says how many items of a list a view left out, so that a
// shortened view is never mistaken for the whole; empty when it left out
// none. noun is the singular of the items.
func NotShown(hidden int, noun string) string {
	if hidden <= 0 {
		return ""
	}
	return fmt.Sprintf("… %s not shown; `--format json` has all of them", Plural(uint64(hidden), "more "+noun))
}

// WriteNotShown writes the NotShown line after a blank line, which also
// ends a Markdown table; nothing when the view left out nothing.
func WriteNotShown(w io.Writer, hidden int, noun string) {
	if hidden > 0 {
		fmt.Fprintf(w, "\n%s\n", NotShown(hidden, noun))
	}
}
