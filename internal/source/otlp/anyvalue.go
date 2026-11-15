package otlp

import (
	"cmp"
	"encoding/base64"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
)

// valueKinds are the fields of AnyValue, the oneof of a value's kinds.
var valueKinds = map[string]bool{
	"stringValue": true, "boolValue": true, "intValue": true, "doubleValue": true,
	"arrayValue": true, "kvlistValue": true, "bytesValue": true,
}

var errTwoKinds = errors.New("an attribute value sets more than one of stringValue, boolValue, intValue, " +
	"doubleValue, arrayValue, kvlistValue and bytesValue")

// value reads the AnyValue at the scanner and appends it to out, following
// the OpenTelemetry specification, "AnyValue representation for non-OTLP
// protocols" (specification/common/README.md): bare when top, as a label
// value is written — a string as it is, a boolean as true or false, an
// integer in decimal, a double as a JSON number or NaN, Infinity and
// -Infinity, bytes as base64, the empty value as nothing — and otherwise as
// a JSON element: strings, bytes and those doubles quoted, the empty value
// as null, arrays and maps as compact JSON with map keys sorted. An object
// with fields but none that is a kind sets w.unknownValue; it renders as
// the empty value.
func (w *walker) value(out []byte, top bool) ([]byte, error) {
	kind := ""
	unknown := false
	err := w.objectOrNull(func(key string) error {
		if !valueKinds[key] {
			unknown = true
			return w.sc.skip()
		}
		if c, err := w.sc.peek(); err == nil && c == 'n' {
			// A kind set to null is unset, as for any field.
			return w.sc.literal("null")
		}
		switch {
		case kind == key:
			return w.dup(key)
		case kind != "":
			return errTwoKinds
		}
		kind = key
		return w.in(key, func() error {
			var err error
			out, err = w.kindValue(key, out, top)
			return err
		})
	})
	if err == nil && kind == "" {
		w.unknownValue = w.unknownValue || unknown
		if !top {
			out = append(out, "null"...)
		}
	}
	return out, err
}

func (w *walker) kindValue(kind string, out []byte, top bool) ([]byte, error) {
	switch kind {
	case "stringValue":
		str, err := w.stringValue()
		if top || err != nil {
			return append(out, str...), err
		}
		return appendJSONString(out, str), nil
	case "boolValue":
		v, err := w.boolValue()
		return strconv.AppendBool(out, v), err
	case "intValue":
		v, err := w.intValue()
		return strconv.AppendInt(out, v, 10), err
	case "doubleValue":
		f, err := w.doubleValue()
		return appendDouble(out, f, top), err
	case "bytesValue":
		b, err := w.bytesValue()
		encoded := base64.StdEncoding.EncodeToString(b)
		if top || err != nil {
			return append(out, encoded...), err
		}
		return appendJSONString(out, encoded), nil
	case "arrayValue":
		return w.arrayValue(out)
	}
	return w.kvlistValue(out)
}

// stringValue reads a string, bounded by the attribute it belongs to.
func (w *walker) stringValue() (string, error) {
	c, err := w.sc.peek()
	switch {
	case err != nil:
		return "", eofInside(err)
	case c != '"':
		return "", w.mismatch(c, "a string")
	}
	str, err := w.sc.str(maxAttributeBytes)
	if str.over {
		return "", w.limitError("a string", maxAttributeBytes)
	}
	return str.text, err
}

func (w *walker) boolValue() (bool, error) {
	c, err := w.sc.peek()
	switch {
	case err != nil:
		return false, eofInside(err)
	case c == 't':
		return true, w.sc.literal("true")
	case c == 'f':
		return false, w.sc.literal("false")
	}
	return false, w.mismatch(c, "true or false")
}

// numberValue reads a number, or a string, as the text the protobuf JSON
// mapping parses: for 64-bit and floating-point fields it accepts both.
func (w *walker) numberValue(want string) (text string, quoted bool, err error) {
	c, err := w.sc.peek()
	switch {
	case err != nil:
		return "", false, eofInside(err)
	case c == '"':
		text, err = w.stringValue()
		return text, true, err
	case c == '-' || isDigit(c):
		text, err = w.sc.numberText()
		return text, false, err
	}
	return "", false, w.mismatch(c, want)
}

// intValue reads an int64 as the protobuf JSON mapping (as Go's protojson
// implements it) accepts one: a JSON number, or a string holding exactly a
// JSON number, whose value is an integer that fits — so 1.0 and 1e2 are
// integers, +5, 1.5 and " 5" are not.
func (w *walker) intValue() (int64, error) {
	text, _, err := w.numberValue("a 64-bit integer")
	if err != nil {
		return 0, err
	}
	n, ok := protoInt(text)
	if !ok {
		return 0, formatError("intValue is not a 64-bit integer, as a JSON number or a string holding one")
	}
	return n, nil
}

// doubleValue reads a double as the protobuf JSON mapping accepts one: a
// JSON number, a string holding exactly a JSON number, or one of the
// strings "NaN", "Infinity" and "-Infinity", spelt so. A number beyond the
// range of a double is not one.
func (w *walker) doubleValue() (float64, error) {
	text, quoted, err := w.numberValue("a double")
	if err != nil {
		return 0, err
	}
	switch {
	case quoted && text == "NaN":
		return math.NaN(), nil
	case quoted && text == "Infinity":
		return math.Inf(1), nil
	case quoted && text == "-Infinity":
		return math.Inf(-1), nil
	}
	if _, _, _, ok := splitNumber(text); ok {
		if f, err := strconv.ParseFloat(text, 64); err == nil {
			return f, nil
		}
	}
	return 0, formatError(`doubleValue is not a double, as a JSON number or a string such as "NaN"`)
}

// bytesValue reads bytes as the protobuf JSON mapping (Go's protojson)
// decodes them: base64, URL-safe when it holds - or _, unpadded when its
// length is not a multiple of four.
func (w *walker) bytesValue() ([]byte, error) {
	c, err := w.sc.peek()
	switch {
	case err != nil:
		return nil, eofInside(err)
	case c != '"':
		return nil, w.mismatch(c, "a base64 string")
	}
	text, err := w.stringValue()
	if err != nil {
		return nil, err
	}
	enc := base64.StdEncoding
	if strings.ContainsAny(text, "-_") {
		enc = base64.URLEncoding
	}
	if len(text)%4 != 0 {
		enc = enc.WithPadding(base64.NoPadding)
	}
	b, err := enc.DecodeString(text)
	if err != nil {
		return nil, formatError("bytesValue is not a base64 string")
	}
	return b, nil
}

// arrayValue reads {"values": [AnyValue...]} as a JSON array.
func (w *walker) arrayValue(out []byte) ([]byte, error) {
	out = append(out, '[')
	var seen bool
	err := w.objectOrNull(func(key string) error {
		if key != "values" {
			return w.sc.skip()
		}
		if err := w.once(&seen, key); err != nil {
			return err
		}
		return w.in(key, func() error {
			return w.arrayOf(func() error {
				if out[len(out)-1] != '[' {
					out = append(out, ',')
				}
				var err error
				out, err = w.value(out, false)
				return err
			})
		})
	})
	return append(out, ']'), err
}

// pair is one entry of a map value.
type pair struct{ key, value string }

// kvlistValue reads {"values": [{"key": …, "value": …}...]} as a JSON
// object, keys sorted. Keys must be unique; where one is repeated, the
// first counts, as it does for attributes.
func (w *walker) kvlistValue(out []byte) ([]byte, error) {
	var pairs []pair
	var seen bool
	err := w.objectOrNull(func(key string) error {
		if key != "values" {
			return w.sc.skip()
		}
		if err := w.once(&seen, key); err != nil {
			return err
		}
		return w.in(key, func() error {
			return w.arrayOf(func() error {
				p, err := w.entry()
				pairs = append(pairs, p)
				return err
			})
		})
	})
	slices.SortStableFunc(pairs, func(a, b pair) int { return cmp.Compare(a.key, b.key) })
	out = append(out, '{')
	for i, p := range pairs {
		if i > 0 && p.key == pairs[i-1].key {
			continue
		}
		if out[len(out)-1] != '{' {
			out = append(out, ',')
		}
		out = append(appendJSONString(out, p.key), ':')
		out = append(out, p.value...)
	}
	return append(out, '}'), err
}

// entry reads one entry of a map value, its key and value in either order.
func (w *walker) entry() (pair, error) {
	var p pair
	var seenKey, seenValue bool
	err := w.objectOrNull(func(key string) error {
		switch key {
		case "key":
			if err := w.once(&seenKey, key); err != nil {
				return err
			}
			return w.in(key, func() error {
				if c, err := w.sc.peek(); err == nil && c == 'n' {
					// Null is the unset key, the empty one, as for an
					// attribute; a map, unlike a label, may have it.
					return w.sc.literal("null")
				}
				var err error
				p.key, err = w.stringValue()
				return err
			})
		case "value":
			if err := w.once(&seenValue, key); err != nil {
				return err
			}
			return w.in(key, func() error {
				v, err := w.value(nil, false)
				p.value = string(v)
				return err
			})
		}
		return w.sc.skip()
	})
	if err == nil && !seenValue {
		p.value = "null"
	}
	return p, err
}

// appendDouble writes a double, bare or as a JSON element.
func appendDouble(out []byte, f float64, top bool) []byte {
	special := ""
	switch {
	case math.IsNaN(f):
		special = "NaN"
	case math.IsInf(f, 1):
		special = "Infinity"
	case math.IsInf(f, -1):
		special = "-Infinity"
	default:
		return append(out, formatDouble(f)...)
	}
	if top {
		return append(out, special...)
	}
	return appendJSONString(out, special)
}

// formatDouble writes a finite double as encoding/json does: the shortest
// form that reads back as the same value, without an exponent from 1e-6 up
// to 1e21.
func formatDouble(f float64) string {
	format := byte('f')
	if abs := math.Abs(f); abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		format = 'e'
	}
	s := strconv.FormatFloat(f, format, -1, 64)
	// e-07 becomes e-7, as in encoding/json.
	if n := len(s); format == 'e' && n >= 4 && s[n-4] == 'e' && s[n-3] == '-' && s[n-2] == '0' {
		s = s[:n-2] + s[n-1:]
	}
	return s
}

// formatError is a value OTLP JSON does not allow. Its message never quotes
// the input.
type formatError string

func (e formatError) Error() string { return string(e) }
