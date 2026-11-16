package output

import (
	"strings"
	"testing"
)

// hostileText is what metric and label names in a pull request can hold.
//
// The tests read a table cell as GitHub does: it removes the one backslash
// directly before each pipe, whatever precedes it, and does not split the
// cell there; then the code span is literal. That model was checked on
// 2026-11-16 by rendering cells through GitHub's own Markdown API (POST
// /markdown, mode gfm): the three "GitHub-checked" names below, written
// exactly as MarkdownCell writes them (see TestMarkdownCode_Examples),
// rendered as one <code> each holding exactly the name, with no link and no
// mention.
var hostileText = map[string]string{
	"GitHub-checked: escaped pipe, link, mention": `x\|[click](http://example.com) @ghost-user-zz`,
	"GitHub-checked: backslashes before a pipe":   `q\\\|[l2](http://example.com)`,
	"GitHub-checked: backtick and pipe":           "tick`|[l](http://example.com)",
	"plain":                                       "http_requests_total",
	"leading backtick":                            "`x",
	"trailing backtick":                           "x`",
	"backtick run":                                "a``b```c",
	"only backticks":                              "```",
	"pipe":                                        "a|b",
	"pipes and escapes":                           `a\|b||`,
	"mention":                                     "@user",
	"html":                                        "<img src=x onerror=y>",
	"link":                                        "[a](http://x)",
	"image":                                       "![a](b)",
	"line break":                                  "a\nb\r\nc",
	"bidi override":                               "abc\u202etxt",
	"leading space":                               " a",
	"trailing space":                              "a ",
	"only spaces":                                 "   ",
	"backtick and space":                          "` `",
	"long name":                                   strings.Repeat("ab`|", 500),
}

// codeSpanContent reverses MarkdownCode as a CommonMark parser reads a code
// span: the delimiters go, and one space on each side when both are there
// and the content is not all spaces.
func codeSpanContent(t *testing.T, span string) (content, fence string) {
	t.Helper()
	n := len(span) - len(strings.TrimLeft(span, "`"))
	if n == 0 || !strings.HasSuffix(span, span[:n]) || len(span) < 2*n {
		t.Fatalf("%q is not delimited by a backtick run", span)
	}
	fence, content = span[:n], span[n:len(span)-n]
	if strings.HasPrefix(content, " ") && strings.HasSuffix(content, " ") && strings.Trim(content, " ") != "" {
		content = content[1 : len(content)-1]
	}
	return content, fence
}

func TestMarkdownCode_HostileTextStaysLiteral(t *testing.T) {
	for name, in := range hostileText {
		t.Run(name, func(t *testing.T) {
			// Act
			got := MarkdownCode(in)

			// Assert
			if strings.ContainsAny(got, "\n\r") {
				t.Fatalf("raw line break in %q", got)
			}
			content, fence := codeSpanContent(t, got)
			if strings.Contains(content, fence) {
				t.Errorf("the delimiter %q occurs inside %q", fence, got)
			}
			if want := Sanitize(in); content != want {
				t.Errorf("code span reads as %q, want %q", content, want)
			}
		})
	}
}

func TestMarkdownCell_EscapesEveryPipe(t *testing.T) {
	for name, in := range hostileText {
		t.Run(name, func(t *testing.T) {
			// Act
			got := MarkdownCell(in)

			// Assert
			if strings.ContainsAny(got, "\n\r") {
				t.Fatalf("raw line break in %q", got)
			}
			if strings.Contains(strings.ReplaceAll(got, `\|`, ""), "|") {
				t.Errorf("unescaped pipe in %q", got)
			}
			// GitHub removes the backslash of \| before it reads the span.
			content, fence := codeSpanContent(t, strings.ReplaceAll(got, `\|`, "|"))
			if strings.Contains(content, fence) {
				t.Errorf("the delimiter %q occurs inside %q", fence, got)
			}
			if want := Sanitize(in); content != want {
				t.Errorf("cell reads as %q, want %q", content, want)
			}
		})
	}
}

func TestMarkdownCode_Examples(t *testing.T) {
	tests := []struct{ in, code, cell string }{
		{"", "(empty)", "(empty)"},
		{"up", "`up`", "`up`"},
		{"a`b", "``a`b``", "``a`b``"},
		{"`a", "`` `a ``", "`` `a ``"},
		{"a|b", "`a|b`", "`a\\|b`"},
		{"a\nb", "`a" + fffd + "b`", "`a" + fffd + "b`"},
		{"   ", "`   `", "`   `"},
		// Written exactly as the cells checked against GitHub's renderer.
		{`x\|[click](http://example.com) @ghost-user-zz`,
			"`x\\|[click](http://example.com) @ghost-user-zz`", "`x\\\\|[click](http://example.com) @ghost-user-zz`"},
		{`q\\\|[l2](http://example.com)`, "`q\\\\\\|[l2](http://example.com)`", "`q\\\\\\\\|[l2](http://example.com)`"},
		{"tick`|[l](http://example.com)", "``tick`|[l](http://example.com)``", "``tick`\\|[l](http://example.com)``"},
	}
	for _, tt := range tests {
		if got := MarkdownCode(tt.in); got != tt.code {
			t.Errorf("MarkdownCode(%q) = %q, want %q", tt.in, got, tt.code)
		}
		if got := MarkdownCell(tt.in); got != tt.cell {
			t.Errorf("MarkdownCell(%q) = %q, want %q", tt.in, got, tt.cell)
		}
	}
}

func FuzzMarkdownCell(f *testing.F) {
	for _, s := range hostileText {
		f.Add(s)
	}
	f.Add("\xff`| ")
	f.Fuzz(func(t *testing.T, s string) {
		got := MarkdownCell(s)
		if strings.ContainsAny(got, "\n\r") {
			t.Fatalf("raw line break in %q", got)
		}
		if strings.Contains(strings.ReplaceAll(got, `\|`, ""), "|") {
			t.Fatalf("unescaped pipe in %q", got)
		}
		if s == "" {
			if got != markdownEmpty {
				t.Fatalf("empty text gave %q", got)
			}
			return
		}
		content, fence := codeSpanContent(t, strings.ReplaceAll(got, `\|`, "|"))
		if strings.Contains(content, fence) || content != Sanitize(s) {
			t.Fatalf("MarkdownCell(%q) = %q reads as %q", s, got, content)
		}
	})
}
