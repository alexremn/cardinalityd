package otlp

import (
	"errors"
	"fmt"
)

// maxNumberBytes is the longest number, as written, that is read as a
// value; any number of any length is skipped.
const maxNumberBytes = 1024

// skip consumes one value of any type and size without keeping it.
func (s *scanner) skip() error {
	c, err := s.peek()
	if err != nil {
		return eofInside(err)
	}
	switch {
	case c == '{':
		return s.object(func(string) error { return s.skip() })
	case c == '[':
		return s.array(func(int) error { return s.skip() })
	case c == '"':
		_, err := s.str(0)
		return err
	case c == 't':
		return s.literal("true")
	case c == 'f':
		return s.literal("false")
	case c == 'n':
		return s.literal("null")
	case c == '-' || isDigit(c):
		return s.number()
	}
	return syntaxError{s.offset()}
}

// literal consumes the word true, false or null.
func (s *scanner) literal(word string) error {
	if _, err := s.peek(); err != nil {
		return eofInside(err)
	}
	for i := range len(word) {
		c, err := s.inside()
		if err != nil {
			return err
		}
		if c != word[i] {
			return syntaxError{s.offset() - 1}
		}
	}
	return nil
}

// number consumes a number as JSON writes it:
// -?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?
func (s *scanner) number() error {
	c, err := s.inside()
	if err == nil && c == '-' {
		c, err = s.inside()
	}
	if err != nil {
		return err
	}
	switch {
	case c == '0':
		c, err = s.readByte()
	case isDigit(c):
		c, err = s.digits()
	default:
		return syntaxError{s.offset() - 1}
	}
	if err == nil && c == '.' {
		c, err = s.digitsAfter()
	}
	if err == nil && (c == 'e' || c == 'E') {
		// An optional sign, then at least one digit.
		if c, err = s.inside(); err == nil && c != '+' && c != '-' {
			s.unreadByte()
		}
		if err == nil {
			_, err = s.digitsAfter()
		}
	}
	if err != nil {
		return endOfNumber(err)
	}
	// The byte after the number belongs to whatever follows it.
	s.unreadByte()
	return nil
}

// numberText reads a number at the scanner and returns it as written.
func (s *scanner) numberText() (string, error) {
	raw, err := s.captured(maxNumberBytes, nil)
	if errors.Is(err, errCaptureFull) {
		return "", fmt.Errorf("a number longer than %d bytes", maxNumberBytes)
	}
	return string(raw), err
}

// digitsAfter reads at least one digit and returns the first byte after
// the digits.
func (s *scanner) digitsAfter() (byte, error) {
	c, err := s.inside()
	if err != nil {
		return 0, err
	}
	if !isDigit(c) {
		return 0, syntaxError{s.offset() - 1}
	}
	return s.digits()
}

// digits reads digits and returns the first byte after them.
func (s *scanner) digits() (byte, error) {
	for {
		for s.pos < s.end {
			c := s.buf[s.pos]
			s.pos++
			if !isDigit(c) {
				return c, nil
			}
		}
		if err := s.fill(); err != nil {
			return 0, err
		}
	}
}

// endOfNumber: the input may end right after a number; whoever reads next
// finds the end.
func endOfNumber(err error) error {
	if errors.Is(err, errEndOfInput) {
		return nil
	}
	return err
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }
