package budget

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

var (
	countKeys  = []string{"version", "max_series", "max_label_values", "max_series_increase"}
	amountKeys = []string{"min_confidence", "max_monthly_cost_usd", "max_series_increase_percent"}
	modeKeys   = []string{"findings", "new_metrics", "new_labels"}
)

func FuzzLoad(f *testing.F) {
	example, err := os.ReadFile("../../examples/cardinality-budget.yaml")
	if err != nil {
		f.Fatal(err)
	}
	seeds := []string{
		string(example), minimal, "",
		"version: 1\ndefaults: {max_series: 1.0, min_confidence: 5e-1}\n",
		"version: 1\ndefaults: {max_series: 010, findings: Deny}\n",
		"version: 1\nmetrics: [{match: a, labels: {allowed: }}]\n",
		"version: 1\nmetrics: [{match: \"a*\", ignore: true}, {match: a, labels: {allowed: [], max_values: {x: 1}}}]\n",
		"version: 1\nwaivers: [{metric: m, label: l, reason: r, expires: 2027-02-30}]\n",
		"version: 1\npricing: x\nowners: [{owner: o, max_monthly_cost_usd: 0.01}]\n",
		"version: 1\ntotal: &t {max_series: 1}\ngrowth: *t\n",
		"version: 1\ngrowth: {max_series_increase: -1, max_series_increase_percent: .inf}\n",
		"version: 1\ndefaults: {ignore_labels: [\"*\", ~]}\n",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		b, err := Load(strings.NewReader(src))
		if err != nil {
			return
		}
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(src), &doc); err != nil {
			t.Fatalf("accepted a file the parser refuses: %v", err)
		}
		assertWritten(t, doc.Content[0], "")
		if root := doc.Content[0]; !slices.ContainsFunc(root.Content, func(n *yaml.Node) bool { return n.Value == "version" }) {
			t.Fatal("accepted a file without version")
		}
		assertBudget(t, b)
	})
}

// assertWritten checks how every accepted scalar is written.
func assertWritten(t *testing.T, n *yaml.Node, key string) {
	t.Helper()
	if n.Kind == yaml.AliasNode || n.Style&yaml.TaggedStyle != 0 || n.ShortTag() == "!!null" || n.ShortTag() == "!!merge" {
		t.Fatalf("accepted an alias, tag, null or merge key at line %d", n.Line)
	}
	if n.Kind == yaml.ScalarNode {
		assertScalar(t, n, key)
		return
	}
	for i, c := range n.Content {
		switch {
		case n.Kind != yaml.MappingNode:
			assertWritten(t, c, "")
		case i%2 == 0:
			assertWritten(t, c, "")
		case key == "max_values":
			assertWritten(t, c, "max_series") // a cap per label is a count
		default:
			assertWritten(t, c, n.Content[i-1].Value)
		}
	}
}

func assertScalar(t *testing.T, n *yaml.Node, key string) {
	t.Helper()
	text := n.Value
	switch {
	case slices.Contains(countKeys, key):
		if n.Style != 0 || n.ShortTag() != tagInt || !countText.MatchString(text) {
			t.Fatalf("accepted the count %q at line %d", text, n.Line)
		}
	case slices.Contains(amountKeys, key):
		if n.Style != 0 || !amountText.MatchString(text) {
			t.Fatalf("accepted the amount %q at line %d", text, n.Line)
		}
	case slices.Contains(modeKeys, key):
		if !slices.Contains([]string{Deny, Warn, Allow}, text) {
			t.Fatalf("accepted the mode %q at line %d", text, n.Line)
		}
	case key == "expires":
		if _, err := time.Parse(time.DateOnly, text); err != nil || !dateText.MatchString(text) {
			t.Fatalf("accepted the date %q at line %d", text, n.Line)
		}
	case key == "ignore":
		if n.Style != 0 || n.ShortTag() != tagBool {
			t.Fatalf("accepted the flag %q at line %d", text, n.Line)
		}
	}
}

// assertBudget checks the rules of the key table on what Load returned.
func assertBudget(t *testing.T, b *Budget) {
	t.Helper()
	if b.hasCostCap() && b.pricing == "" {
		t.Fatalf("a cost cap without pricing")
	}
	for _, c := range []count{b.maxSeries, b.maxLabelValues, b.totalMaxSeries} {
		if c.set && c.value < 1 {
			t.Fatalf("a cap of %d", c.value)
		}
	}
	if b.minConfidence < 0 || b.minConfidence >= 1 || (b.totalMaxCost.set && b.totalMaxCost.value <= 0) {
		t.Fatalf("min_confidence %v, total cost cap %v", b.minConfidence, b.totalMaxCost)
	}
	for _, l := range []string{b.findings, b.newMetrics, b.newLabels} {
		if !slices.Contains([]string{Deny, Warn, Allow}, l) {
			t.Fatalf("level %q", l)
		}
	}
	assertRules(t, b)
	for _, o := range b.owners {
		if o.Owner == "" || (!o.MaxSeries.set && !o.MaxMonthlyCostUSD.set) || (o.MaxSeries.set && o.MaxSeries.value < 1) ||
			(o.MaxMonthlyCostUSD.set && o.MaxMonthlyCostUSD.value <= 0) {
			t.Fatalf("owner %+v", o)
		}
	}
	for _, w := range b.waivers {
		if w.metric == "" || len(w.metric) > maxNameBytes || (w.hasLabel && w.label == "") ||
			strings.TrimSpace(w.reason) == "" || len(w.reason) > maxReasonBytes {
			t.Fatalf("waiver %+v", w)
		}
	}
}

func assertRules(t *testing.T, b *Budget) {
	t.Helper()
	if len(b.rules) > maxRules || len(b.waivers) > maxWaivers || len(b.owners) > maxOwners || len(b.ignoreLabels) > maxIgnorePatterns ||
		len(b.wildcards) > maxWildcardRules {
		t.Fatalf("%d rules, %d waivers, %d owners, %d ignored labels", len(b.rules), len(b.waivers), len(b.owners), len(b.ignoreLabels))
	}
	seen := map[string]bool{}
	for i, r := range b.rules {
		if r.match == "" || len(r.match) > maxNameBytes || seen[r.match] || (r.ignore && (r.maxSeries.set || r.allowed != nil || r.maxValues != nil)) {
			t.Fatalf("rule %d: %+v", i, r)
		}
		seen[r.match] = true
		if strings.Count(r.match, "*") > maxPatternStars {
			t.Fatalf("rule %d: %q has more than %d *", i, r.match, maxPatternStars)
		}
		if got := b.ruleFor(r.match); got > i {
			t.Fatalf("rule %d does not govern its own match %q: rule %d does", i, r.match, got)
		}
		if len(r.allowed) > maxListEntries || len(r.maxValues) > maxListEntries {
			t.Fatalf("rule %d: %d allowed, %d caps", i, len(r.allowed), len(r.maxValues))
		}
		for label, c := range r.maxValues {
			if label == "" || c.value < 1 {
				t.Fatalf("rule %d: max_values[%q] = %d", i, label, c.value)
			}
		}
		if _, ok := r.allowed[""]; ok {
			t.Fatalf("rule %d allows an empty label name", i)
		}
	}
}
