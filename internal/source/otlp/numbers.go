package otlp

import (
	"strconv"
	"strings"
)

// maxExponent bounds the exponent of a number read as an integer. Any
// larger one makes a non-zero integer overflow or a fraction, and a zero
// stays zero, so the bound changes no answer.
const maxExponent = 1 << 20

// splitNumber checks that text is exactly a JSON number,
// -?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?, and returns its sign, its
// digits and the power of ten they are multiplied by.
func splitNumber(text string) (neg bool, digits string, exp int, ok bool) {
	i := 0
	if i < len(text) && text[i] == '-' {
		neg = true
		i++
	}
	start := i
	if i < len(text) && text[i] == '0' {
		i++
	} else {
		i = skipDigits(text, i)
	}
	if i == start {
		return false, "", 0, false
	}
	whole, fraction := text[start:i], ""
	if i < len(text) && text[i] == '.' {
		j := skipDigits(text, i+1)
		if j == i+1 {
			return false, "", 0, false
		}
		fraction, i = text[i+1:j], j
	}
	if i < len(text) && (text[i] == 'e' || text[i] == 'E') {
		var expOK bool
		if exp, i, expOK = exponent(text, i+1); !expOK {
			return false, "", 0, false
		}
	}
	if i != len(text) {
		return false, "", 0, false
	}
	return neg, whole + fraction, exp - len(fraction), true
}

// exponent reads [+-]?[0-9]+ from text at i, saturating at maxExponent.
func exponent(text string, i int) (exp, end int, ok bool) {
	sign := 1
	if i < len(text) && (text[i] == '+' || text[i] == '-') {
		if text[i] == '-' {
			sign = -1
		}
		i++
	}
	end = skipDigits(text, i)
	if end == i {
		return 0, 0, false
	}
	for _, c := range text[i:end] {
		if exp = exp*10 + int(c-'0'); exp > maxExponent {
			exp = maxExponent
		}
	}
	return sign * exp, end, true
}

func skipDigits(text string, i int) int {
	for i < len(text) && isDigit(text[i]) {
		i++
	}
	return i
}

// protoInt reads text as an int64 the way the protobuf JSON mapping does
// (Go's protojson): a JSON number whose value is an integer, in exponent
// form or with a zero fraction too, that fits in 64 bits.
func protoInt(text string) (int64, bool) {
	neg, digits, exp, ok := splitNumber(text)
	if !ok {
		return 0, false
	}
	digits = strings.TrimLeft(digits, "0")
	switch {
	case digits == "":
		return 0, true
	case exp < 0:
		// The digits a negative exponent moves past the point must be zeros.
		cut := len(digits) + exp
		if cut <= 0 || strings.Trim(digits[cut:], "0") != "" {
			return 0, false
		}
		digits = digits[:cut]
	case exp > 0:
		if len(digits)+exp > 19 {
			return 0, false
		}
		digits += strings.Repeat("0", exp)
	}
	if neg {
		digits = "-" + digits
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	return n, err == nil
}
