package output

import "testing"

func TestYAMLNeedsDoubleQuotes(t *testing.T) {
	tests := []struct {
		s    string
		want bool
	}{
		{"http_requests_total", false}, {"日本語", false}, {"a: b", false}, {"", false},
		{"a\nb", true}, {"a\rb", true}, {"\u2028", true}, {"\u0085", true}, {"bidi\u202e", true}, {"\x00", true},
		{"##[add-mask]x", true}, {"a ##[error]b", true}, {"#[x", false},
	}
	for _, tt := range tests {
		if got := YAMLNeedsDoubleQuotes(tt.s); got != tt.want {
			t.Errorf("YAMLNeedsDoubleQuotes(%q) = %v, want %v", tt.s, got, tt.want)
		}
	}
}

func TestEscapeYAML(t *testing.T) {
	tests := []struct{ doc, want string }{
		{"a: b\n# c\n", "a: b\n# c\n"},
		{"a: \"##[add-mask]x\"\n", "a: \"\\x23#[add-mask]x\"\n"},
		{"# ##[group] in a comment\n", "# \\x23#[group] in a comment\n"},
		{"a: \"x\u202ey\u200b\"\n", "a: \"x\\u202Ey\\u200B\"\n"},
		{"a: \"\U000E0001\"\n", "a: \"\\U000E0001\"\n"},
	}
	for _, tt := range tests {
		if got := string(EscapeYAML([]byte(tt.doc))); got != tt.want {
			t.Errorf("EscapeYAML(%q) = %q, want %q", tt.doc, got, tt.want)
		}
	}
}
