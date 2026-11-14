package otlp

import (
	"encoding/json"
	"strings"
	"testing"
)

// render decodes one AnyValue as it appears in a file and renders it.
func render(in string) (string, error) {
	var v anyValue
	if err := json.Unmarshal([]byte(in), &v); err != nil {
		return "", err
	}
	return valueString(&v)
}

func TestValueString_FollowsTheNonOTLPRepresentation(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"string as it is", `{"stringValue":"a \"b\" <c>"}`, `a "b" <c>`},
		{"true", `{"boolValue":true}`, "true"},
		{"false", `{"boolValue":false}`, "false"},
		{"int64 as a string", `{"intValue":"-42"}`, "-42"},
		{"int64 as a number", `{"intValue":42}`, "42"},
		{"largest int64", `{"intValue":"9223372036854775807"}`, "9223372036854775807"},
		{"smallest int64", `{"intValue":-9223372036854775808}`, "-9223372036854775808"},
		{"double", `{"doubleValue":1.5}`, "1.5"},
		{"integral double", `{"doubleValue":100000000}`, "100000000"},
		{"large double", `{"doubleValue":1e21}`, "1e+21"},
		{"small double", `{"doubleValue":0.0000001}`, "1e-7"},
		{"double as a string", `{"doubleValue":"2.5"}`, "2.5"},
		{"NaN", `{"doubleValue":"NaN"}`, "NaN"},
		{"infinity", `{"doubleValue":"Infinity"}`, "Infinity"},
		{"negative infinity", `{"doubleValue":"-Infinity"}`, "-Infinity"},
		{"bytes as base64", `{"bytesValue":"aGVsbG8gd29ybGQ="}`, "aGVsbG8gd29ybGQ="},
		// ProtoJSON also accepts URL-safe and unpadded base64; the label is
		// written in the standard form either way.
		{"bytes unpadded", `{"bytesValue":"aGVsbG8gd29ybGQ"}`, "aGVsbG8gd29ybGQ="},
		{"bytes URL-safe", `{"bytesValue":"-_8="}`, "+/8="},
		{"bytes URL-safe unpadded", `{"bytesValue":"-_8"}`, "+/8="},
		{"empty value", `{}`, ""},
		{"null field is an empty value", `{"stringValue":null}`, ""},
		{"empty string", `{"stringValue":""}`, ""},
		{"empty array", `{"arrayValue":{}}`, "[]"},
		{"empty map", `{"kvlistValue":{"values":[]}}`, "{}"},
		{
			"array elements are JSON values",
			`{"arrayValue":{"values":[{"intValue":"1"},{"stringValue":"a"},{"boolValue":true},` +
				`{"doubleValue":"-Infinity"},{"doubleValue":0.5},{},{"bytesValue":"aGk="},` +
				`{"kvlistValue":{"values":[{"key":"nested","value":{"stringValue":"<x>"}}]}}]}}`,
			`[1,"a",true,"-Infinity",0.5,null,"aGk=",{"nested":"<x>"}]`,
		},
		{
			"map keys sorted, values as array elements",
			`{"kvlistValue":{"values":[{"key":"b","value":{"intValue":"2"}},{"key":"a","value":{"arrayValue":{"values":[{"intValue":3},{}]}}}]}}`,
			`{"a":[3,null],"b":2}`,
		},
		{
			"first of a repeated map key wins",
			`{"kvlistValue":{"values":[{"key":"a","value":{"intValue":"1"}},{"key":"a","value":{"intValue":"2"}}]}}`,
			`{"a":1}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := render(tt.in)

			if err != nil {
				t.Fatalf("render(%s): %v", tt.in, err)
			}
			if got != tt.want {
				t.Errorf("render(%s) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestValueString_RejectsMalformedValues(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"int with a fraction", `{"intValue":"1.5"}`, "intValue"},
		{"int that is a word", `{"intValue":"SECRET"}`, "intValue"},
		{"int beyond int64", `{"intValue":"99999999999999999999"}`, "intValue"},
		{"int as a boolean", `{"intValue":true}`, "intValue"},
		{"double that is a word", `{"doubleValue":"SECRET"}`, "doubleValue"},
		{"double as a boolean", `{"doubleValue":false}`, "doubleValue"},
		{"double beyond float64", `{"doubleValue":1e999}`, "doubleValue"},
		{"bytes that are not base64", `{"bytesValue":"SECRET!"}`, "bytesValue"},
		{"bytes as a number", `{"bytesValue":1}`, "bytesValue"},
		{"two fields of the oneof", `{"stringValue":"a","intValue":"1"}`, "more than one"},
		{"two fields in an array element", `{"arrayValue":{"values":[{"boolValue":true,"doubleValue":1}]}}`, "more than one"},
		{"malformed value in a map", `{"kvlistValue":{"values":[{"key":"k","value":{"intValue":"x"}}]}}`, "intValue"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := render(tt.in)

			if err == nil {
				t.Fatalf("render(%s) succeeded", tt.in)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q lacks %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "SECRET") {
				t.Errorf("error %q repeats the input", err)
			}
		})
	}
}

func TestFormatDouble_MatchesEncodingJSON(t *testing.T) {
	for _, f := range []float64{0, -0.5, 1, 3.14159, 1.23e10, 1e20, 1e21, 1e-6, 1e-7, 123456789.125, -2.5e-300} {
		want, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}

		if got := formatDouble(f); got != string(want) {
			t.Errorf("formatDouble(%v) = %q, want %q", f, got, want)
		}
	}
}
