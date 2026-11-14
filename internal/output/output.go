// Package output renders text tables and JSON, and makes untrusted strings
// safe to print on a terminal.
package output

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

const notAvailable = "n/a"

// Sanitize makes untrusted text safe for a terminal: invalid UTF-8 and every
// control or non-printable character (including ESC, CR, LF, TAB and the
// Unicode bidi/format controls) is replaced by U+FFFD.
func Sanitize(s string) string {
	i := strings.IndexFunc(s, unsafeRune)
	if i < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	b.WriteString(s[:i])
	for _, r := range s[i:] {
		if unsafeRune(r) {
			r = utf8.RuneError
		}
		b.WriteRune(r)
	}
	return b.String()
}

// unsafeRune also reports a correctly encoded U+FFFD; replacing it with
// itself is harmless and keeps the check to a single comparison.
func unsafeRune(r rune) bool { return r == utf8.RuneError || !unicode.IsPrint(r) }

// Truncate shortens s to at most maxRunes runes, ending in "…" when it cut.
// maxRunes < 1 returns "".
func Truncate(s string, maxRunes int) string {
	if maxRunes < 1 {
		return ""
	}
	n, cut := 0, 0
	for i := range s {
		if n == maxRunes-1 {
			cut = i
		}
		if n == maxRunes {
			return s[:cut] + "…"
		}
		n++
	}
	return s
}

// Plural formats a count with its noun: 1 → "1 metric", 1234 → "1,234 metrics".
// The plural is the singular plus "s".
func Plural(n uint64, singular string) string {
	if n == 1 {
		return "1 " + singular
	}
	return Count(n) + " " + singular + "s"
}

// Count formats n with thousands separators: 1234567 → "1,234,567".
func Count(n uint64) string { return group(strconv.FormatUint(n, 10)) }

// group inserts a comma between every three digits from the right.
func group(digits string) string {
	if len(digits) <= 3 {
		return digits
	}
	head := len(digits) % 3
	if head == 0 {
		head = 3
	}
	var b strings.Builder
	b.Grow(len(digits) + len(digits)/3)
	b.WriteString(digits[:head])
	for i := head; i < len(digits); i += 3 {
		b.WriteByte(',')
		b.WriteString(digits[i : i+3])
	}
	return b.String()
}

// USD formats a dollar amount: 1234.5 → "$1,234.50"; amounts below one cent
// but above zero → "<$0.01"; NaN, Inf and negatives → "n/a".
func USD(v float64) string {
	switch {
	case math.IsNaN(v) || math.IsInf(v, 0) || v < 0:
		return notAvailable
	case v == 0: // also -0, which would format as "-0.00"
		return "$0.00"
	case v < 0.01:
		return "<$0.01"
	}
	whole, cents, _ := strings.Cut(strconv.FormatFloat(v, 'f', 2, 64), ".")
	return "$" + group(whole) + "." + cents
}

// Percent formats a ratio: 0.1234 → "12.3%".
func Percent(ratio float64) string {
	p := ratio * 100 // checked after scaling, which can overflow a finite ratio
	if math.IsNaN(p) || math.IsInf(p, 0) {
		return notAvailable
	}
	s := strconv.FormatFloat(p, 'f', 1, 64)
	if s == "-0.0" { // -0 and tiny negatives
		s = "0.0"
	}
	return s + "%"
}

// WriteJSON writes v as indented JSON (two spaces), without HTML escaping,
// followed by a newline. Every character a terminal could act on is written
// as a \uXXXX escape, so the output is safe to print as it is.
func WriteJSON(w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("write JSON: %w", err)
	}
	if _, err := w.Write(escapeUnprintable(buf.Bytes())); err != nil {
		return fmt.Errorf("write JSON: %w", err)
	}
	return nil
}

// escapeUnprintable escapes what the JSON encoder leaves raw but a terminal
// may interpret: C1 controls, bidi overrides and other format characters.
// They can only occur inside strings — the encoder has already escaped the
// ASCII controls, and everything outside strings is ASCII — so a \u escape
// is always valid where one is found.
func escapeUnprintable(doc []byte) []byte {
	first := bytes.IndexFunc(doc, rawUnprintable)
	if first < 0 {
		return doc
	}
	out := make([]byte, 0, len(doc)+64)
	out = append(out, doc[:first]...)
	for _, r := range string(doc[first:]) {
		if !rawUnprintable(r) {
			out = utf8.AppendRune(out, r)
			continue
		}
		if r1, r2 := utf16.EncodeRune(r); r1 != utf8.RuneError {
			out = fmt.Appendf(out, `\u%04x\u%04x`, r1, r2)
			continue
		}
		out = fmt.Appendf(out, `\u%04x`, r)
	}
	return out
}

// rawUnprintable reports the characters the encoder leaves raw although a
// terminal may act on them: DEL and everything non-printable above ASCII.
// The ASCII characters below DEL are either printable, escaped by the
// encoder, or the document's own line feeds.
func rawUnprintable(r rune) bool { return r == 0x7f || (r > 0x7f && !unicode.IsPrint(r)) }
