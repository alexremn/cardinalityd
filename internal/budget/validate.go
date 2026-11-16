package budget

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/alexremn/cardinalityd/internal/glob"
	"github.com/alexremn/cardinalityd/internal/output"
)

// compile checks the rules the decoder cannot and builds the Budget. Every
// error names the place in the file.
func compile(doc *fileDoc) (*Budget, error) {
	b := &Budget{}
	steps := []func(*fileDoc) error{b.compileDefaults, b.compileTotals, b.compileRules, b.compileOwners, b.compileWaivers, b.compilePricing}
	for _, step := range steps {
		if err := step(doc); err != nil {
			return nil, err
		}
	}
	return b, nil
}

func (b *Budget) compileDefaults(doc *fileDoc) error {
	d := &doc.Defaults
	if err := atLeastOne("defaults.max_series", d.MaxSeries); err != nil {
		return err
	}
	if err := atLeastOne("defaults.max_label_values", d.MaxLabelValues); err != nil {
		return err
	}
	if c := d.MinConfidence; c.set && !(c.value > 0 && c.value < 1) {
		return errors.New("defaults.min_confidence: must be above 0 and below 1")
	}
	if n := len(d.IgnoreLabels); n > maxIgnorePatterns {
		return limitError("defaults.ignore_labels", uint64(n), "patterns", maxIgnorePatterns)
	}
	if err := checkNames("defaults.ignore_labels", d.IgnoreLabels); err != nil {
		return err
	}
	for i, p := range d.IgnoreLabels {
		if err := checkStars(fmt.Sprintf("defaults.ignore_labels[%d]", i), p); err != nil {
			return err
		}
	}
	b.maxSeries, b.maxLabelValues, b.minConfidence = d.MaxSeries, d.MaxLabelValues, d.MinConfidence.value
	b.findings = level(d.Findings, Deny)
	b.newMetrics = level(d.NewMetrics, Allow)
	b.newLabels = level(d.NewLabels, Deny)
	for _, p := range d.IgnoreLabels {
		b.ignoreLabels = append(b.ignoreLabels, glob.Compile(p))
	}
	return nil
}

func (b *Budget) compileTotals(doc *fileDoc) error {
	if err := atLeastOne("total.max_series", doc.Total.MaxSeries); err != nil {
		return err
	}
	if err := aboveZero("total.max_monthly_cost_usd", doc.Total.MaxMonthlyCostUSD); err != nil {
		return err
	}
	b.totalMaxSeries, b.totalMaxCost = doc.Total.MaxSeries, doc.Total.MaxMonthlyCostUSD
	b.growthIncrease, b.growthPercent = doc.Growth.MaxSeriesIncrease, doc.Growth.MaxSeriesIncreasePercent
	return nil
}

func (b *Budget) compileRules(doc *fileDoc) error {
	if n := len(doc.Metrics); n > maxRules {
		return limitError("metrics", uint64(n), "rules", maxRules)
	}
	wildcards := 0
	for i := range doc.Metrics {
		if strings.Contains(doc.Metrics[i].Match, "*") {
			wildcards++
		}
	}
	if wildcards > maxWildcardRules {
		return limitError("metrics", uint64(wildcards), "rules whose match contains *", maxWildcardRules)
	}
	b.rules = make([]rule, 0, len(doc.Metrics))
	b.literal = map[string]int{}
	first := make(map[string]int, len(doc.Metrics))
	for i := range doc.Metrics {
		d := &doc.Metrics[i]
		path := fmt.Sprintf("metrics[%d]", i)
		r, err := b.compileRule(d, path, doc.Defaults.IgnoreLabels)
		if err != nil {
			return err
		}
		if j, dup := first[d.Match]; dup {
			return fmt.Errorf("%s.match: %s is also the match of metrics[%d], so this rule could never apply", path, output.Quote(d.Match), j)
		}
		first[d.Match] = i
		if r.isLiteral {
			b.literal[r.match] = i
		} else {
			b.wildcards = append(b.wildcards, i)
		}
		b.rules = append(b.rules, r)
	}
	return nil
}

// compileRule compiles one metrics rule; ignoreTexts are the patterns of
// defaults.ignore_labels as written, for messages.
func (b *Budget) compileRule(d *ruleDoc, path string, ignoreTexts []string) (rule, error) {
	if d.Match == "" || len(d.Match) > maxNameBytes {
		return rule{}, fmt.Errorf("%s.match: is required, 1 to %s bytes long", path, output.Count(maxNameBytes))
	}
	if err := checkStars(path+".match", d.Match); err != nil {
		return rule{}, err
	}
	if d.Ignore.value && (d.MaxSeries.set || d.Labels != nil) {
		return rule{}, fmt.Errorf("%s: ignore: true cannot be combined with max_series or labels", path)
	}
	if err := atLeastOne(path+".max_series", d.MaxSeries); err != nil {
		return rule{}, err
	}
	r := rule{match: d.Match, pattern: glob.Compile(d.Match), ignore: d.Ignore.value, maxSeries: d.MaxSeries}
	r.isLiteral = r.pattern.IsLiteral()
	if d.Labels == nil {
		return r, nil
	}
	if a := d.Labels.Allowed; a != nil {
		if err := checkNames(path+".labels.allowed", *a); err != nil {
			return rule{}, err
		}
		r.allowed = make(map[string]struct{}, len(*a))
		for i, name := range *a {
			if err := b.notIgnored(fmt.Sprintf("%s.labels.allowed[%d]", path, i), name, ignoreTexts); err != nil {
				return rule{}, err
			}
			r.allowed[name] = struct{}{}
		}
	}
	values := d.Labels.MaxValues
	if len(values) > maxListEntries {
		return rule{}, limitError(path+".labels.max_values", uint64(len(values)), "entries", maxListEntries)
	}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		at := fmt.Sprintf("%s.labels.max_values[%s]", path, output.Quote(name))
		if err := checkName(at, name); err != nil {
			return rule{}, err
		}
		if err := atLeastOne(at, values[name]); err != nil {
			return rule{}, err
		}
		if err := b.notIgnored(at, name, ignoreTexts); err != nil {
			return rule{}, err
		}
	}
	r.maxValues = values
	return r, nil
}

// notIgnored refuses a label a rule names that defaults.ignore_labels also
// matches: no rule judges an ignored label, so the entry could never apply.
func (b *Budget) notIgnored(path, label string, ignoreTexts []string) error {
	for i, p := range b.ignoreLabels {
		if p.Match(label) {
			return fmt.Errorf("%s: label %s is also matched by defaults.ignore_labels[%d] (%s), so this entry could never apply",
				path, output.Quote(label), i, output.Quote(ignoreTexts[i]))
		}
	}
	return nil
}

func (b *Budget) compileOwners(doc *fileDoc) error {
	if n := len(doc.Owners); n > maxOwners {
		return limitError("owners", uint64(n), "owners", maxOwners)
	}
	seen := make(map[string]struct{}, len(doc.Owners))
	for i := range doc.Owners {
		o := &doc.Owners[i]
		path := fmt.Sprintf("owners[%d]", i)
		if o.Owner == "" {
			return fmt.Errorf("%s.owner: is required", path)
		}
		if err := checkName(path+".owner", o.Owner); err != nil {
			return err
		}
		if _, dup := seen[o.Owner]; dup {
			return fmt.Errorf("%s.owner: %s is listed twice", path, output.Quote(o.Owner))
		}
		seen[o.Owner] = struct{}{}
		if !o.MaxSeries.set && !o.MaxMonthlyCostUSD.set {
			return fmt.Errorf("%s: needs max_series, max_monthly_cost_usd or both", path)
		}
		if err := atLeastOne(path+".max_series", o.MaxSeries); err != nil {
			return err
		}
		if err := aboveZero(path+".max_monthly_cost_usd", o.MaxMonthlyCostUSD); err != nil {
			return err
		}
	}
	b.owners = doc.Owners
	return nil
}

func (b *Budget) compileWaivers(doc *fileDoc) error {
	if n := len(doc.Waivers); n > maxWaivers {
		return limitError("waivers", uint64(n), "waivers", maxWaivers)
	}
	b.waivers = make([]waiver, 0, len(doc.Waivers))
	for i := range doc.Waivers {
		d := &doc.Waivers[i]
		path := fmt.Sprintf("waivers[%d]", i)
		switch {
		case d.Metric == "" || len(d.Metric) > maxNameBytes:
			return fmt.Errorf("%s.metric: is required, 1 to %s bytes long, the exact name of a metric", path, output.Count(maxNameBytes))
		case d.Label != nil && *d.Label == "":
			return fmt.Errorf("%s.label: must not be empty when given", path)
		case d.Label != nil && len(*d.Label) > maxNameBytes:
			return checkName(path+".label", *d.Label)
		case d.Reason == "":
			return fmt.Errorf("%s.reason: is required: say why the violation is accepted", path)
		case strings.TrimSpace(d.Reason) == "":
			return fmt.Errorf("%s.reason: must not be blank: say why the violation is accepted", path)
		case len(d.Reason) > maxReasonBytes:
			return fmt.Errorf("%s.reason: is %s bytes long, more than the limit of %s", path, output.Count(uint64(len(d.Reason))),
				output.Count(maxReasonBytes))
		}
		w := waiver{metric: d.Metric, reason: d.Reason, expires: d.Expires}
		if d.Label != nil {
			w.label, w.hasLabel = *d.Label, true
		}
		b.waivers = append(b.waivers, w)
	}
	return nil
}

func (b *Budget) compilePricing(doc *fileDoc) error {
	switch {
	case doc.Pricing != nil && *doc.Pricing == "":
		return errors.New("pricing: must not be empty when given")
	case doc.Pricing != nil:
		b.pricing = *doc.Pricing
	case b.hasCostCap():
		return errors.New("pricing: is required with a max_monthly_cost_usd cap: name the provider the reports are priced with, such as selfhosted")
	}
	return nil
}

// checkNames refuses an over-long list and empty, over-long and repeated
// names.
func checkNames(path string, names []string) error {
	if len(names) > maxListEntries {
		return limitError(path, uint64(len(names)), "entries", maxListEntries)
	}
	seen := make(map[string]struct{}, len(names))
	for i, name := range names {
		at := fmt.Sprintf("%s[%d]", path, i)
		if err := checkName(at, name); err != nil {
			return err
		}
		if _, dup := seen[name]; dup {
			return fmt.Errorf("%s: %s is listed twice", at, output.Quote(name))
		}
		seen[name] = struct{}{}
	}
	return nil
}

// checkStars refuses a pattern with more '*' than maxPatternStars.
func checkStars(path, pattern string) error {
	if n := strings.Count(pattern, "*"); n > maxPatternStars {
		return fmt.Errorf("%s: has %d *, more than the limit of %d", path, n, maxPatternStars)
	}
	return nil
}

// checkName refuses an empty name and one longer than a report may hold.
func checkName(path, name string) error {
	switch {
	case name == "":
		return fmt.Errorf("%s: must not be empty: a name is 1 to %s bytes long", path, output.Count(maxNameBytes))
	case len(name) > maxNameBytes:
		return fmt.Errorf("%s: is %s bytes long, more than the limit of %s", path, output.Count(uint64(len(name))), output.Count(maxNameBytes))
	}
	return nil
}

func atLeastOne(path string, c count) error {
	if c.set && c.value < 1 {
		return fmt.Errorf("%s: must be at least 1", path)
	}
	return nil
}

func aboveZero(path string, a amount) error {
	if a.set && a.value <= 0 {
		return fmt.Errorf("%s: must be above 0", path)
	}
	return nil
}

// limitErr is a budget that breaks a limit of the file format rather than
// one of its rules: a starter budget then has to cover fewer metrics.
type limitErr struct{ msg string }

func (e limitErr) Error() string { return e.msg }

func limitError(path string, n uint64, what string, limit uint64) error {
	return limitErr{fmt.Sprintf("%s: %s %s exceed the limit of %s", path, output.Count(n), what, output.Count(limit))}
}

func level(m mode, fallback string) string {
	if m == "" {
		return fallback
	}
	return string(m)
}
