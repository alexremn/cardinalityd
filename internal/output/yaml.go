package output

import (
	"bytes"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// YAMLNeedsDoubleQuotes reports a string that a YAML writer must put in
// double quotes for EscapeYAML to make the document safe: one with a line
// break or another character that is not printable, or with "##[". Only
// inside double quotes can YAML spell such characters as escapes. Left to
// yaml.v3, a string with a line break becomes a block scalar, whose
// indentation indicator is wrong inside nested collections, and LS, PS and
// bidi controls stay raw.
func YAMLNeedsDoubleQuotes(s string) bool {
	return strings.ContainsFunc(s, yamlUnprintable) || strings.Contains(s, legacyCommand)
}

// EscapeYAML makes a YAML document safe for a terminal and a CI log. The
// document must have been written with every string for which
// YAMLNeedsDoubleQuotes holds in double quotes, and with comments that hold
// only printable characters.
//
//   - Every character that is not printable, other than the document's own
//     line feeds, is written as a YAML escape. yaml.v3 writes bidi overrides,
//     zero-width and other format characters raw even in double quotes;
//     shown raw they could make a name look like another.
//   - The first "#" of every "##[" is written as \x23, so that no line is a
//     GitHub Actions workflow command. In double quotes YAML reads \x23 as
//     "#", so the value is unchanged; in a comment the escape is only text.
//
// No line can start with "::": every line yaml.v3 writes starts with "#", a
// key, "-" or a quote after its indentation, and yaml.v3 does not fold long
// values.
func EscapeYAML(doc []byte) []byte {
	return escapeYAMLCommands(escapeYAMLUnprintable(doc))
}

func escapeYAMLCommands(doc []byte) []byte {
	if !bytes.Contains(doc, []byte(legacyCommand)) {
		return doc
	}
	return bytes.ReplaceAll(doc, []byte(legacyCommand), []byte(`\x23#[`))
}

func escapeYAMLUnprintable(doc []byte) []byte {
	raw := func(r rune) bool { return r != '\n' && yamlUnprintable(r) }
	first := bytes.IndexFunc(doc, raw)
	if first < 0 {
		return doc
	}
	out := make([]byte, 0, len(doc)+64)
	out = append(out, doc[:first]...)
	for _, r := range string(doc[first:]) {
		switch {
		case !raw(r):
			out = utf8.AppendRune(out, r)
		case r > 0xffff:
			out = fmt.Appendf(out, `\U%08X`, r)
		default:
			out = fmt.Appendf(out, `\u%04X`, r)
		}
	}
	return out
}

func yamlUnprintable(r rune) bool { return !unicode.IsPrint(r) }
