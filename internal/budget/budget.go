// Package budget reads cardinality budget files, checks reports against
// them, renders the results and writes starter budgets.
//
// The budget file and the JSON form of Result are public contracts: Result
// is described by schema/check.v1.schema.json. Adding a field keeps
// SchemaVersion; removing, renaming or retyping one bumps it.
package budget

import (
	"fmt"
	"io"

	"github.com/alexremn/cardinalityd/internal/glob"
	"github.com/alexremn/cardinalityd/internal/strictyaml"
)

// Limits of the budget file, each an error when exceeded.
const (
	maxFileBytes   = 8 << 20
	maxRules       = 20_000
	maxWaivers     = 20_000
	maxOwners      = 10_000
	maxListEntries = 1_000
	// Every metric that no literal rule governs is matched against each
	// wildcard rule, and every label against each ignore_labels pattern.
	maxWildcardRules  = 1_000
	maxIgnorePatterns = 100
	// maxPatternStars bounds what matching one name against a pattern costs:
	// each part between two stars is searched for in the rest of the name.
	maxPatternStars = 16
	maxNameBytes    = 1_024
	maxReasonBytes  = 1_024
)

// Rule identifiers, in the order the rules are documented and reported.
const (
	ruleMaxSeries         = "max_series"
	ruleMaxLabelValues    = "max_label_values"
	ruleLabelNotAllowed   = "label_not_allowed"
	ruleFinding           = "finding"
	ruleNewMetric         = "new_metric"
	ruleNewLabel          = "new_label"
	ruleTotalMaxSeries    = "total_max_series"
	ruleTotalMaxCost      = "total_max_monthly_cost_usd"
	ruleOwnerMaxSeries    = "owner_max_series"
	ruleOwnerMaxCost      = "owner_max_monthly_cost_usd"
	ruleGrowthMaxIncrease = "growth_max_series_increase"
	ruleGrowthMaxPercent  = "growth_max_series_increase_percent"
)

// Budget is a validated budget file.
type Budget struct {
	pricing        string
	maxSeries      count
	maxLabelValues count
	// minConfidence is 0 when the file sets none: every finding counts.
	minConfidence                   float64
	findings, newMetrics, newLabels string
	ignoreLabels                    []glob.Pattern

	totalMaxSeries count
	totalMaxCost   amount
	rules          []rule
	// literal maps the match of each rule without '*' to the rule's index;
	// wildcards lists the other rules' indexes, ascending.
	literal   map[string]int
	wildcards []int

	owners         []ownerDoc
	growthIncrease count
	growthPercent  amount
	waivers        []waiver
}

type rule struct {
	match     string
	pattern   glob.Pattern
	isLiteral bool
	ignore    bool
	maxSeries count
	// allowed is nil when the rule does not restrict the labels.
	allowed   map[string]struct{}
	maxValues labelCaps
}

type waiver struct {
	metric   string
	label    string
	hasLabel bool
	reason   string
	expires  date
}

// The documents the file decodes into. Fields of the scalar types record
// whether they were set; a pointer is nil when its key is absent.
type fileDoc struct {
	Version  count       `yaml:"version"`
	Pricing  *string     `yaml:"pricing"`
	Defaults defaultsDoc `yaml:"defaults"`
	Total    totalDoc    `yaml:"total"`
	Metrics  []ruleDoc   `yaml:"metrics"`
	Owners   []ownerDoc  `yaml:"owners"`
	Growth   growthDoc   `yaml:"growth"`
	Waivers  []waiverDoc `yaml:"waivers"`
}

type defaultsDoc struct {
	MaxSeries      count    `yaml:"max_series"`
	MaxLabelValues count    `yaml:"max_label_values"`
	Findings       mode     `yaml:"findings"`
	MinConfidence  amount   `yaml:"min_confidence"`
	NewMetrics     mode     `yaml:"new_metrics"`
	NewLabels      mode     `yaml:"new_labels"`
	IgnoreLabels   []string `yaml:"ignore_labels"`
}

type totalDoc struct {
	MaxSeries         count  `yaml:"max_series"`
	MaxMonthlyCostUSD amount `yaml:"max_monthly_cost_usd"`
}

type ruleDoc struct {
	Match     string     `yaml:"match"`
	Ignore    flag       `yaml:"ignore"`
	MaxSeries count      `yaml:"max_series"`
	Labels    *labelsDoc `yaml:"labels"`
}

type labelsDoc struct {
	Allowed   *[]string `yaml:"allowed"`
	MaxValues labelCaps `yaml:"max_values"`
}

type ownerDoc struct {
	Owner             string `yaml:"owner"`
	MaxSeries         count  `yaml:"max_series"`
	MaxMonthlyCostUSD amount `yaml:"max_monthly_cost_usd"`
}

type growthDoc struct {
	MaxSeriesIncreasePercent amount `yaml:"max_series_increase_percent"`
	MaxSeriesIncrease        count  `yaml:"max_series_increase"`
}

type waiverDoc struct {
	Metric  string  `yaml:"metric"`
	Label   *string `yaml:"label"`
	Reason  string  `yaml:"reason"`
	Expires date    `yaml:"expires"`
}

// Load reads and validates a budget file of at most 8 MiB.
func Load(r io.Reader) (*Budget, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read budget: %w", err)
	}
	if len(data) > maxFileBytes {
		return nil, limitErr{fmt.Sprintf("the budget file exceeds %d MiB", maxFileBytes>>20)}
	}
	if err := checkTree(data); err != nil {
		return nil, err
	}
	var doc fileDoc
	if err := strictyaml.Decode(data, &doc); err != nil {
		return nil, err
	}
	return compile(&doc)
}

// BaselineRules returns the identifiers of the rules that need a baseline
// and are switched on, in the order they are documented; empty when none.
func (b *Budget) BaselineRules() []string {
	out := []string{}
	if b.newMetrics != Allow {
		out = append(out, ruleNewMetric)
	}
	if b.newLabels != Allow {
		out = append(out, ruleNewLabel)
	}
	if b.growthIncrease.set {
		out = append(out, ruleGrowthMaxIncrease)
	}
	if b.growthPercent.set {
		out = append(out, ruleGrowthMaxPercent)
	}
	return out
}

// ruleFor returns the index of the first rule whose match matches name, or
// -1. Only the wildcard rules before the literal one, if any, are scanned.
func (b *Budget) ruleFor(name string) int {
	i, _ := b.lookup(name)
	return i
}

// lookup is ruleFor, and also says how many wildcard patterns it matched
// the name against: what a lookup costs.
func (b *Budget) lookup(name string) (index, matched int) {
	limit, ok := b.literal[name]
	if !ok {
		limit = len(b.rules)
	}
	for _, i := range b.wildcards {
		if i >= limit {
			break
		}
		matched++
		if b.rules[i].pattern.Match(name) {
			return i, matched
		}
	}
	if ok {
		return limit, matched
	}
	return -1, matched
}

// hasCostCap reports whether any cap is in money, which needs pricing.
func (b *Budget) hasCostCap() bool {
	if b.totalMaxCost.set {
		return true
	}
	for i := range b.owners {
		if b.owners[i].MaxMonthlyCostUSD.set {
			return true
		}
	}
	return false
}
