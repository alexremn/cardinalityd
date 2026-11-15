package otlp

import (
	"unicode/utf8"
)

// strResult is a string the scanner read.
type strResult struct {
	text string
	// over: the string as written, between its quotes, is longer than the
	// limit, and text is empty.
	over bool
	// replaced: invalid UTF-8 or a lone surrogate became U+FFFD, as
	// encoding/json does, so different strings can read alike.
	replaced bool
}

// str reads a string at the scanner. It keeps the decoded text while the
// string as written, between its quotes, is at most limit bytes; past that
// it validates the rest without keeping it and reports over. A limit of 0
// keeps nothing.
func (s *scanner) str(limit int) (strResult, error) {
	if err := s.expect('"'); err != nil {
		return strResult{}, err
	}
	d := decoder{keep: limit > 0, limit: limit, out: s.text[:0]}
	defer func() { s.text = d.out[:0] }()
	for {
		// The plain run up to the next quote, backslash or control
		// character, within the buffer.
		i := s.pos
		for i < s.end && s.buf[i] != '"' && s.buf[i] != '\\' && s.buf[i] >= 0x20 {
			i++
		}
		if i > s.pos {
			d.plain(s.buf[s.pos:i])
			s.pos = i
		}
		c, err := s.inside()
		switch {
		case err != nil:
			return strResult{}, err
		case c == '"':
			return d.result(), nil
		case c == '\\':
			if err := s.escape(&d); err != nil {
				return strResult{}, err
			}
		case c < 0x20:
			return strResult{}, syntaxError{s.offset() - 1}
		default:
			// The run ended at the end of the buffer.
			s.unreadByte()
		}
	}
}

// decoder builds a string's text as its parts are read.
type decoder struct {
	keep     bool
	limit, n int // n counts the bytes as written
	out      []byte
	high     rune // a high surrogate waiting for its low half
	replaced bool
}

func (d *decoder) plain(b []byte) {
	d.flushHigh()
	d.n += len(b)
	if d.keep && d.n <= d.limit {
		d.out = append(d.out, b...)
	}
}

// add appends a decoded rune that took width bytes as written.
func (d *decoder) add(r rune, width int) {
	d.n += width
	if d.keep && d.n <= d.limit {
		d.out = utf8.AppendRune(d.out, r)
	}
}

// unit takes one \u escape, pairing surrogates as encoding/json does.
func (d *decoder) unit(r rune) {
	switch {
	case d.high != 0 && 0xDC00 <= r && r <= 0xDFFF:
		pair := 0x10000 + (d.high-0xD800)<<10 + (r - 0xDC00)
		d.high = 0
		d.add(pair, 6)
	case 0xD800 <= r && r <= 0xDBFF:
		d.flushHigh()
		d.high = r
		d.n += 6
	case 0xDC00 <= r && r <= 0xDFFF:
		d.flushHigh()
		d.replaced = true
		d.add(utf8.RuneError, 6)
	default:
		d.flushHigh()
		d.add(r, 6)
	}
}

// flushHigh writes a high surrogate that got no low half as U+FFFD.
func (d *decoder) flushHigh() {
	if d.high != 0 {
		d.high = 0
		d.replaced = true
		if d.keep && d.n <= d.limit {
			d.out = utf8.AppendRune(d.out, utf8.RuneError)
		}
	}
}

func (d *decoder) result() strResult {
	d.flushHigh()
	if !d.keep || d.n > d.limit {
		return strResult{over: d.keep}
	}
	if utf8.Valid(d.out) {
		return strResult{text: string(d.out), replaced: d.replaced}
	}
	// As encoding/json does: each byte that starts no valid rune becomes
	// U+FFFD.
	fixed := make([]byte, 0, len(d.out)+8)
	for b := d.out; len(b) > 0; {
		r, size := utf8.DecodeRune(b)
		if r == utf8.RuneError && size == 1 {
			fixed = utf8.AppendRune(fixed, utf8.RuneError)
		} else {
			fixed = append(fixed, b[:size]...)
		}
		b = b[size:]
	}
	return strResult{text: string(fixed), replaced: true}
}

// escape reads what follows a backslash in a string.
func (s *scanner) escape(d *decoder) error {
	c, err := s.inside()
	if err != nil {
		return err
	}
	switch c {
	case '"', '\\', '/':
		d.flushHigh()
		d.add(rune(c), 2)
	case 'b', 'f', 'n', 'r', 't':
		d.flushHigh()
		d.add(control(c), 2)
	case 'u':
		var r rune
		for range 4 {
			h, err := s.inside()
			if err != nil {
				return err
			}
			v, ok := hexValue(h)
			if !ok {
				return syntaxError{s.offset() - 1}
			}
			r = r<<4 | v
		}
		d.unit(r)
	default:
		return syntaxError{s.offset() - 1}
	}
	return nil
}

// control is the character an escape such as \n stands for.
func control(c byte) rune {
	switch c {
	case 'b':
		return '\b'
	case 'f':
		return '\f'
	case 'n':
		return '\n'
	case 'r':
		return '\r'
	}
	return '\t'
}

func hexValue(c byte) (rune, bool) {
	switch {
	case '0' <= c && c <= '9':
		return rune(c - '0'), true
	case 'a' <= c && c <= 'f':
		return rune(c-'a') + 10, true
	case 'A' <= c && c <= 'F':
		return rune(c-'A') + 10, true
	}
	return 0, false
}

// appendJSONString writes s as a JSON string the way encoding/json does
// without HTML escaping: quotes, backslashes and control characters
// escaped, U+2028 and U+2029 too, invalid UTF-8 as U+FFFD.
func appendJSONString(dst []byte, s string) []byte {
	const hex = "0123456789abcdef"
	dst = append(dst, '"')
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			switch {
			case c == '"' || c == '\\':
				dst = append(dst, '\\', c)
			case c == '\n':
				dst = append(dst, '\\', 'n')
			case c == '\r':
				dst = append(dst, '\\', 'r')
			case c == '\t':
				dst = append(dst, '\\', 't')
			case c == '\b':
				dst = append(dst, '\\', 'b')
			case c == '\f':
				dst = append(dst, '\\', 'f')
			case c < 0x20:
				dst = append(dst, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
			default:
				dst = append(dst, c)
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			dst = append(dst, `�`...)
		case r == ' ' || r == ' ':
			dst = append(dst, '\\', 'u', '2', '0', '2', hex[r&0xf])
		default:
			dst = append(dst, s[i:i+size]...)
		}
		i += size
	}
	return append(dst, '"')
}
