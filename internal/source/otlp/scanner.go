package otlp

import (
	"errors"
	"fmt"
	"io"
)

const (
	// maxDepth bounds how deeply arrays and objects nest. OTLP itself nests
	// about a dozen levels, plus what an attribute value nests.
	maxDepth = 128
	// maxKeyBytes is the longest object key, as written, that can be one the
	// walker knows: six times the longest such key, which is what it takes
	// written entirely as \u escapes. A longer key is read as unknown
	// without being kept.
	maxKeyBytes = 6 * 32
	// unknownKey stands for a key too long to be known. Decoded keys are
	// valid UTF-8, so it cannot collide with one.
	unknownKey = "\xff"
	// bufferBytes is the scanner's read buffer.
	bufferBytes = 64 << 10
)

var (
	// errEndOfInput is the end of the input between documents. Only the
	// scanner returns it, so nothing else can pass for it.
	errEndOfInput = errors.New("end of input")
	// errTruncated is the end of the input inside a value.
	errTruncated = errors.New("the input ends inside the document; a file the Collector is still writing can end in a partial line")
	errTooDeep   = fmt.Errorf("values nested deeper than %d levels", maxDepth)
	// errCaptureFull ends a capture that would exceed its limit; the caller
	// says which limit that was.
	errCaptureFull = errors.New("captured value too large")
)

// scanner reads JSON from a stream one token at a time and keeps only what
// it is asked to: a string it returns is capped in length, a value it
// captures is capped in bytes, and everything it skips — strings, numbers,
// arrays and objects of any size — passes through its fixed buffer without
// being held.
type scanner struct {
	r        io.Reader
	buf      []byte
	pos, end int   // buf[pos:end] is unread
	base     int64 // offset in the input of buf[0]
	rerr     error // what the reader ended with, once buf is drained
	err      error // a capture overflowed: the scanner is done
	depth    int
	text     []byte // reused while a string is decoded

	// While capturing, consumed bytes from buf[capFrom:] belong to capture;
	// they are copied out before buf is refilled.
	capturing bool
	capture   []byte
	capFrom   int
	capLimit  int
}

func newScanner(r io.Reader, off int64) *scanner {
	return &scanner{r: r, buf: make([]byte, bufferBytes), base: off}
}

// newBytesScanner reads b in place, as the bytes at offset off of the input.
func newBytesScanner(b []byte, off int64) *scanner {
	return &scanner{r: emptyReader{}, buf: b, end: len(b), base: off}
}

type emptyReader struct{}

func (emptyReader) Read([]byte) (int, error) { return 0, io.EOF }

// syntaxError is input that is not JSON, at an offset.
type syntaxError struct{ off int64 }

func (e syntaxError) Error() string { return fmt.Sprintf("invalid JSON at byte offset %d", e.off) }

// offset is the offset in the input of the next byte.
func (s *scanner) offset() int64 { return s.base + int64(s.pos) }

func (s *scanner) readByte() (byte, error) {
	if s.pos < s.end {
		c := s.buf[s.pos]
		s.pos++
		return c, nil
	}
	if err := s.fill(); err != nil {
		return 0, err
	}
	c := s.buf[s.pos]
	s.pos++
	return c, nil
}

// unreadByte puts back the byte just read.
func (s *scanner) unreadByte() { s.pos-- }

// fill reads more input into an empty buffer. The end of the input comes
// back as errEndOfInput.
func (s *scanner) fill() error {
	if s.err != nil {
		return s.err
	}
	if s.capturing {
		s.capture = append(s.capture, s.buf[s.capFrom:s.pos]...)
		s.capFrom = 0
		if len(s.capture) > s.capLimit {
			s.err = errCaptureFull
			return s.err
		}
	}
	s.base += int64(s.pos)
	s.pos, s.end = 0, 0
	// As bufio does, a reader that keeps returning nothing is given up on.
	for range 100 {
		switch {
		case errors.Is(s.rerr, io.EOF):
			return errEndOfInput
		case s.rerr != nil:
			return s.rerr
		}
		s.end, s.rerr = s.r.Read(s.buf)
		if s.end > 0 {
			return nil
		}
	}
	return io.ErrNoProgress
}

// peek returns the next byte that is not whitespace without consuming it.
func (s *scanner) peek() (byte, error) {
	for {
		for ; s.pos < s.end; s.pos++ {
			if c := s.buf[s.pos]; c != ' ' && c != '\t' && c != '\n' && c != '\r' {
				return c, nil
			}
		}
		if err := s.fill(); err != nil {
			return 0, err
		}
	}
}

// inside reads a byte that must exist: the input cannot end inside a value.
func (s *scanner) inside() (byte, error) {
	c, err := s.readByte()
	return c, eofInside(err)
}

// expect consumes whitespace and then the byte want.
func (s *scanner) expect(want byte) error {
	c, err := s.peek()
	if err != nil {
		return eofInside(err)
	}
	if c != want {
		return syntaxError{s.offset()}
	}
	s.pos++
	return nil
}

// next consumes whitespace and returns the byte after it.
func (s *scanner) next() (byte, error) {
	c, err := s.peek()
	if err != nil {
		return 0, eofInside(err)
	}
	s.pos++
	return c, nil
}

// object reads an object, calling fn with the scanner at each member's
// value; fn must consume it.
func (s *scanner) object(fn func(key string) error) error {
	if err := s.open('{'); err != nil {
		return err
	}
	defer func() { s.depth-- }()
	c, err := s.peek()
	if err != nil {
		return eofInside(err)
	}
	if c == '}' {
		s.pos++
		return nil
	}
	for {
		key, err := s.key()
		if err != nil {
			return err
		}
		if err := s.expect(':'); err != nil {
			return err
		}
		if err := fn(key); err != nil {
			return err
		}
		if done, err := s.separator('}'); done || err != nil {
			return err
		}
	}
}

// array reads an array, calling fn with the scanner at each element.
func (s *scanner) array(fn func(i int) error) error {
	if err := s.open('['); err != nil {
		return err
	}
	defer func() { s.depth-- }()
	c, err := s.peek()
	if err != nil {
		return eofInside(err)
	}
	if c == ']' {
		s.pos++
		return nil
	}
	for i := 0; ; i++ {
		if err := fn(i); err != nil {
			return err
		}
		if done, err := s.separator(']'); done || err != nil {
			return err
		}
	}
}

func (s *scanner) open(c byte) error {
	if err := s.expect(c); err != nil {
		return err
	}
	s.depth++
	if s.depth > maxDepth {
		return errTooDeep
	}
	return nil
}

// separator consumes the comma between members or elements, or the closing
// byte, which it reports as done.
func (s *scanner) separator(closing byte) (done bool, err error) {
	c, err := s.next()
	switch {
	case err != nil:
		return false, err
	case c == ',':
		return false, nil
	case c == closing:
		return true, nil
	}
	return false, syntaxError{s.offset() - 1}
}

// key reads an object key. One longer than maxKeyBytes as written cannot
// be a known key and comes back as unknownKey.
func (s *scanner) key() (string, error) {
	c, err := s.peek()
	if err != nil {
		return "", eofInside(err)
	}
	if c != '"' {
		return "", syntaxError{s.offset()}
	}
	str, err := s.str(maxKeyBytes)
	if str.over {
		return unknownKey, err
	}
	return str.text, err
}

func eofInside(err error) error {
	if errors.Is(err, errEndOfInput) {
		return errTruncated
	}
	return err
}

// captured consumes one value and returns it exactly as written, without
// the whitespace around it, appended to dst; or errCaptureFull once it
// would exceed limit bytes. The bytes are valid JSON: the scanner checked
// them while it read them.
func (s *scanner) captured(limit int, dst []byte) ([]byte, error) {
	if _, err := s.peek(); err != nil {
		return dst, eofInside(err)
	}
	s.capturing, s.capture, s.capFrom, s.capLimit = true, dst, s.pos, limit
	err := s.skip()
	if err == nil {
		s.capture = append(s.capture, s.buf[s.capFrom:s.pos]...)
		if len(s.capture) > limit {
			err = errCaptureFull
		}
	}
	raw := s.capture
	s.capturing, s.capture = false, nil
	return raw, err
}
