package otlp

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// valueString renders an attribute value as a label value, following the
// OpenTelemetry specification, "AnyValue representation for non-OTLP
// protocols" (specification/common/README.md): a string as it is, a boolean
// as true or false, an integer in decimal, a double as a JSON number or
// NaN, Infinity and -Infinity, bytes as base64, the empty value as the empty
// string, and arrays and maps as compact JSON. Map keys are sorted, as
// attribute collections are equal whatever their order.
func valueString(v *anyValue) (string, error) {
	tree, err := jsonValue(v)
	if err != nil {
		return "", err
	}
	// Outside arrays and maps a value is written bare: a string, bytes or a
	// special double without quotes, the empty value as nothing.
	switch t := tree.(type) {
	case nil:
		return "", nil
	case string:
		return t, nil
	case bool:
		return strconv.FormatBool(t), nil
	case json.Number:
		return t.String(), nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(tree); err != nil {
		return "", formatError("an attribute value cannot be written as JSON")
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

// jsonValue is v as an element of an array or a map in the non-OTLP
// representation, in the form encoding/json writes it.
func jsonValue(v *anyValue) (any, error) {
	if err := v.check(); err != nil {
		return nil, err
	}
	switch {
	case v.StringValue != nil:
		return *v.StringValue, nil
	case v.BoolValue != nil:
		return *v.BoolValue, nil
	case v.IntValue != nil:
		return json.Number(strconv.FormatInt(int64(*v.IntValue), 10)), nil
	case v.DoubleValue != nil:
		return double(float64(*v.DoubleValue)), nil
	case v.BytesValue != nil:
		return base64.StdEncoding.EncodeToString(*v.BytesValue), nil
	case v.ArrayValue != nil:
		return jsonArray(v.ArrayValue.Values)
	case v.KvlistValue != nil:
		return jsonMap(v.KvlistValue.Values)
	}
	return nil, nil
}

func jsonArray(elems []anyValue) ([]any, error) {
	out := make([]any, 0, len(elems))
	for i := range elems {
		elem, err := jsonValue(&elems[i])
		if err != nil {
			return nil, err
		}
		out = append(out, elem)
	}
	return out, nil
}

func jsonMap(kvs []keyValue) (map[string]any, error) {
	out := make(map[string]any, len(kvs))
	for i := range kvs {
		elem, err := jsonValue(&kvs[i].Value)
		if err != nil {
			return nil, err
		}
		// Keys must be unique; where they are not, the first counts, as it
		// does for attributes.
		if _, dup := out[kvs[i].Key]; !dup {
			out[kvs[i].Key] = elem
		}
	}
	return out, nil
}

// check refuses a oneof with more than one field set.
func (v *anyValue) check() error {
	set := 0
	for _, isSet := range [...]bool{
		v.StringValue != nil, v.BoolValue != nil, v.IntValue != nil, v.DoubleValue != nil,
		v.ArrayValue != nil, v.KvlistValue != nil, v.BytesValue != nil,
	} {
		if isSet {
			set++
		}
	}
	if set > 1 {
		return formatError("an attribute value sets more than one of stringValue, boolValue, intValue, " +
			"doubleValue, arrayValue, kvlistValue and bytesValue")
	}
	return nil
}

// double is a JSON number, or one of the strings the specification gives
// NaN and the infinities.
func double(f float64) any {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	}
	return json.Number(formatDouble(f))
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
