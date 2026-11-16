package budget

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
)

// minimal is the smallest valid budget.
const minimal = "version: 1\n"

func mustLoad(t *testing.T, src string) *Budget {
	t.Helper()
	b, err := Load(strings.NewReader(src))
	if err != nil {
		t.Fatalf("Load() error = %v\n%s", err, src)
	}
	return b
}

func TestLoad_ExampleFile(t *testing.T) {
	f, err := os.Open("../../examples/cardinality-budget.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	b, err := Load(f)
	if err != nil {
		t.Fatalf("the documented example does not load: %v", err)
	}

	if b.pricing != "selfhosted" || len(b.rules) != 2 || len(b.owners) != 0 || len(b.waivers) != 1 {
		t.Errorf("example loaded as %+v", b)
	}
	if !b.rules[1].ignore || b.rules[0].maxValues["route"].value != 300 || len(b.rules[0].allowed) != 4 {
		t.Errorf("rules = %+v", b.rules)
	}
	if got := b.waivers[0]; got.metric != "http_requests_total" || got.label != "path" || got.expires.text != "2027-03-01" {
		t.Errorf("waiver = %+v", got)
	}
	if b.minConfidence != 0.5 || b.findings != Deny || b.newMetrics != Allow || b.newLabels != Deny {
		t.Errorf("defaults = %+v", b)
	}
}

// TestLoad_ExampleOwnersBlock: the example comments its owners out, since
// they need reports built with --teams; removing the comment marks must give
// a valid section.
func TestLoad_ExampleOwnersBlock(t *testing.T) {
	example, err := os.ReadFile("../../examples/cardinality-budget.yaml")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(example), "\n")
	inBlock := false
	for i, line := range lines {
		if strings.HasPrefix(line, "# owners:") {
			inBlock = true
		}
		if inBlock && !strings.HasPrefix(line, "#") {
			break
		}
		if inBlock {
			lines[i] = strings.TrimPrefix(strings.TrimPrefix(line, "#"), " ")
		}
	}

	b := mustLoad(t, strings.Join(lines, "\n"))

	if len(b.owners) != 1 || b.owners[0].Owner != "payments" || !b.owners[0].MaxMonthlyCostUSD.set {
		t.Errorf("the uncommented owners block = %+v", b.owners)
	}
}

func TestLoad_Defaults(t *testing.T) {
	b := mustLoad(t, minimal)

	if b.findings != Deny || b.newMetrics != Allow || b.newLabels != Deny {
		t.Errorf("levels = %s %s %s, want deny allow deny", b.findings, b.newMetrics, b.newLabels)
	}
	if b.maxSeries.set || b.maxLabelValues.set || b.minConfidence != 0 || len(b.ignoreLabels) != 0 {
		t.Errorf("a budget without defaults has caps: %+v", b)
	}
	if got := b.BaselineRules(); len(got) != 1 || got[0] != ruleNewLabel {
		t.Errorf("BaselineRules() = %v, want the default new_label", got)
	}
}

func TestLoad_KeepsPresence(t *testing.T) {
	b := mustLoad(t, "version: 1\nmetrics:\n  - match: a\n    labels: {allowed: []}\n  - match: b\n    labels: {max_values: {x: 1}}\n")

	if b.rules[0].allowed == nil || len(b.rules[0].allowed) != 0 {
		t.Errorf("allowed: [] = %v, want an empty, present list", b.rules[0].allowed)
	}
	if b.rules[1].allowed != nil {
		t.Errorf("an absent allowed = %v, want nil", b.rules[1].allowed)
	}
}

func TestLoad_AcceptsStrictScalars(t *testing.T) {
	tests := []struct {
		name, src string
		check     func(*Budget) bool
	}{
		{"count zero for growth", "version: 1\ngrowth: {max_series_increase: 0}", func(b *Budget) bool { return b.growthIncrease.set && b.growthIncrease.value == 0 }},
		{"count at the uint64 limit", "version: 1\ndefaults: {max_series: 18446744073709551615}", func(b *Budget) bool { return b.maxSeries.value == 1<<64-1 }},
		{"amount as an integer", "version: 1\npricing: x\ntotal: {max_monthly_cost_usd: 500}", func(b *Budget) bool { return b.totalMaxCost.value == 500 }},
		{"amount with decimals", "version: 1\ndefaults: {min_confidence: 0.75}", func(b *Budget) bool { return b.minConfidence == 0.75 }},
		{"percent zero", "version: 1\ngrowth: {max_series_increase_percent: 0}", func(b *Budget) bool { return b.growthPercent.set }},
		{"quoted date", "version: 1\nwaivers: [{metric: m, reason: r, expires: \"2027-03-01\"}]", func(b *Budget) bool { return b.waivers[0].expires.text == "2027-03-01" }},
		{"leap day", "version: 1\nwaivers: [{metric: m, reason: r, expires: 2028-02-29}]", func(b *Budget) bool { return b.waivers[0].expires.set }},
		{"quoted mode", "version: 1\ndefaults: {findings: \"warn\"}", func(b *Budget) bool { return b.findings == Warn }},
		{"ignore false with caps", "version: 1\nmetrics: [{match: a, ignore: false, max_series: 1}]", func(b *Budget) bool { return !b.rules[0].ignore }},
		{"patterns with 16 stars", "version: 1\ndefaults: {ignore_labels: [\"" + strings.Repeat("*a", 16) + "\"]}\nmetrics: [{match: \"" + strings.Repeat("a*", 16) + "\"}]",
			func(b *Budget) bool { return len(b.rules) == 1 && len(b.ignoreLabels) == 1 }},
		{"waiver metric with a star is a name", "version: 1\nwaivers: [{metric: \"a*\", reason: r}]", func(b *Budget) bool { return b.waivers[0].metric == "a*" }},
		{"owner series cap only", "version: 1\nowners: [{owner: a, max_series: 1}]", func(b *Budget) bool { return len(b.owners) == 1 }},
		{"pricing without a cost cap", "version: 1\npricing: datadog", func(b *Budget) bool { return b.pricing == "datadog" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if b := mustLoad(t, tt.src); !tt.check(b) {
				t.Errorf("loaded as %+v", b)
			}
		})
	}
}

func TestLoad_Rejects(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want []string
	}{
		// The document.
		{"empty input", "", []string{"empty"}},
		{"comments only", "# nothing\n", []string{"empty"}},
		{"not a mapping", "- version\n", []string{"mapping"}},
		{"second document", "version: 1\n---\nversion: 1\n", []string{"multiple"}},
		{"syntax error", "version: [\n", []string{"yaml"}},
		{"alias", "version: 1\ndefaults: &d {max_series: 5}\ntotal: *d\n", []string{"total", "line 3", "aliases"}},
		{"merge key", "version: 1\ndefaults:\n  <<: {max_series: 5}\n", []string{"defaults", "merge"}},
		{"explicit tag", "version: 1\npricing: !!str x\n", []string{"pricing", "tags"}},
		{"binary tag", "version: 1\nwaivers: [{metric: !!binary bQ==, reason: r}]\n", []string{"waivers[0].metric", "tags"}},
		{"unknown top-level key", "version: 1\nbudgets: []\n", []string{"budgets"}},
		{"unknown nested key", "version: 1\ndefaults: {max_serie: 5}\n", []string{`line 2: unknown key "max_serie"`}},
		{"duplicate key", "version: 1\ntotal:\n  max_series: 5\n  max_series: 6\n", []string{"max_series"}},
		{"duplicate label in max_values", "version: 1\nmetrics: [{match: a, labels: {max_values: {x: 1, x: 2}}}]\n", []string{"\"x\""}},
		{"complex key", "version: 1\ndefaults: {[a]: 1}\n", []string{"defaults", "key"}},
		{"wrong shape", "version: 1\ndefaults: 5\n", []string{"line 2"}},
		{"max_values as a scalar", "version: 1\nmetrics: [{match: a, labels: {max_values: 5}}]\n", []string{"line 2", "mapping of label names"}},
		{"count as a mapping", "version: 1\ndefaults: {max_series: {a: 1}}\n", []string{"line 2: a mapping is not a whole number"}},
		{"merge key at the top", "version: 1\n<<: {pricing: x}\n", []string{"line 2: merge keys"}},
		{"tagged key", "version: 1\n!!str pricing: x\n", []string{"line 2", "tags"}},
		// Nulls, wherever they are.
		{"empty value", "version: 1\nmetrics:\n  - match: a\n    labels:\n      allowed:\n", []string{"metrics[0].labels.allowed", "line 5", "missing"}},
		{"tilde", "version: 1\ndefaults: {max_series: ~}\n", []string{"defaults.max_series", "missing"}},
		{"null", "version: 1\ntotal: {max_series: null}\n", []string{"total.max_series", "missing"}},
		{"null list item", "version: 1\ndefaults: {ignore_labels: [job, ~]}\n", []string{"defaults.ignore_labels[1]", "missing"}},
		{"null key", "version: 1\nmetrics: [{match: a, labels: {max_values: {~: 1}}}]\n", []string{"metrics[0].labels.max_values", "key"}},
		{"null section", "version: 1\nwaivers:\n", []string{"waivers", "missing"}},
		{"null max_values entry", "version: 1\nmetrics: [{match: a, labels: {max_values: {route: }}}]\n", []string{`metrics[0].labels.max_values["route"]`, "missing"}},
		// version.
		{"missing version", "defaults: {}\n", []string{"version", "required"}},
		{"future version", "version: 2\nnew_section: {}\n", []string{"version 2", "reads version 1"}},
		{"future version with a new structure", "version: 2\nnew_section: {a: ~, b: &x 1, c: *x}\n", []string{"version 2", "reads version 1"}},
		{"null version", "version:\n", []string{"version (line 1)", "missing"}},
		{"version zero", "version: 0\n", []string{"version 0", "reads version 1"}},
		{"version quoted", "version: \"1\"\n", []string{"line 1", "quoted"}},
		{"version float", "version: 1.0\n", []string{"version 1.0"}},
		// Counts.
		{"count float", "version: 1\ndefaults: {max_series: 1.0}\n", []string{"line 2", `"1.0"`, "whole number"}},
		{"count exponent", "version: 1\ndefaults: {max_series: 1e6}\n", []string{`"1e6"`}},
		{"count negative", "version: 1\ndefaults: {max_series: -1}\n", []string{`"-1"`}},
		{"count negative float", "version: 1\ndefaults: {max_series: -1.0}\n", []string{`"-1.0"`}},
		{"count plus sign", "version: 1\ndefaults: {max_series: +1}\n", []string{`"+1"`}},
		{"count octal", "version: 1\ndefaults: {max_series: 010}\n", []string{`"010"`}},
		{"count hex", "version: 1\ndefaults: {max_series: 0x10}\n", []string{`"0x10"`}},
		{"count underscore", "version: 1\ndefaults: {max_series: 1_000}\n", []string{`"1_000"`}},
		{"count quoted", "version: 1\ndefaults: {max_series: \"5\"}\n", []string{"quoted", `"5"`}},
		{"count beyond uint64", "version: 1\ndefaults: {max_series: 18446744073709551616}\n", []string{`"18446744073709551616"`}},
		{"count as a list", "version: 1\ndefaults: {max_series: [1]}\n", []string{"a sequence"}},
		{"count zero", "version: 1\ndefaults: {max_series: 0}\n", []string{"defaults.max_series", "at least 1"}},
		{"label values zero", "version: 1\ndefaults: {max_label_values: 0}\n", []string{"defaults.max_label_values", "at least 1"}},
		{"total series zero", "version: 1\ntotal: {max_series: 0}\n", []string{"total.max_series", "at least 1"}},
		{"rule series zero", "version: 1\nmetrics: [{match: a, max_series: 0}]\n", []string{"metrics[0].max_series", "at least 1"}},
		{"max_values zero", "version: 1\nmetrics: [{match: a}, {match: b, labels: {max_values: {route: 0}}}]\n", []string{`metrics[1].labels.max_values["route"]`, "at least 1"}},
		{"max_values float", "version: 1\nmetrics: [{match: a, labels: {max_values: {route: 2.5}}}]\n", []string{`"2.5"`}},
		{"owner series zero", "version: 1\nowners: [{owner: a, max_series: 0}]\n", []string{"owners[0].max_series", "at least 1"}},
		{"growth count float", "version: 1\ngrowth: {max_series_increase: 0.5}\n", []string{`"0.5"`}},
		// Amounts.
		{"amount exponent", "version: 1\ndefaults: {min_confidence: 5e-1}\n", []string{`"5e-1"`, "a point and more digits"}},
		{"amount sign", "version: 1\ngrowth: {max_series_increase_percent: -5}\n", []string{`"-5"`}},
		{"amount plus", "version: 1\ngrowth: {max_series_increase_percent: +5}\n", []string{`"+5"`}},
		{"amount infinity", "version: 1\npricing: x\ntotal: {max_monthly_cost_usd: .inf}\n", []string{`".inf"`}},
		{"amount nan", "version: 1\ndefaults: {min_confidence: .nan}\n", []string{`".nan"`}},
		{"amount quoted", "version: 1\ndefaults: {min_confidence: \"0.5\"}\n", []string{"quoted"}},
		{"amount leading point", "version: 1\ndefaults: {min_confidence: .5}\n", []string{`".5" is not a number written as digits, or as digits, a point and more digits, such as 500 or 0.5`}},
		{"amount trailing point", "version: 1\ndefaults: {min_confidence: 5.}\n", []string{`"5." is not a number written as digits, or as digits, a point and more digits, such as 500 or 0.5`}},
		{"amount too large", "version: 1\npricing: x\ntotal: {max_monthly_cost_usd: 1" + strings.Repeat("0", 400) + "}\n", []string{"line 3", "a point and more digits"}},
		{"confidence zero", "version: 1\ndefaults: {min_confidence: 0}\n", []string{"defaults.min_confidence", "above 0 and below 1"}},
		{"confidence one", "version: 1\ndefaults: {min_confidence: 1}\n", []string{"defaults.min_confidence", "above 0 and below 1"}},
		{"total cost zero", "version: 1\npricing: x\ntotal: {max_monthly_cost_usd: 0}\n", []string{"total.max_monthly_cost_usd", "above 0"}},
		{"owner cost zero", "version: 1\npricing: x\nowners: [{owner: a, max_monthly_cost_usd: 0.0}]\n", []string{"owners[0].max_monthly_cost_usd", "above 0"}},
		// Modes.
		{"unknown mode", "version: 1\ndefaults: {findings: block}\n", []string{`"block"`, "deny, warn or allow"}},
		{"mode in capitals", "version: 1\ndefaults: {new_labels: Deny}\n", []string{`"Deny"`}},
		{"mode as a bool", "version: 1\ndefaults: {new_metrics: false}\n", []string{`"false"`}},
		// Dates.
		{"date with time", "version: 1\nwaivers: [{metric: m, reason: r, expires: 2027-03-01T00:00:00Z}]\n", []string{"YYYY-MM-DD"}},
		{"date short", "version: 1\nwaivers: [{metric: m, reason: r, expires: 2027-3-1}]\n", []string{`"2027-3-1"`}},
		{"date impossible", "version: 1\nwaivers: [{metric: m, reason: r, expires: 2027-02-30}]\n", []string{`"2027-02-30"`}},
		{"date as a number", "version: 1\nwaivers: [{metric: m, reason: r, expires: 20270301}]\n", []string{`"20270301"`}},
		// Flags.
		{"ignore as text", "version: 1\nmetrics: [{match: a, ignore: \"true\"}]\n", []string{"true or false"}},
		{"ignore as yes", "version: 1\nmetrics: [{match: a, ignore: yes}]\n", []string{`"yes"`}},
		// pricing.
		{"cost cap without pricing", "version: 1\ntotal: {max_monthly_cost_usd: 5}\n", []string{"pricing", "required"}},
		{"owner cost cap without pricing", "version: 1\nowners: [{owner: a, max_monthly_cost_usd: 5}]\n", []string{"pricing", "required"}},
		{"empty pricing", "version: 1\npricing: \"\"\n", []string{"pricing", "empty"}},
		// ignore_labels.
		{"empty ignore pattern", "version: 1\ndefaults: {ignore_labels: [job, \"\"]}\n", []string{"defaults.ignore_labels[1]", "1 to 1,024 bytes"}},
		{"long ignore pattern", "version: 1\ndefaults: {ignore_labels: [" + strings.Repeat("x", 1025) + "]}\n", []string{"defaults.ignore_labels[0]", "more than the limit of 1,024"}},
		{"long allowed name", "version: 1\nmetrics: [{match: a, labels: {allowed: [x, " + strings.Repeat("n", 1025) + "]}}]\n", []string{"metrics[0].labels.allowed[1]", "more than the limit of 1,024"}},
		// YAML itself limits an implicit key to 1,024 characters; a longer one
		// needs the explicit form.
		{"long max_values name", "version: 1\nmetrics:\n  - match: a\n    labels:\n      max_values:\n        ? " + strings.Repeat("n", 1025) + "\n        : 1\n",
			[]string{"metrics[0].labels.max_values", "more than the limit of 1,024"}},
		{"long owner", "version: 1\nowners: [{owner: " + strings.Repeat("n", 1025) + ", max_series: 1}]\n", []string{"owners[0].owner", "more than the limit of 1,024"}},
		{"long waiver label", "version: 1\nwaivers: [{metric: m, label: " + strings.Repeat("n", 1025) + ", reason: r}]\n", []string{"waivers[0].label", "more than the limit of 1,024"}},
		{"repeated ignore pattern", "version: 1\ndefaults: {ignore_labels: [job, pod, job]}\n", []string{"defaults.ignore_labels[2]", `"job"`, "twice"}},
		// metrics.
		{"missing match", "version: 1\nmetrics: [{max_series: 5}]\n", []string{"metrics[0].match", "required"}},
		{"empty match", "version: 1\nmetrics: [{match: \"\"}]\n", []string{"metrics[0].match", "required"}},
		{"long match", "version: 1\nmetrics: [{match: " + strings.Repeat("m", 1025) + "}]\n", []string{"metrics[0].match", "1,024"}},
		{"repeated literal match", "version: 1\nmetrics: [{match: a}, {match: b}, {match: a, max_series: 5}]\n", []string{"metrics[2].match", "metrics[0]", "never apply"}},
		{"match with too many stars", "version: 1\nmetrics: [{match: \"" + strings.Repeat("a*", 17) + "\"}]\n", []string{"metrics[0].match", "17", "limit of 16"}},
		{"ignore pattern with too many stars", "version: 1\ndefaults: {ignore_labels: [job, \"" + strings.Repeat("*a", 17) + "\"]}\n",
			[]string{"defaults.ignore_labels[1]", "17", "limit of 16"}},
		{"repeated wildcard match", "version: 1\nmetrics: [{match: \"a*\"}, {match: \"a*\"}]\n", []string{"metrics[1].match", "metrics[0]"}},
		{"ignore with caps", "version: 1\nmetrics: [{match: a, ignore: true, max_series: 5}]\n", []string{"metrics[0]", "ignore: true"}},
		{"ignore with labels", "version: 1\nmetrics: [{match: a, ignore: true, labels: {}}]\n", []string{"metrics[0]", "ignore: true"}},
		{"empty allowed name", "version: 1\nmetrics: [{match: a, labels: {allowed: [x, \"\"]}}]\n", []string{"metrics[0].labels.allowed[1]", "empty"}},
		{"repeated allowed name", "version: 1\nmetrics: [{match: a, labels: {allowed: [x, x]}}]\n", []string{"metrics[0].labels.allowed[1]", "twice"}},
		{"empty max_values name", "version: 1\nmetrics: [{match: a, labels: {max_values: {\"\": 5}}}]\n", []string{`metrics[0].labels.max_values[""]`, "empty"}},
		{"allowed label that ignore_labels hides", "version: 1\ndefaults: {ignore_labels: [job, \"k8s_*\"]}\nmetrics: [{match: a}, {match: b, labels: {allowed: [x, k8s_pod]}}]\n",
			[]string{"metrics[1].labels.allowed[1]", `"k8s_pod"`, "defaults.ignore_labels[1]", `"k8s_*"`, "never apply"}},
		{"max_values label that ignore_labels hides", "version: 1\ndefaults: {ignore_labels: [job]}\nmetrics: [{match: a, labels: {max_values: {job: 5}}}]\n",
			[]string{`metrics[0].labels.max_values["job"]`, "defaults.ignore_labels[0]", "never apply"}},
		// owners.
		{"missing owner", "version: 1\nowners: [{max_series: 5}]\n", []string{"owners[0].owner", "required"}},
		{"repeated owner", "version: 1\nowners: [{owner: a, max_series: 5}, {owner: a, max_series: 6}]\n", []string{"owners[1].owner", "twice"}},
		{"owner without caps", "version: 1\nowners: [{owner: a}]\n", []string{"owners[0]", "max_series", "max_monthly_cost_usd"}},
		// waivers.
		{"missing waiver metric", "version: 1\nwaivers: [{reason: r}]\n", []string{"waivers[0].metric", "required"}},
		{"long waiver metric", "version: 1\nwaivers: [{metric: " + strings.Repeat("m", 1025) + ", reason: r}]\n", []string{"waivers[0].metric", "1,024"}},
		{"empty waiver label", "version: 1\nwaivers: [{metric: m, label: \"\", reason: r}]\n", []string{"waivers[0].label", "empty"}},
		{"missing reason", "version: 1\nwaivers: [{metric: m}]\n", []string{"waivers[0].reason", "required"}},
		{"blank reason", "version: 1\nwaivers: [{metric: m, reason: \"  \\t\"}]\n", []string{"waivers[0].reason", "blank"}},
		{"long reason", "version: 1\nwaivers: [{metric: m, reason: " + strings.Repeat("r", 1025) + "}]\n", []string{"waivers[0].reason", "1,024"}},
		{"unknown waiver key", "version: 1\nwaivers: [{metric: m, reason: r, rule: finding}]\n", []string{"rule"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, err := Load(strings.NewReader(tt.src))

			if err == nil {
				t.Fatalf("Load() = %+v, want an error containing %q", b, tt.want)
			}
			if strings.Contains(err.Error(), "budget.") || strings.Contains(err.Error(), "Doc") {
				t.Errorf("error %q names a Go type", err)
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not contain %q", err, w)
				}
			}
		})
	}
}

// limitCase is a limit of the budget file, with a file at the limit and one
// over it. A side of 10,000 entries or more is checked by make scale only
// (scale_test.go), so that the default test run stays light; the default
// run keeps one refusal at the sequence limit (metrics rules) and the one at
// the owners limit.
type limitCase struct {
	name, at, over, want   string
	atInScale, overInScale bool
}

func limitCases() []limitCase {
	list := func(n int, item func(i int) string) string {
		var b strings.Builder
		for i := range n {
			b.WriteString(item(i))
		}
		return b.String()
	}
	rule := func(i int) string { return "  - match: m" + strconv.Itoa(i) + "\n" }
	wildcard := func(i int) string { return "  - match: \"m" + strconv.Itoa(i) + "_*\"\n" }
	waiver := func(i int) string { return "  - {metric: m" + strconv.Itoa(i) + ", reason: r}\n" }
	owner := func(i int) string { return "  - {owner: o" + strconv.Itoa(i) + ", max_series: 1}\n" }
	name := func(i int) string { return "l" + strconv.Itoa(i) + ", " }
	values := func(i int) string { return "l" + strconv.Itoa(i) + ": 1, " }
	return []limitCase{
		{"metrics rules", "version: 1\nmetrics:\n" + list(maxRules, rule), "version: 1\nmetrics:\n" + list(maxRules+1, rule), "metrics", true, false},
		{"waivers", "version: 1\nwaivers:\n" + list(maxWaivers, waiver), "version: 1\nwaivers:\n" + list(maxWaivers+1, waiver), "waivers", true, true},
		{"owners", "version: 1\nowners:\n" + list(maxOwners, owner), "version: 1\nowners:\n" + list(maxOwners+1, owner), "owners", true, false},
		{"allowed", "version: 1\nmetrics: [{match: a, labels: {allowed: [" + list(maxListEntries, name) + "]}}]\n",
			"version: 1\nmetrics: [{match: a, labels: {allowed: [" + list(maxListEntries+1, name) + "]}}]\n", "metrics[0].labels.allowed", false, false},
		{"max_values", "version: 1\nmetrics: [{match: a, labels: {max_values: {" + list(maxListEntries, values) + "}}}]\n",
			"version: 1\nmetrics: [{match: a, labels: {max_values: {" + list(maxListEntries+1, values) + "}}}]\n", "metrics[0].labels.max_values", false, false},
		{"wildcard rules", "version: 1\nmetrics:\n" + list(maxWildcardRules, wildcard) + list(maxRules-maxWildcardRules, rule),
			"version: 1\nmetrics:\n" + list(maxWildcardRules+1, wildcard), "metrics", true, false},
		{"ignore_labels", "version: 1\ndefaults: {ignore_labels: [" + list(maxIgnorePatterns, name) + "]}\n",
			"version: 1\ndefaults: {ignore_labels: [" + list(maxIgnorePatterns+1, name) + "]}\n", "defaults.ignore_labels", false, false},
		{"sequence in the tree", "version: 1\nmetrics:\n" + list(maxRules, rule), "version: 1\nunknown:\n" + list(maxSequenceItems+1, rule), "unknown", true, true},
		{"mapping in the tree", "version: 1\n", "version: 1\nunknown: {" + list(maxMappingKeys+1, values) + "}\n", "unknown", false, false},
		{"keys of a section", "version: 1\ndefaults: {max_series: 1, max_label_values: 1, findings: deny, min_confidence: 0.5, new_metrics: allow, new_labels: deny, ignore_labels: []}\n",
			"version: 1\ndefaults: {" + list(maxFieldKeys+1, values) + "}\n", "defaults", false, false},
	}
}

func assertAtLimit(t *testing.T, tt *limitCase) {
	t.Helper()
	if _, err := Load(strings.NewReader(tt.at)); err != nil {
		t.Errorf("at the limit: %v", err)
	}
}

func assertOverLimit(t *testing.T, tt *limitCase) {
	t.Helper()
	_, err := Load(strings.NewReader(tt.over))
	if err == nil || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), "limit") {
		t.Errorf("over the limit: error = %v, want one naming %s and the limit", err, tt.want)
	}
}

func TestLoad_Limits(t *testing.T) {
	for _, tt := range limitCases() {
		t.Run(tt.name, func(t *testing.T) {
			if !tt.atInScale {
				assertAtLimit(t, &tt)
			}
			if !tt.overInScale {
				assertOverLimit(t, &tt)
			}
		})
	}
}

// padded is a budget file of exactly total bytes.
func padded(total int) string {
	return minimal + "#" + strings.Repeat("x", total-len(minimal)-2) + "\n"
}

// TestLoad_SizeLimit: one byte over 8 MiB is refused before the file is
// parsed. That a file of exactly 8 MiB loads is checked by make scale.
func TestLoad_SizeLimit(t *testing.T) {
	if _, err := Load(strings.NewReader(padded(maxFileBytes + 1))); err == nil || !strings.Contains(err.Error(), "8 MiB") {
		t.Errorf("a file one byte over 8 MiB: error = %v", err)
	}
}

type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

func TestLoad_WrapsReadError(t *testing.T) {
	boom := errors.New("boom")

	if _, err := Load(failingReader{boom}); !errors.Is(err, boom) {
		t.Errorf("Load() error = %v, want it to wrap %v", err, boom)
	}
}

func TestBaselineRules(t *testing.T) {
	tests := []struct {
		src  string
		want string
	}{
		{"version: 1\ndefaults: {new_labels: allow}", ""},
		{"version: 1\ndefaults: {new_labels: warn}", "new_label"},
		{"version: 1\ndefaults: {new_metrics: deny, new_labels: allow}", "new_metric"},
		{"version: 1\ngrowth: {max_series_increase_percent: 10, max_series_increase: 0}\ndefaults: {new_metrics: warn}",
			"new_metric new_label growth_max_series_increase growth_max_series_increase_percent"},
	}
	for _, tt := range tests {
		t.Run(tt.src, func(t *testing.T) {
			got := mustLoad(t, tt.src).BaselineRules()

			if got == nil || strings.Join(got, " ") != tt.want {
				t.Errorf("BaselineRules() = %#v, want %q", got, tt.want)
			}
		})
	}
}
