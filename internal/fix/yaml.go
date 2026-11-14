package fix

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

const (
	// listIndent is how far yaml.Marshal indents the items of a sequence under
	// a mapping key; commented-out rules use it so that deleting "# " puts
	// them into the list.
	listIndent = "    "
	// yamlBreaks are the characters at which YAML ends a line.
	yamlBreaks = "\n\r\u0085\u2028\u2029"
)

// WriteYAML renders suggestions (all for the same metric) as a commented YAML
// fragment that is valid YAML as a whole.
func WriteYAML(w io.Writer, metric string, suggestions []Suggestion) error {
	var out []byte
	if len(suggestions) == 0 {
		out = fmt.Appendf(nil, "# No findings for metric %q.\n", metric)
	} else {
		doc, err := activeDocument(metric, suggestions)
		if err != nil {
			return err
		}
		if out, err = yaml.Marshal(doc); err != nil {
			return fmt.Errorf("encoding relabel config for metric %q: %w", metric, err)
		}
		alternatives, err := commentedAlternatives(suggestions)
		if err != nil {
			return err
		}
		out = escapeUnprintable(append(out, alternatives...))
	}
	if _, err := w.Write(out); err != nil {
		return fmt.Errorf("writing relabel config for metric %q: %w", metric, err)
	}
	return nil
}

// activeDocument builds the metric_relabel_configs list from the first option
// of every suggestion. Comments go through yaml.v3, which starts every line
// it writes inside a comment with "#".
func activeDocument(metric string, suggestions []Suggestion) (*yaml.Node, error) {
	list := &yaml.Node{Kind: yaml.SequenceNode}
	for _, s := range suggestions {
		if s.Metric != metric {
			return nil, fmt.Errorf("suggestion for metric %q in relabel config for metric %q", s.Metric, metric)
		}
		if len(s.Options) == 0 || len(s.Options[0].Relabel) == 0 {
			return nil, fmt.Errorf("suggestion for label %q of metric %q has no relabel rules", s.Label, metric)
		}
		var rules yaml.Node
		if err := rules.Encode(yamlRules(s.Options[0].Relabel)); err != nil {
			return nil, fmt.Errorf("encoding rules for label %q of metric %q: %w", s.Label, metric, err)
		}
		rules.Content[0].HeadComment = findingComment(s)
		list.Content = append(list.Content, rules.Content...)
	}
	return &yaml.Node{
		Kind: yaml.MappingNode,
		HeadComment: fmt.Sprintf("Suggested metric_relabel_configs for metric %q.\n"+
			"Fix the instrumentation first; these rules only limit the damage at scrape time.", metric),
		Content: []*yaml.Node{{Kind: yaml.ScalarNode, Value: "metric_relabel_configs"}, list},
	}, nil
}

func findingComment(s Suggestion) string {
	opt := s.Options[0]
	return strings.Join([]string{
		fmt.Sprintf("Label %q: heuristic %q, confidence %.2f.", s.Label, s.Heuristic, s.Confidence),
		"Recommendation: " + commentText(s.Recommendation),
		"Option: " + commentText(opt.Title) + ".",
		"Caveat: " + commentText(opt.Caveat),
	}, "\n")
}

// commentedAlternatives renders every option after the first, commented out;
// dropping the metric is offered once, not once per label.
func commentedAlternatives(suggestions []Suggestion) ([]byte, error) {
	var b bytes.Buffer
	droppedMetric := false
	for _, s := range suggestions {
		for _, opt := range s.Options[1:] {
			if opt.Kind == KindDropMetric {
				if droppedMetric {
					continue
				}
				droppedMetric = true
			}
			// Every line break inside a value is escaped, so prefixing each
			// line with "# " comments out all of the rule.
			rules, err := yaml.Marshal(yamlRules(opt.Relabel))
			if err != nil {
				return nil, fmt.Errorf("encoding alternative for label %q: %w", s.Label, err)
			}
			if b.Len() == 0 {
				writeComment(&b, "Alternatives, commented out; uncomment one to use it instead:")
			}
			title := commentText(opt.Title)
			if opt.Kind != KindDropMetric {
				title = fmt.Sprintf("for label %q, %s", s.Label, title)
			}
			writeComment(&b, "Option: "+title+".")
			writeComment(&b, "Caveat: "+commentText(opt.Caveat))
			for line := range strings.SplitSeq(strings.TrimSuffix(string(rules), "\n"), "\n") {
				writeComment(&b, line)
			}
		}
	}
	return b.Bytes(), nil
}

func writeComment(b *bytes.Buffer, line string) {
	b.WriteString(listIndent + "# " + line + "\n")
}

// commentText keeps free text on its comment line: YAML ends a comment at
// any line break and rejects control characters.
func commentText(s string) string {
	return strings.Map(func(r rune) rune {
		if strconv.IsPrint(r) {
			return r
		}
		return ' '
	}, s)
}

// yamlRule mirrors RelabelConfig field for field and tag for tag, with
// strings that yaml.v3 never writes as block scalars.
type yamlRule struct {
	SourceLabels []yamlString `yaml:"source_labels,flow"`
	Regex        yamlString   `yaml:"regex"`
	TargetLabel  yamlString   `yaml:"target_label,omitempty"`
	Replacement  *yamlString  `yaml:"replacement,omitempty"`
	Action       yamlString   `yaml:"action,omitempty"`
}

func yamlRules(rules []RelabelConfig) []yamlRule {
	out := make([]yamlRule, 0, len(rules))
	for _, r := range rules {
		sources := make([]yamlString, 0, len(r.SourceLabels))
		for _, l := range r.SourceLabels {
			sources = append(sources, yamlString(l))
		}
		var replacement *yamlString
		if r.Replacement != nil {
			v := yamlString(*r.Replacement)
			replacement = &v
		}
		out = append(out, yamlRule{
			SourceLabels: sources,
			Regex:        yamlString(r.Regex),
			TargetLabel:  yamlString(r.TargetLabel),
			Replacement:  replacement,
			Action:       yamlString(r.Action),
		})
	}
	return out
}

// yamlString marshals like a string, except that a string containing a line
// break or a non-printable character is always double-quoted. Left to
// yaml.v3, a string with a break becomes a block scalar or keeps LS and PS
// raw: a block scalar that starts with a break gets an indentation indicator
// that is wrong inside nested collections, so it fails to parse or parses as
// another value, and a raw LS or PS would end the line of a commented-out
// rule. Double quotes are also the only style in which escapeUnprintable can
// spell out the characters yaml.v3 leaves raw.
type yamlString string

func (s yamlString) MarshalYAML() (any, error) {
	v := string(s)
	if !utf8.ValidString(v) || (!strings.ContainsAny(v, yamlBreaks) && !strings.ContainsFunc(v, unprintable)) {
		// yaml.v3 picks the quoting, and base64-encodes invalid UTF-8.
		return v, nil
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Style: yaml.DoubleQuotedStyle, Value: v}, nil
}

func unprintable(r rune) bool { return !strconv.IsPrint(r) }

// escapeUnprintable replaces the non-printable characters yaml.v3 writes raw
// even in double quotes — bidi overrides, zero-width and other format
// characters — with YAML escapes. Shown raw they could make a rule look as
// if it named another label. yamlString puts every value that has one in
// double quotes, and comments never contain one, so an escape is valid
// wherever such a character is found. Line feeds are the document's own.
func escapeUnprintable(doc []byte) []byte {
	raw := func(r rune) bool { return r != '\n' && unprintable(r) }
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
