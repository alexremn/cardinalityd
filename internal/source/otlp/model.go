package otlp

import (
	"encoding/base64"
	"encoding/json"
	"strconv"
)

// document is one MetricsData or ExportMetricsServiceRequest (the two share
// their JSON form) reduced to what identifies a series. encoding/json skips
// every other field, as OTLP JSON requires of a receiver: values,
// timestamps, exemplars, units and descriptions are never read.
type document struct {
	ResourceMetrics []resourceMetrics `json:"resourceMetrics"`
	// Keys that only explain a document without metrics: the protobuf
	// field name, which OTLP JSON does not use, and the other signals.
	SnakeCase        present `json:"resource_metrics"`
	ResourceSpans    present `json:"resourceSpans"`
	ResourceLogs     present `json:"resourceLogs"`
	ResourceProfiles present `json:"resourceProfiles"`
}

// present records that a key has a value other than null, without decoding
// or keeping the value.
type present bool

func (p *present) UnmarshalJSON(b []byte) error {
	*p = string(b) != "null"
	return nil
}

type resourceMetrics struct {
	Resource     resource       `json:"resource"`
	ScopeMetrics []scopeMetrics `json:"scopeMetrics"`
}

type resource struct {
	Attributes []keyValue `json:"attributes"`
}

type scopeMetrics struct {
	Scope   scope    `json:"scope"`
	Metrics []metric `json:"metrics"`
}

type scope struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// metric holds the oneof of the five data kinds as pointers, so that a kind
// that is present but empty differs from one that is absent.
type metric struct {
	Name                 string  `json:"name"`
	Gauge                *points `json:"gauge"`
	Sum                  *sum    `json:"sum"`
	Histogram            *points `json:"histogram"`
	ExponentialHistogram *points `json:"exponentialHistogram"`
	Summary              *points `json:"summary"`
}

type points struct {
	DataPoints []dataPoint `json:"dataPoints"`
}

type sum struct {
	points
	IsMonotonic bool `json:"isMonotonic"`
}

type dataPoint struct {
	Attributes []keyValue `json:"attributes"`
}

type keyValue struct {
	Key   string   `json:"key"`
	Value anyValue `json:"value"`
}

// anyValue is the oneof AnyValue. A field that is absent or null is unset;
// no field set is the empty value.
type anyValue struct {
	StringValue *string      `json:"stringValue"`
	BoolValue   *bool        `json:"boolValue"`
	IntValue    *intValue    `json:"intValue"`
	DoubleValue *doubleValue `json:"doubleValue"`
	ArrayValue  *values      `json:"arrayValue"`
	KvlistValue *keyValues   `json:"kvlistValue"`
	BytesValue  *bytesValue  `json:"bytesValue"`
}

type values struct {
	Values []anyValue `json:"values"`
}

type keyValues struct {
	Values []keyValue `json:"values"`
}

// formatError is a value the OTLP JSON encoding does not allow. Its message
// never quotes the input.
type formatError string

func (e formatError) Error() string { return string(e) }

// intValue is an int64 as the ProtoJSON mapping writes it: a decimal
// string, though a number is accepted too.
type intValue int64

func (v *intValue) UnmarshalJSON(b []byte) error {
	n, err := strconv.ParseInt(unquoted(b), 10, 64)
	if err != nil {
		return formatError("intValue is not a 64-bit integer, as a JSON number or a decimal string")
	}
	*v = intValue(n)
	return nil
}

// doubleValue is a double as ProtoJSON writes it: a number, or a string for
// "NaN", "Infinity" and "-Infinity" (any number as a string is accepted).
type doubleValue float64

func (v *doubleValue) UnmarshalJSON(b []byte) error {
	f, err := strconv.ParseFloat(unquoted(b), 64)
	if err != nil {
		return formatError("doubleValue is not a double, as a JSON number or a string such as \"NaN\"")
	}
	*v = doubleValue(f)
	return nil
}

// bytesValue is bytes as ProtoJSON writes them: a base64 string, standard
// or URL-safe, with or without padding.
type bytesValue []byte

var base64Encodings = [...]*base64.Encoding{
	base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.RawURLEncoding,
}

func (v *bytesValue) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		for _, enc := range base64Encodings {
			if decoded, err := enc.DecodeString(s); err == nil {
				*v = decoded
				return nil
			}
		}
	}
	return formatError("bytesValue is not a base64 string")
}

// unquoted returns the text of a JSON string, or the JSON as it is. A value
// that is neither a string nor a number then fails to parse as one.
func unquoted(b []byte) string {
	var s string
	if len(b) > 0 && b[0] == '"' && json.Unmarshal(b, &s) == nil {
		return s
	}
	return string(b)
}
