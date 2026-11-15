package otlp

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

// sized pads the middle of a JSON text with x so that it is exactly n bytes.
func sized(pre, post string, n int) string {
	return pre + strings.Repeat("x", n-len(pre)-len(post)) + post
}

// attrOf is one attribute of exactly n bytes as written.
func attrOf(key string, n int) string {
	return sized(`{"key":"`+key+`","value":{"stringValue":"`, `"}}`, n)
}

// listOf is an attribute list of exactly n bytes as written, of attributes
// at the attribute limit and one that makes up the rest.
func listOf(n int) []string {
	full := (n - 2) / (maxAttributeBytes + 1)
	attrs := make([]string, 0, full+1)
	for i := range full {
		attrs = append(attrs, attrOf("k"+strconv.Itoa(i), maxAttributeBytes))
	}
	// Brackets, and one comma per attribute after the first.
	return append(attrs, attrOf("last", n-2-full*(maxAttributeBytes+1)))
}

// heldGauge is a gauge of exactly n bytes, written before its metric's name.
func heldGauge(n int, space string) string {
	return doc(nil, noScope, `{"gauge":`+space+sized(`{"pad":"`, `","dataPoints":[{}]}`, n)+space+`,"name":"m"}`)
}

func points(n int) []string {
	attrs := make([]string, 0, n)
	for i := range n {
		attrs = append(attrs, attr("a"+strconv.Itoa(i), str("v")))
	}
	return attrs
}

func TestStream_EveryLimitIsBytesAsWritten(t *testing.T) {
	scopeName := func(n int) string { return sized(`{"name":"`, `"}`, n+len(`{"name":`)+1) }
	tests := []struct {
		name string
		in   string
		want string // "" for accepted
	}{
		{"one attribute at the limit", doc(nil, noScope, metricOf("m", "gauge", point(attrOf("k", maxAttributeBytes)))), ""},
		{"one attribute one byte over", doc(nil, noScope, metricOf("m", "gauge", point(attrOf("k", maxAttributeBytes+1)))), "256 KiB"},
		{"one attribute at the limit, spaced", doc(nil, noScope, metricOf("m", "gauge",
			`{"attributes":[ `+attrOf("k", maxAttributeBytes)+"\n]}")), ""},
		{"an attribute list at the limit", doc(listOf(maxAttributeListBytes), noScope, metricOf("m", "gauge", point())), ""},
		{"an attribute list one byte over", doc(listOf(maxAttributeListBytes+1), noScope, metricOf("m", "gauge", point())), "1 MiB"},
		{"an attribute list at the limit, spaced", doc(nil, noScope, metricOf("m", "gauge",
			`{"attributes": `+"\n["+strings.Join(listOf(maxAttributeListBytes), ",")+"] }")), ""},
		{"a held value at the limit", heldGauge(maxReorderBytes, ""), ""},
		{"a held value at the limit, spaced", heldGauge(maxReorderBytes, " \n "), ""},
		{"a held value one byte over", heldGauge(maxReorderBytes+1, ""), "must come before gauge"},
		{"a scope name at the limit", doc(nil, scopeName(maxAttributeBytes), metricOf("m", "gauge", point())), ""},
		{"a scope name one byte over", doc(nil, scopeName(maxAttributeBytes+1), metricOf("m", "gauge", point())), "scope.name"},
		{"the most resource attributes", doc(points(maxResourceAttributes), noScope, metricOf("m", "gauge", point())), ""},
		{"one resource attribute more", doc(points(maxResourceAttributes+1), noScope, metricOf("m", "gauge", point())),
			"resource.attributes: more than 512 attributes"},
		{"the most data point attributes", doc(nil, noScope, metricOf("m", "gauge", point(points(maxPointAttributes)...))), ""},
		{"one data point attribute more", doc(nil, noScope, metricOf("m", "gauge", point(points(maxPointAttributes+1)...))),
			"dataPoints.0.attributes: more than 256 attributes"},
		{"one empty attribute more", doc(nil, noScope, metricOf("m", "gauge", point(slices.Repeat([]string{"{}"}, maxPointAttributes+1)...))),
			"dataPoints.0.attributes: more than 256 attributes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := stream(t, tt.in)

			switch {
			case tt.want == "" && err != nil:
				t.Errorf("error = %v", err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Errorf("error = %v, want %q", err, tt.want)
			}
		})
	}
}
