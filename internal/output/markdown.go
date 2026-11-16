package output

import "strings"

// markdownEmpty stands for empty text, which a code span cannot show.
const markdownEmpty = "(empty)"

// MarkdownCode renders untrusted text as a Markdown code span: nothing in it
// is interpreted as markup, a mention or a link.
func MarkdownCode(s string) string {
	s = Sanitize(s) // also removes the line breaks that would end the span
	if s == "" {
		return markdownEmpty
	}
	fence := strings.Repeat("`", longestBacktickRun(s)+1)
	// CommonMark strips one space from each end of a span that has one on
	// both ends, so a pad keeps a backtick from joining the fence and an
	// edge space from being lost. A span of spaces only is never stripped.
	if strings.Trim(s, " ") != "" && (strings.HasPrefix(s, "`") || strings.HasSuffix(s, "`") ||
		strings.HasPrefix(s, " ") || strings.HasSuffix(s, " ")) {
		s = " " + s + " "
	}
	return fence + s + fence
}

// MarkdownCell is MarkdownCode for use inside a table cell: it also escapes
// the column separator.
func MarkdownCell(s string) string {
	// GitHub splits a row into cells before it reads code spans, and removes
	// the backslash of \| inside them.
	return strings.ReplaceAll(MarkdownCode(s), "|", `\|`)
}

func longestBacktickRun(s string) int {
	longest, run := 0, 0
	for i := range len(s) {
		if s[i] != '`' {
			run = 0
			continue
		}
		run++
		longest = max(longest, run)
	}
	return longest
}
