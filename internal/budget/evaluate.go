package budget

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/alexremn/cardinalityd/internal/diff"
	"github.com/alexremn/cardinalityd/internal/glob"
	"github.com/alexremn/cardinalityd/internal/output"
	"github.com/alexremn/cardinalityd/internal/report"
)

// ctxCheckEvery is how many metrics are judged between checks of the
// context.
const ctxCheckEvery = 1024

// Input is everything Evaluate needs.
type Input struct {
	ToolVersion string
	Now         time.Time
	BudgetFile  string // as given on the command line, for display
	Budget      *Budget
	Report      report.Report
	Baseline    *report.Report // nil: the rules relative to a baseline are skipped
}

type labelKey struct{ metric, label string }

type evaluation struct {
	in         Input
	b          *Budget
	violations *bounded[Violation]
	incomplete *bounded[Incomplete]
	waivers    *waiverIndex
	// seq numbers the violations and incomplete entries as they are found.
	seq     int
	matched []int
	// ruleIndex and ignoredLabel remember, per name, the rule that governs a
	// metric and whether ignore_labels matches a label: a name is matched
	// against the patterns once, however often the report repeats it.
	ruleIndex    map[string]int
	ignoredLabel map[string]bool
	// patternMatches counts the wildcard patterns names were matched
	// against: the cost of finding the rules, which tests check.
	patternMatches int
	summary        Summary
	// missingOwners are owners of the budget the report does not have.
	missingOwners []string
	// shared counts the metric names the report and the baseline both have.
	shared int
	// labelsSeen and labelsJudged count the labels of the checked metrics,
	// and those of them that ignore_labels leaves to the rules.
	labelsSeen, labelsJudged int
}

// Evaluate checks a report, and a baseline when given, against the budget.
// It is deterministic for a given input. It returns an error for inputs that
// cannot be judged and for a cancelled context.
func Evaluate(ctx context.Context, in Input) (Result, error) {
	e, err := judge(ctx, in)
	if err != nil {
		return Result{}, err
	}
	return e.finish(), nil
}

// judge runs every rule and returns the evaluation, ready to finish.
func judge(ctx context.Context, in Input) (*evaluation, error) {
	shared := 0
	if in.Baseline != nil {
		var err error
		if shared, err = sharedMetrics(ctx, in.Baseline.Metrics, in.Report.Metrics); err != nil {
			return nil, err
		}
	}
	if err := judgeable(&in, shared); err != nil {
		return nil, err
	}
	e := &evaluation{
		shared:       shared,
		in:           in,
		b:            in.Budget,
		violations:   &bounded[Violation]{limit: maxListedViolations, compare: compareViolations},
		incomplete:   &bounded[Incomplete]{limit: maxListedIncomplete, compare: compareIncomplete},
		waivers:      newWaiverIndex(in.Budget.waivers, in.Now),
		matched:      make([]int, len(in.Budget.rules)),
		ruleIndex:    make(map[string]int, len(in.Report.Metrics)),
		ignoredLabel: map[string]bool{},
	}
	if err := e.judgeMetrics(ctx); err != nil {
		return nil, err
	}
	if err := e.judgeFindings(ctx); err != nil {
		return nil, err
	}
	if in.Baseline != nil {
		if err := e.judgeBaseline(ctx); err != nil {
			return nil, err
		}
		e.judgeGrowth()
	}
	e.judgeTotals()
	if err := e.judgeOwners(ctx); err != nil {
		return nil, err
	}
	return e, nil
}

// judgeable refuses the inputs whose check would be meaningless. shared is
// the number of metric names the baseline and the report both have.
func judgeable(in *Input, shared int) error {
	r, b := &in.Report, in.Budget
	if len(r.Metrics) == 0 {
		return errors.New("the report has no metrics, so there is nothing to check: make sure the service ran and " +
			"exposed its metrics when the report was taken")
	}
	if base := in.Baseline; base != nil {
		if len(base.Metrics) == 0 {
			return errors.New("the baseline has no metrics, so every metric and label would count as new: take the " +
				"baseline from the base commit the same way as the report, or pass --no-baseline")
		}
		if base.Source.Type != r.Source.Type {
			return fmt.Errorf("the baseline and the report were read from different kinds of source (%s and %s), whose "+
				"series counts differ: take both reports from the same kind of source", output.Quote(base.Source.Type), output.Quote(r.Source.Type))
		}
		if shared == 0 {
			// Every metric would be new, and so no label could be.
			return errors.New("the baseline and the report have no metric in common, so they do not describe the same " +
				"service or one capture failed: take both reports from the same service, the same way, or pass " +
				"--no-baseline when the change replaces every metric")
		}
	}
	if b.hasCostCap() && b.pricing != r.Pricing.Provider {
		return fmt.Errorf("the budget's cost caps are in %s prices but the report was priced with %s: build the report "+
			"with the pricing provider %s, or change pricing in the budget", output.Quote(b.pricing), output.Quote(r.Pricing.Provider), output.Quote(b.pricing))
	}
	if len(b.owners) > 0 && len(r.Owners) == 0 {
		return errors.New("the budget has owners but the report has no owners: owners need a report built with --teams " +
			"from series the tool received itself, which VictoriaMetrics and Mimir's cardinality API do not provide; " +
			"build the report with --teams, or remove owners from the budget")
	}
	return nil
}

// add waives, counts and keeps a violation. Only the first violations in
// result order are kept, but every one is counted.
func (e *evaluation) add(v Violation) {
	e.waivers.apply(&v)
	switch {
	case v.Waived:
		e.summary.Waived++
	case v.Level == Deny:
		e.summary.Denied++
	default:
		e.summary.Warned++
	}
	e.seq++
	v.seq = e.seq
	e.violations.add(v)
}

func (e *evaluation) addIncomplete(entry Incomplete) {
	e.seq++
	entry.seq = e.seq
	e.incomplete.add(entry)
}

func (e *evaluation) judgeMetrics(ctx context.Context) error {
	for i := range e.in.Report.Metrics {
		if err := stopped(ctx, i); err != nil {
			return err
		}
		m := &e.in.Report.Metrics[i]
		var rl *rule
		if j := e.ruleIndexOf(m.Name); j >= 0 {
			e.matched[j]++
			rl = &e.b.rules[j]
		}
		if rl != nil && rl.ignore {
			e.summary.MetricsIgnored++
			continue
		}
		e.summary.MetricsChecked++
		e.judgeMetric(m, rl)
	}
	return nil
}

func (e *evaluation) judgeMetric(m *report.Metric, rl *rule) {
	if !m.Complete {
		e.addIncomplete(Incomplete{Kind: incompleteMetric, Metric: m.Name, Message: fmt.Sprintf(
			"metric %s was only partly analysed (some of its series or labels), so its caps and findings were judged on part of it",
			output.Quote(m.Name))})
	}
	if c := e.seriesCap(rl); c.set && m.Series > c.value {
		e.add(capViolation(ruleMaxSeries, m.Series, c.value, Violation{Metric: m.Name},
			fmt.Sprintf("metric %s has %s series, more than the cap of %s", output.Quote(m.Name), output.Count(m.Series), output.Count(c.value))))
	}
	for j := range m.Labels {
		l := &m.Labels[j]
		e.labelsSeen++
		if e.labelIgnored(l.Name) {
			continue
		}
		e.labelsJudged++
		if c := e.labelCap(rl, l.Name); c.set && l.DistinctValues > c.value {
			e.add(capViolation(ruleMaxLabelValues, l.DistinctValues, c.value, Violation{Metric: m.Name, Label: l.Name},
				fmt.Sprintf("label %s of metric %s has %s%s distinct values, more than the cap of %s", output.Quote(l.Name), output.Quote(m.Name),
					about(l.DistinctValuesExact), output.Count(l.DistinctValues), output.Count(c.value))))
		}
		if rl == nil || rl.allowed == nil {
			continue
		}
		if _, ok := rl.allowed[l.Name]; !ok {
			e.add(Violation{Rule: ruleLabelNotAllowed, Level: Deny, Metric: m.Name, Label: l.Name, Message: fmt.Sprintf(
				"label %s of metric %s is not one of the labels the rule %s allows", output.Quote(l.Name), output.Quote(m.Name), output.Quote(rl.match))})
		}
	}
}

func (e *evaluation) judgeFindings(ctx context.Context) error {
	if e.b.findings == Allow {
		return nil
	}
	preexisting := map[labelKey]bool{}
	if base := e.in.Baseline; base != nil {
		for i := range base.Findings {
			if err := stopped(ctx, i); err != nil {
				return err
			}
			if f := &base.Findings[i]; f.Confidence >= e.b.minConfidence {
				preexisting[labelKey{f.Metric, f.Label}] = true
			}
		}
	}
	// The findings are judged as the report lists them, not per metric, so
	// that a finding on a metric the report does not list is judged too.
	for i := range e.in.Report.Findings {
		if err := stopped(ctx, i); err != nil {
			return err
		}
		f := &e.in.Report.Findings[i]
		if f.Confidence < e.b.minConfidence || e.labelIgnored(f.Label) {
			continue
		}
		if rl := e.ruleOf(f.Metric); rl != nil && rl.ignore {
			continue
		}
		if preexisting[labelKey{f.Metric, f.Label}] {
			e.summary.PreexistingFindings++
			e.waivers.countPreexisting(f.Metric, f.Label)
			continue
		}
		confidence := f.Confidence
		e.add(Violation{Rule: ruleFinding, Level: e.b.findings, Metric: f.Metric, Label: f.Label, Finding: f.Name,
			Confidence: &confidence, Message: fmt.Sprintf("label %s of metric %s looks unbounded: the %s heuristic flags it with %s confidence",
				output.Quote(f.Label), output.Quote(f.Metric), output.Quote(f.Name), percent(confidence*100))})
	}
	return nil
}

func (e *evaluation) judgeBaseline(ctx context.Context) error {
	base := e.in.Baseline
	partial := base.Summary.AnalyzedSeries < base.Summary.TotalSeries
	complete := make(map[string]bool, len(base.Metrics))
	for i := range base.Metrics {
		if err := stopped(ctx, i); err != nil {
			return err
		}
		complete[base.Metrics[i].Name] = base.Metrics[i].Complete
	}
	d := diff.Compare(e.in.ToolVersion, *base, e.in.Report)
	for i := range d.Metrics {
		if err := stopped(ctx, i); err != nil {
			return err
		}
		m := &d.Metrics[i]
		rl := e.ruleOf(m.Name)
		if rl != nil && rl.ignore {
			continue
		}
		switch m.Status {
		case diff.Added:
			e.newMetric(m.Name, rl, partial)
		case diff.Changed:
			for _, l := range m.Labels {
				if l.Status == diff.Added {
					e.newLabel(m.Name, l.Name, rl, complete[m.Name])
				}
			}
		}
	}
	return nil
}

// newMetric judges a metric the baseline lacks. Writing a metric into the
// budget by its name is the review the rule asks for; a rule written for a
// family of metrics must not approve its future members.
func (e *evaluation) newMetric(name string, rl *rule, partialBaseline bool) {
	if e.b.newMetrics == Allow || (rl != nil && rl.isLiteral) {
		return
	}
	if partialBaseline {
		e.addIncomplete(Incomplete{Kind: incompleteBaseline, Rule: ruleNewMetric, Metric: name, Message: fmt.Sprintf(
			"metric %s is not in the baseline, which analysed only part of its series, so it may not be new", output.Quote(name))})
		return
	}
	e.add(Violation{Rule: ruleNewMetric, Level: e.b.newMetrics, Metric: name,
		Message: fmt.Sprintf("metric %s is new: the baseline does not have it", output.Quote(name))})
}

// newLabel judges a label added to a metric the baseline has. A label named
// in the metric's rule is budgeted; with an allowed list, any other label
// already violates label_not_allowed.
func (e *evaluation) newLabel(metric, label string, rl *rule, completeInBaseline bool) {
	if e.b.newLabels == Allow || e.labelIgnored(label) {
		return
	}
	if rl != nil {
		if _, named := rl.maxValues[label]; named || rl.allowed != nil {
			return
		}
	}
	if !completeInBaseline {
		e.addIncomplete(Incomplete{Kind: incompleteBaseline, Rule: ruleNewLabel, Metric: metric, Label: label,
			Message: fmt.Sprintf("label %s of metric %s is not in the baseline, which analysed only part of the metric, so it may not be new",
				output.Quote(label), output.Quote(metric))})
		return
	}
	e.add(Violation{Rule: ruleNewLabel, Level: e.b.newLabels, Metric: metric, Label: label,
		Message: fmt.Sprintf("label %s of metric %s is new: the baseline has the metric without it", output.Quote(label), output.Quote(metric))})
}

func (e *evaluation) judgeGrowth() {
	base, head := e.in.Baseline.Summary.TotalSeries, e.in.Report.Summary.TotalSeries
	if head <= base {
		return
	}
	increase := head - base
	if c := e.b.growthIncrease; c.set && increase > c.value {
		e.add(capViolation(ruleGrowthMaxIncrease, increase, c.value, Violation{}, fmt.Sprintf(
			"the report has %s more series than the baseline's %s, more than the cap of %s",
			output.Count(increase), output.Count(base), output.Count(c.value))))
	}
	c := e.b.growthPercent
	if !c.set {
		return
	}
	limit := c.value
	if base == 0 {
		e.add(Violation{Rule: ruleGrowthMaxPercent, Level: Deny, Limit: &limit, Message: fmt.Sprintf(
			"the report has %s series and the baseline had no series, so the increase exceeds any cap in percent, such as %s",
			output.Count(head), percentText(limit))})
		return
	}
	if p := float64(increase) * 100 / float64(base); p > limit {
		actual := roundUpAbove(p, limit)
		e.add(Violation{Rule: ruleGrowthMaxPercent, Level: Deny, Actual: &actual, Limit: &limit, Message: fmt.Sprintf(
			"the report has %s more series than the baseline's %s, an increase of %s, more than the cap of %s",
			output.Count(increase), output.Count(base), percentText(actual), percentText(limit))})
	}
}

func (e *evaluation) judgeTotals() {
	s := e.in.Report.Summary
	if c := e.b.totalMaxSeries; c.set && s.TotalSeries > c.value {
		e.add(capViolation(ruleTotalMaxSeries, s.TotalSeries, c.value, Violation{}, fmt.Sprintf(
			"the report has %s series in total, more than the cap of %s", output.Count(s.TotalSeries), output.Count(c.value))))
	}
	if c := e.b.totalMaxCost; c.set {
		if cost, _ := totalCost(&e.in.Report); cost > c.value {
			actual, limit := cost, c.value
			a, l := usdPair(actual, limit)
			e.add(Violation{Rule: ruleTotalMaxCost, Level: Deny, Actual: &actual, Limit: &limit, Message: fmt.Sprintf(
				"the estimated total cost is %s a month, more than the cap of %s", a, l)})
		}
	}
}

func (e *evaluation) judgeOwners(ctx context.Context) error {
	if len(e.b.owners) == 0 {
		return nil
	}
	// A report lists each owner once; should one be listed twice, the sum
	// is judged rather than either part.
	series, cost := map[string]uint64{}, map[string]float64{}
	for i, o := range e.in.Report.Owners {
		if err := stopped(ctx, i); err != nil {
			return err
		}
		series[o.Owner] = addSaturating(series[o.Owner], o.Series)
		cost[o.Owner] = addMoney(cost[o.Owner], o.EstimatedMonthlyCostUSD)
	}
	for i := range e.b.owners {
		o := &e.b.owners[i]
		n, ok := series[o.Owner]
		if !ok {
			e.missingOwners = append(e.missingOwners, o.Owner)
			continue
		}
		if c := o.MaxSeries; c.set && n > c.value {
			e.add(capViolation(ruleOwnerMaxSeries, n, c.value, Violation{Owner: o.Owner}, fmt.Sprintf(
				"owner %s has %s series, more than the cap of %s", output.Quote(o.Owner), output.Count(n), output.Count(c.value))))
		}
		if c := o.MaxMonthlyCostUSD; c.set && cost[o.Owner] > c.value {
			actual, limit := cost[o.Owner], c.value
			a, l := usdPair(actual, limit)
			e.add(Violation{Rule: ruleOwnerMaxCost, Level: Deny, Owner: o.Owner, Actual: &actual, Limit: &limit, Message: fmt.Sprintf(
				"owner %s costs an estimated %s a month, more than the cap of %s", output.Quote(o.Owner), a, l)})
		}
	}
	return nil
}

// sharedMetrics counts the names of head's metrics that base also has.
func sharedMetrics(ctx context.Context, base, head []report.Metric) (int, error) {
	names := make(map[string]struct{}, len(base))
	for i := range base {
		if err := stopped(ctx, i); err != nil {
			return 0, err
		}
		names[base[i].Name] = struct{}{}
	}
	n := 0
	for i := range head {
		if err := stopped(ctx, i); err != nil {
			return 0, err
		}
		if _, ok := names[head[i].Name]; ok {
			n++
		}
	}
	return n, nil
}

// stopped returns an error once the context is done. It asks every
// ctxCheckEvery items of a loop over report data.
func stopped(ctx context.Context, i int) error {
	if i%ctxCheckEvery != 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("check the report: %w", err)
	}
	return nil
}

// ruleIndexOf returns the index of the rule that governs a metric, or -1.
func (e *evaluation) ruleIndexOf(name string) int {
	i, seen := e.ruleIndex[name]
	if !seen {
		var matched int
		i, matched = e.b.lookup(name)
		e.patternMatches += matched
		e.ruleIndex[name] = i
	}
	return i
}

// ruleOf returns the rule that governs a metric, or nil.
func (e *evaluation) ruleOf(name string) *rule {
	if i := e.ruleIndexOf(name); i >= 0 {
		return &e.b.rules[i]
	}
	return nil
}

func (e *evaluation) seriesCap(rl *rule) count {
	if rl != nil && rl.maxSeries.set {
		return rl.maxSeries
	}
	return e.b.maxSeries
}

func (e *evaluation) labelCap(rl *rule, label string) count {
	if rl != nil {
		if c, ok := rl.maxValues[label]; ok {
			return c
		}
	}
	return e.b.maxLabelValues
}

// labelIgnored reports a label of defaults.ignore_labels. Label names repeat
// across metrics, so each is matched against the patterns once.
func (e *evaluation) labelIgnored(label string) bool {
	ignored, seen := e.ignoredLabel[label]
	if !seen {
		ignored = slices.ContainsFunc(e.b.ignoreLabels, func(p glob.Pattern) bool { return p.Match(label) })
		e.ignoredLabel[label] = ignored
	}
	return ignored
}

func capViolation(rule string, actual, limit uint64, subject Violation, message string) Violation {
	a, l := float64(actual), float64(limit)
	subject.Rule, subject.Level, subject.Actual, subject.Limit, subject.Message = rule, Deny, &a, &l, message
	return subject
}
