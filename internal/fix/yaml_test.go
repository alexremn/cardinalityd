package fix

import (
	"bytes"
	"errors"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"go.yaml.in/yaml/v3"

	"github.com/alexremn/cardinalityd/internal/heuristics"
)

// decodeStrict parses WriteYAML output and fails unless it is exactly one
// document holding exactly one key with only known rule fields.
func decodeStrict(t testing.TB, out string) []RelabelConfig {
	t.Helper()
	dec := yaml.NewDecoder(strings.NewReader(out))
	dec.KnownFields(true)
	var doc map[string][]RelabelConfig
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("output does not parse: %v\n%s", err, out)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		t.Fatalf("output has a second document (%v):\n%s", err, out)
	}
	rules, ok := doc["metric_relabel_configs"]
	if len(doc) != 1 || !ok {
		t.Fatalf("output keys = %v, want only metric_relabel_configs:\n%s", reflect.ValueOf(doc).MapKeys(), out)
	}
	return rules
}

// uncommentAlternative turns the commented-out rule lines back into YAML,
// the way a user would by deleting "# ".
func uncommentAlternative(t testing.TB, out string) []RelabelConfig {
	t.Helper()
	return decodeStrict(t, uncommentedText(t, out))
}

func uncommentedText(t testing.TB, out string) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("metric_relabel_configs:\n")
	inRules := false
	for line := range strings.SplitSeq(strings.TrimSuffix(out, "\n"), "\n") {
		rest, isComment := strings.CutPrefix(line, listIndent+"# ")
		inRules = inRules || (isComment && strings.HasPrefix(rest, "- "))
		if !inRules {
			continue
		}
		if !isComment {
			t.Fatalf("line %q among the commented-out rules is not a comment:\n%s", line, out)
		}
		b.WriteString(listIndent + rest + "\n")
	}
	return b.String()
}

func writeYAML(t testing.TB, metric string, s ...Suggestion) string {
	t.Helper()
	var buf bytes.Buffer
	if err := WriteYAML(&buf, metric, s); err != nil {
		t.Fatalf("WriteYAML: %v", err)
	}
	return buf.String()
}

const dropMetricComment = `    # Alternatives, commented out; uncomment one to use it instead:
    # Option: Drop the whole metric at scrape time.
    # Caveat: Drops every series of the metric at scrape time. Dashboards, alerts and recording rules that use it stop working.
    # - source_labels: [__name__]
    #   regex: http_requests_total
    #   action: drop
`

const header = `# Suggested metric_relabel_configs for metric "http_requests_total".
# Fix the instrumentation first; these rules only limit the damage at scrape time.
metric_relabel_configs:
`

func TestWriteYAML_DropLabelGolden(t *testing.T) {
	got := writeYAML(t, "http_requests_total", Suggest("http_requests_total", "request_id", uuidFinding()))

	want := header + `    # Label "request_id": heuristic "uuid", confidence 0.95.
    # Recommendation: Remove the label in the instrumentation: identifiers belong in logs, traces or exemplars, not in metric labels.
    # Option: Drop the label at scrape time.
    # Caveat: ` + mergeCaveatText + `
    - source_labels: [__name__]
      regex: http_requests_total
      target_label: request_id
      replacement: ""
` + dropMetricComment
	if got != want {
		t.Errorf("WriteYAML =\n%s\nwant\n%s", got, want)
	}
}

func TestWriteYAML_NormalizeLabelGolden(t *testing.T) {
	got := writeYAML(t, "http_requests_total", Suggest("http_requests_total", "path", pathFinding()))

	want := header + `    # Label "path": heuristic "path-with-id", confidence 0.85.
    # Recommendation: Label with the route template (for example /users/:id) instead of the raw request path.
    # Option: Replace the last ID segment of the label value with :id at scrape time, which also drops a query string or fragment; repeat the rule once per additional ID segment.
    # Caveat: ` + mergeCaveatText + `
    - source_labels: [__name__, path]
      regex: http_requests_total` + wantNormalizeTail + `
      target_label: path
      replacement: ${1}/:id${2}
` + dropMetricComment
	if got != want {
		t.Errorf("WriteYAML =\n%s\nwant\n%s", got, want)
	}
}

func TestWriteYAML_NoSuggestions(t *testing.T) {
	got := writeYAML(t, "up")

	if got != "# No findings for metric \"up\".\n" {
		t.Errorf("WriteYAML = %q", got)
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(got), &doc); err != nil || len(doc) != 0 {
		t.Errorf("want an empty document, got %v (%v)", doc, err)
	}
}

func TestWriteYAML_TwoSuggestionsForOneMetric(t *testing.T) {
	drop := Suggest("http_requests_total", "request_id", uuidFinding())
	norm := Suggest("http_requests_total", "path", pathFinding())

	got := writeYAML(t, "http_requests_total", drop, norm)

	want := []RelabelConfig{drop.Options[0].Relabel[0], norm.Options[0].Relabel[0]}
	if rules := decodeStrict(t, got); !reflect.DeepEqual(rules, want) {
		t.Errorf("active rules = %+v, want %+v", rules, want)
	}
	if n := strings.Count(got, "action: drop"); n != 1 {
		t.Errorf("drop-metric alternative emitted %d times, want once:\n%s", n, got)
	}
	if !strings.HasSuffix(got, dropMetricComment) {
		t.Errorf("alternatives do not follow the active list:\n%s", got)
	}
	if i, j := strings.Index(got, `Label "request_id"`), strings.Index(got, `Label "path"`); i < 0 || j < i {
		t.Errorf("finding comments missing or out of input order:\n%s", got)
	}
	if again := writeYAML(t, "http_requests_total", drop, norm); again != got {
		t.Errorf("output is not deterministic")
	}
}

func TestWriteYAML_NamesCannotBreakOutOfComments(t *testing.T) {
	cases := []struct{ metric, label string }{
		{"a.b\"c\n- action: drop", "request_id"},
		{"m", "x\n- source_labels: [__name__]\n  regex: .*\n  action: drop"},
		{"m\u2028- action: drop", "l\u2029  regex: .*"},
		{"m\r- action: drop\u0085- action: keep", "l\r\n#"},
		{"m\n...\n---\nscrape_interval: 1s", "l\n---"},
		// yaml.v3 gives block scalars that start with a break a wrong
		// indentation indicator; "\n#" would silently parse as another value.
		{"\n- action: drop", "\n0"},
		{"m", "\n#\n- action: drop"},
	}
	for _, c := range cases {
		drop := Suggest(c.metric, c.label, uuidFinding())
		norm := Suggest(c.metric, c.label, pathFinding())

		got := writeYAML(t, c.metric, drop, norm)

		want := []RelabelConfig{drop.Options[0].Relabel[0], norm.Options[0].Relabel[0]}
		if rules := decodeStrict(t, got); !reflect.DeepEqual(rules, want) {
			t.Errorf("%q/%q: active rules = %+v, want %+v", c.metric, c.label, rules, want)
		}
		if alt := uncommentAlternative(t, got); !reflect.DeepEqual(alt, drop.Options[1].Relabel) {
			t.Errorf("%q/%q: commented alternative = %+v, want %+v", c.metric, c.label, alt, drop.Options[1].Relabel)
		}
		if strings.Contains(got, "\n- ") || strings.Contains(got, "\nscrape_interval") {
			t.Errorf("%q/%q: a name reached column 0:\n%s", c.metric, c.label, got)
		}
	}
}

func TestWriteYAML_FreeTextCannotBreakOutOfComments(t *testing.T) {
	s := Suggest("m", "l", uuidFinding())
	s.Recommendation = "fine\n- action: drop"
	s.Options[0].Title = "t\u2028- action: drop"
	s.Options[1].Caveat = "c\r\n- action: drop\x00"

	got := writeYAML(t, "m", s)

	if rules := decodeStrict(t, got); !reflect.DeepEqual(rules, s.Options[0].Relabel) {
		t.Errorf("active rules = %+v, want %+v", rules, s.Options[0].Relabel)
	}
	if strings.ContainsAny(got, "\r\x00\u2028") {
		t.Errorf("control or break characters reached the output: %q", got)
	}
}

func TestWriteYAML_LabelLevelAlternativesNameTheirLabel(t *testing.T) {
	s := Suggest("m", "path", pathFinding())
	s.Options = []Option{s.Options[0], dropLabel("m", "path"), s.Options[1]}

	got := writeYAML(t, "m", s)

	if rules := decodeStrict(t, got); !reflect.DeepEqual(rules, s.Options[0].Relabel) {
		t.Errorf("active rules = %+v, want only the first option", rules)
	}
	wantAlt := "    # Option: for label \"path\", Drop the label at scrape time.\n" +
		"    # Caveat: " + mergeCaveatText + "\n" +
		"    # - source_labels: [__name__]\n" +
		"    #   regex: m\n" +
		"    #   target_label: path\n" +
		"    #   replacement: \"\"\n" +
		"    # Option: Drop the whole metric at scrape time.\n"
	if !strings.Contains(got, wantAlt) {
		t.Errorf("label-level alternative missing or misplaced:\n%s", got)
	}
}

func TestYAMLRules_KeepRelabelConfigFieldsAndTags(t *testing.T) {
	rules := slices.Concat(
		Suggest("http_requests_total", "request_id", uuidFinding()).Options,
		Suggest("http_requests_total", "path", pathFinding()).Options,
	)
	for _, opt := range rules {
		direct, err := yaml.Marshal(opt.Relabel)
		if err != nil {
			t.Fatal(err)
		}
		mirrored, err := yaml.Marshal(yamlRules(opt.Relabel))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(direct, mirrored) {
			t.Errorf("%s: yamlRules renders\n%s\nRelabelConfig renders\n%s", opt.Kind, mirrored, direct)
		}
	}
}

func TestWriteYAML_RejectsInconsistentInput(t *testing.T) {
	ok := Suggest("m", "l", uuidFinding())
	noRules := ok
	noRules.Options = nil
	cases := map[string][]Suggestion{
		"suggestion for another metric": {ok, Suggest("other", "l", uuidFinding())},
		"suggestion without options":    {noRules},
	}
	for name, suggestions := range cases {
		var buf bytes.Buffer
		if err := WriteYAML(&buf, "m", suggestions); err == nil {
			t.Errorf("%s: WriteYAML succeeded, want an error; wrote:\n%s", name, buf.String())
		}
	}
}

type failingWriter struct{}

var errWrite = errors.New("disk full")

func (failingWriter) Write([]byte) (int, error) { return 0, errWrite }

func TestWriteYAML_ReportsWriteErrors(t *testing.T) {
	for name, s := range map[string][]Suggestion{
		"no findings": nil,
		"findings":    {Suggest("m", "l", uuidFinding())},
	} {
		if err := WriteYAML(failingWriter{}, "m", s); !errors.Is(err, errWrite) {
			t.Errorf("%s: err = %v, want %v", name, err, errWrite)
		}
	}
}

// longCommand would start a line of its own if a long value were folded.
var longCommand = strings.Repeat("a ", 60) + "::error::x"

// TestWriteYAML_NoLineIsAWorkflowCommand keeps names out of the two forms
// the GitHub Actions runner reads as a command: a line that starts with
// "::" after white space, and "##[" anywhere in a line.
func TestWriteYAML_NoLineIsAWorkflowCommand(t *testing.T) {
	cases := []struct{ metric, label string }{
		{"::error::pwned", "##[add-mask]secret"},
		{"m ##[add-mask]s", "###[error]x"},
		{longCommand, longCommand},
	}
	for _, c := range cases {
		// Act
		none := writeYAML(t, c.metric)
		drop := writeYAML(t, c.metric, Suggest(c.metric, c.label, uuidFinding()))
		norm := writeYAML(t, c.metric, Suggest(c.metric, c.label, pathFinding()))

		// Assert
		for _, out := range []string{none, drop, norm} {
			for line := range strings.SplitSeq(out, "\n") {
				if strings.Contains(line, "##[") || strings.HasPrefix(strings.TrimLeftFunc(line, unicode.IsSpace), "::") {
					t.Errorf("a workflow command: %q\n%s", line, out)
				}
			}
		}
		for _, out := range []string{drop, norm} {
			if rules := decodeStrict(t, out); rules[0].TargetLabel != targetLabel(c.label) {
				t.Errorf("target_label = %q, want %q", rules[0].TargetLabel, targetLabel(c.label))
			}
			if alt := uncommentAlternative(t, out); alt[0].Regex != regexp.QuoteMeta(c.metric) {
				t.Errorf("commented regex = %q, want %q", alt[0].Regex, regexp.QuoteMeta(c.metric))
			}
		}
	}
}

func TestWriteYAML_InvisibleCharactersAreSpelledOut(t *testing.T) {
	// Arrange: a bidi override, a zero-width space, an isolate and a tag
	// character outside the BMP. Shown raw, they could make the rule look as
	// if it named another label.
	label := "team\u202e\u200b\u2066x\U000e0001"
	metric := "m\u202ex"
	f := heuristics.Finding{Heuristic: heuristics.UUID, Confidence: 0.9, Action: heuristics.ActionDropLabel}

	// Act
	out := writeYAML(t, metric, Suggest(metric, label, f))

	// Assert
	for _, r := range out {
		if r != '\n' && !strconv.IsPrint(r) {
			t.Errorf("output contains raw %U:\n%q", r, out)
		}
	}
	for _, want := range []string{`\u202E`, `\u200B`, `\u2066`, `\U000E0001`} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks the escape %s:\n%s", want, out)
		}
	}
	rules := decodeStrict(t, out)
	if len(rules) != 1 || rules[0].TargetLabel != label {
		t.Errorf("the escaped rule does not decode to the original label: %+v", rules)
	}
	if alt := uncommentAlternative(t, out); len(alt) != 1 || alt[0].Regex != regexp.QuoteMeta(metric) {
		t.Errorf("the commented alternative does not decode to the original metric: %+v", alt)
	}
}
