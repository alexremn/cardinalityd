package otlp

import (
	"fmt"
	"strconv"
	"strings"
)

// segment is one step of the path to a field: a key, or an array index.
type segment struct {
	key   string
	index int // -1 for a key
}

func (w *walker) push(key string) { w.path = append(w.path, segment{key: key, index: -1}) }
func (w *walker) pop()            { w.path = w.path[:len(w.path)-1] }

// in runs read with key added to the path.
func (w *walker) in(key string, read func() error) error {
	w.push(key)
	defer w.pop()
	return read()
}

// field names the current path as OTLP JSON spells it, such as
// resourceMetrics.0.resource.attributes; "" at the top.
func (w *walker) field() string {
	var b strings.Builder
	for i, s := range w.path {
		if i > 0 {
			b.WriteByte('.')
		}
		if s.index >= 0 {
			b.WriteString(strconv.Itoa(s.index))
		} else {
			b.WriteString(s.key)
		}
	}
	return b.String()
}

// fieldOf names a field of the current path; "" names the path itself.
func (w *walker) fieldOf(key string) string {
	if key == "" {
		return w.field()
	}
	if f := w.field(); f != "" {
		return f + "." + key
	}
	return key
}

// arrayOf reads an array, or null as an empty one, calling read with each
// element's index added to the path.
func (w *walker) arrayOf(read func() error) error {
	c, err := w.sc.peek()
	switch {
	case err != nil:
		return eofInside(err)
	case c == 'n':
		return w.sc.literal("null")
	case c != '[':
		return w.mismatch(c, "an array")
	}
	return w.sc.array(func(i int) error {
		w.path = append(w.path, segment{index: i})
		defer w.pop()
		return read()
	})
}

// objectOrNull reads an object, or null as an empty one.
func (w *walker) objectOrNull(member func(key string) error) error {
	c, err := w.sc.peek()
	switch {
	case err != nil:
		return eofInside(err)
	case c == 'n':
		return w.sc.literal("null")
	case c != '{':
		return w.mismatch(c, "an object")
	}
	return w.sc.object(member)
}

// inValueString reads the string of field key, or null as "", within
// maxAttributeBytes as written, quotes included: a label value, such as a
// scope's name.
func (w *walker) inValueString(key string) (str string, err error) {
	err = w.in(key, func() error {
		c, err := w.sc.peek()
		switch {
		case err != nil:
			return eofInside(err)
		case c == 'n':
			return w.sc.literal("null")
		case c != '"':
			return w.mismatch(c, "a string")
		}
		s, err := w.sc.str(maxAttributeBytes - 2)
		if s.over {
			return w.limitError("a string", maxAttributeBytes)
		}
		str = s.text
		return err
	})
	return str, err
}

// inBool reads the boolean of field key, or null as false.
func (w *walker) inBool(key string) (value bool, err error) {
	err = w.in(key, func() error {
		c, err := w.sc.peek()
		switch {
		case err != nil:
			return eofInside(err)
		case c == 't':
			value = true
			return w.sc.literal("true")
		case c == 'f':
			return w.sc.literal("false")
		case c == 'n':
			return w.sc.literal("null")
		}
		return w.mismatch(c, "true or false")
	})
	return value, err
}

// skipPresent skips a value and reports whether it was anything but null.
func (w *walker) skipPresent() (bool, error) {
	if c, err := w.sc.peek(); err == nil && c == 'n' {
		return false, w.sc.literal("null")
	}
	return true, w.sc.skip()
}

// once fails on the second occurrence of a field the walker reads.
func (w *walker) once(seen *bool, key string) error {
	if *seen {
		return fmt.Errorf("field %s appears twice", w.fieldOf(key))
	}
	*seen = true
	return nil
}

// dup is the error for a field that appears twice.
func (w *walker) dup(key string) error {
	seen := true
	return w.once(&seen, key)
}

// typeError is a field whose JSON type is not the one OTLP JSON has there.
type typeError struct{ field, want, found string }

func (e typeError) Error() string {
	if e.field == "" {
		return fmt.Sprintf("the document: expected %s, found %s", e.want, e.found)
	}
	return fmt.Sprintf("field %s: expected %s, found %s", e.field, e.want, e.found)
}

// mismatch reports the value starting with c where want belongs, or a
// syntax error when c starts no JSON value at all.
func (w *walker) mismatch(c byte, want string) error {
	var found string
	switch {
	case c == '{':
		found = "an object"
	case c == '[':
		found = "an array"
	case c == '"':
		found = "a string"
	case c == 't', c == 'f':
		found = "a boolean"
	case c == 'n':
		found = "null"
	case c == '-' || isDigit(c):
		found = "a number"
	default:
		return syntaxError{w.sc.offset()}
	}
	return typeError{field: w.field(), want: want, found: found}
}

func (w *walker) limitError(what string, limit int) error {
	return fmt.Errorf("field %s: %s larger than %s, the most that is read", w.field(), what, size(limit))
}

func (w *walker) orderError(first, then string) error {
	return fmt.Errorf("field %s must come before %s: what comes before it exceeds %s, the most that is held "+
		"until it arrives (a missing %s counts as one that comes last)", w.fieldOf(first), then, size(maxReorderBytes), first)
}

func size(n int) string {
	if n >= 1<<20 && n%(1<<20) == 0 {
		return fmt.Sprintf("%d MiB", n>>20)
	}
	return fmt.Sprintf("%d KiB", n>>10)
}
