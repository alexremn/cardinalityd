package budget

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/bits"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/alexremn/cardinalityd/internal/output"
	"github.com/alexremn/cardinalityd/internal/report"
)

// maxListedNames is how many metrics without a rule the comment names.
const maxListedNames = 20

// The placeholder reason of a generated waiver.
const (
	reasonHead = "placeholder: the report flags this label ("
	reasonTail = "); replace this with why it is accepted"
)

// starter builds a starter budget from a report.
type starter struct {
	r        *report.Report
	headroom uint64
	// costCap is true once a cap in money is written, which needs pricing.
	costCap  bool
	warnings []string
}

// Init writes a starter budget for a report: its current sizes plus
// headroom percent, and its findings as waivers to review. It returns the
// YAML document and the warnings for stderr. The document always loads.
func Init(r report.Report, headroom uint64) (doc []byte, warnings []string, err error) {
	if len(r.Metrics) == 0 {
		return nil, nil, errors.New("the report has no metrics, so there is nothing to base a budget on")
	}
	s := &starter{r: &r, headroom: headroom}
	header := s.header()
	root := &yaml.Node{Kind: yaml.MappingNode}
	add(root, "version", countNode(1))
	defaults, total, metrics := s.defaults(), s.total(), s.metrics()
	owners := s.owners()
	if s.costCap {
		add(root, "pricing", textNode(r.Pricing.Provider))
	}
	add(root, "defaults", defaults).HeadComment = "# max_series and max_label_values are the caps of the largest metric and the largest label\n" +
		"# of the report, so a metric or label without a rule of its own may grow as large as the\n# largest one today: tighten them."
	add(root, "total", total)
	add(root, "metrics", metrics.node).HeadComment = metrics.comment
	if owners != nil {
		add(root, "owners", owners.node).HeadComment = owners.comment
	}
	if waivers := s.waivers(); len(waivers.Content) > 0 {
		add(root, "waivers", waivers).HeadComment = "# One per label with findings in the report: replace each reason, or fix the label and remove the waiver."
	}
	tree := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{root}, HeadComment: header}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(tree); err != nil {
		return nil, nil, fmt.Errorf("write the starter budget: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, nil, fmt.Errorf("write the starter budget: %w", err)
	}
	doc = output.EscapeYAML(buf.Bytes())
	if _, err := Load(bytes.NewReader(doc)); err != nil {
		var limit limitErr
		if errors.As(err, &limit) {
			return nil, nil, fmt.Errorf("the starter budget would break a limit of the budget file (%w): the report must cover fewer metrics", err)
		}
		return nil, nil, fmt.Errorf("the report cannot be written as a budget: %w", err)
	}
	return doc, s.warnings, nil
}

func (s *starter) header() string {
	r := s.r
	incomplete := 0
	for i := range r.Metrics {
		if !r.Metrics[i].Complete {
			incomplete++
		}
	}
	if len(r.Warnings) > 0 || incomplete > 0 {
		s.warnings = append(s.warnings, fmt.Sprintf("the report has %s and %s, so the caps of the starter budget may be too low",
			output.Plural(uint64(len(r.Warnings)), "warning"), output.Plural(uint64(incomplete), "incomplete metric")))
	}
	if sum := r.Summary; sum.AnalyzedSeries < sum.TotalSeries {
		s.warnings = append(s.warnings, fmt.Sprintf("the report analysed only %s of the %s series of its source, "+
			"so the defaults and caps of the starter budget describe the analysed metrics only",
			output.Count(sum.AnalyzedSeries), output.Count(sum.TotalSeries)))
	}
	return fmt.Sprintf("# Starter budget written by `cardinalityd budget init` from a %s report generated at %s,\n"+
		"# with %d%% headroom on every cap.\n# It is a starting point: review every cap, rule and waiver before relying on it.",
		output.Short(r.Source.Type), output.Short(r.GeneratedAt), s.headroom)
}

func (s *starter) defaults() *yaml.Node {
	var maxSeries, maxValues uint64
	for i := range s.r.Metrics {
		m := &s.r.Metrics[i]
		maxSeries = max(maxSeries, m.Series)
		for j := range m.Labels {
			maxValues = max(maxValues, m.Labels[j].DistinctValues)
		}
	}
	n := &yaml.Node{Kind: yaml.MappingNode}
	add(n, "max_series", countNode(s.cap(maxSeries)))
	add(n, "max_label_values", countNode(s.cap(maxValues)))
	add(n, "findings", textNode(Deny))
	add(n, "new_metrics", textNode(Allow))
	add(n, "new_labels", textNode(Deny)).FootComment = "# ignore_labels: [job, instance, pod]\n" +
		"#   Labels no rule judges. Needed when one budget serves both a scrape report and a prom-api\n" +
		"#   report, whose series also carry the labels of their targets. A rule must not name an\n" +
		"#   ignored label, so remove these labels from the rules below when you set it."
	return n
}

func (s *starter) total() *yaml.Node {
	n := &yaml.Node{Kind: yaml.MappingNode}
	add(n, "max_series", countNode(s.cap(s.r.Summary.TotalSeries)))
	if cost, _ := totalCost(s.r); cost > 0 {
		add(n, "max_monthly_cost_usd", s.money(cost))
	}
	return n
}

// part is a part of the budget with the comment above it.
type part struct {
	node    *yaml.Node
	comment string
}

func (s *starter) metrics() part {
	metrics := slices.Clone(s.r.Metrics)
	slices.SortFunc(metrics, func(a, b report.Metric) int { return strings.Compare(a.Name, b.Name) })
	out := part{node: &yaml.Node{Kind: yaml.SequenceNode}}
	var starred []string
	for i := range metrics {
		m := &metrics[i]
		if strings.Contains(m.Name, "*") {
			starred = append(starred, m.Name)
			continue
		}
		out.node.Content = append(out.node.Content, s.rule(m))
	}
	out.comment = "# One rule per metric of the report: its series, a cap per label and its labels." + s.starredComment(starred)
	return out
}

// starredComment lists the metrics that get no rule because their names
// contain *, which would act as a pattern; it adds one warning for all.
func (s *starter) starredComment(names []string) string {
	if len(names) == 0 {
		return ""
	}
	verb := "have"
	if len(names) == 1 {
		verb = "has"
	}
	s.warnings = append(s.warnings, fmt.Sprintf("%s %s no rule in the starter budget, since a name with * would act as a pattern; "+
		"the first is %s", output.Plural(uint64(len(names)), "metric"), verb, output.Quote(names[0])))
	var b strings.Builder
	b.WriteString("\n# No rule for these metrics: their names contain *, which would act as a pattern\n" +
		"# and govern other metrics, so the defaults apply to them.")
	shown, hidden := output.FirstRows(names, maxListedNames)
	for _, n := range shown {
		b.WriteString("\n#   " + output.Quote(n))
	}
	if hidden > 0 {
		fmt.Fprintf(&b, "\n#   and %d more", hidden)
	}
	return b.String()
}

func (s *starter) rule(m *report.Metric) *yaml.Node {
	n := &yaml.Node{Kind: yaml.MappingNode}
	add(n, "match", textNode(m.Name))
	add(n, "max_series", countNode(s.cap(m.Series)))
	labels := slices.Clone(m.Labels)
	slices.SortFunc(labels, func(a, b report.Label) int { return strings.Compare(a.Name, b.Name) })
	allowed := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
	values := &yaml.Node{Kind: yaml.MappingNode, Style: yaml.FlowStyle}
	for i := range labels {
		allowed.Content = append(allowed.Content, textNode(labels[i].Name))
		add(values, labels[i].Name, countNode(s.cap(labels[i].DistinctValues)))
	}
	l := &yaml.Node{Kind: yaml.MappingNode}
	if m.Complete {
		add(l, "allowed", allowed)
	} else {
		n.HeadComment = "# Incomplete in the report: its caps may be too low, and it has no allowed list, since its labels are only partly known."
	}
	if len(labels) > 0 {
		add(l, "max_values", values)
	}
	if len(l.Content) > 0 {
		add(n, "labels", l)
	}
	return n
}

// owners returns nil when the report has no owners to write.
func (s *starter) owners() *part {
	owners := slices.DeleteFunc(slices.Clone(s.r.Owners), func(o report.Owner) bool { return o.Owner == "" })
	if len(owners) == 0 {
		return nil
	}
	out := &part{node: &yaml.Node{Kind: yaml.SequenceNode}, comment: "# One entry per owner of the report."}
	if sum := s.r.Summary; sum.AnalyzedSeries < sum.TotalSeries {
		out.node.Style = yaml.FlowStyle
		out.comment = fmt.Sprintf("# The owners of the report are left out: it analysed %s of %s series, and the numbers\n"+
			"# of an owner in a partial report move with the selection of metrics.", output.Count(sum.AnalyzedSeries), output.Count(sum.TotalSeries))
		return out
	}
	slices.SortFunc(owners, func(a, b report.Owner) int { return strings.Compare(a.Owner, b.Owner) })
	for _, o := range owners {
		n := &yaml.Node{Kind: yaml.MappingNode}
		add(n, "owner", textNode(o.Owner))
		add(n, "max_series", countNode(s.cap(o.Series)))
		if o.EstimatedMonthlyCostUSD > 0 {
			add(n, "max_monthly_cost_usd", s.money(o.EstimatedMonthlyCostUSD))
		}
		out.node.Content = append(out.node.Content, n)
	}
	return out
}

func (s *starter) waivers() *yaml.Node {
	heuristics := map[labelKey]map[string]struct{}{}
	for i := range s.r.Findings {
		f := &s.r.Findings[i]
		k := labelKey{f.Metric, f.Label}
		if heuristics[k] == nil {
			heuristics[k] = map[string]struct{}{}
		}
		heuristics[k][f.Name] = struct{}{}
	}
	keys := make([]labelKey, 0, len(heuristics))
	for k := range heuristics {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b labelKey) int {
		return cmp.Or(strings.Compare(a.metric, b.metric), strings.Compare(a.label, b.label))
	})
	n := &yaml.Node{Kind: yaml.SequenceNode}
	for _, k := range keys {
		w := &yaml.Node{Kind: yaml.MappingNode}
		add(w, "metric", textNode(k.metric))
		add(w, "label", textNode(k.label))
		add(w, "reason", textNode(placeholderReason(slices.Sorted(maps.Keys(heuristics[k])))))
		n.Content = append(n.Content, w)
	}
	return n
}

// placeholderReason names as many of the heuristics as fit the limit of a
// reason, then how many more there are.
func placeholderReason(names []string) string {
	// Room for " and N more" with the largest N it can say.
	reserve := len(fmt.Sprintf(" and %d more", len(names)))
	size, listed := len(reasonHead)+len(reasonTail)+reserve, 0
	for i, n := range names {
		if i > 0 {
			size += len(", ")
		}
		if size += len(n); size > maxReasonBytes {
			break
		}
		listed++
	}
	text := strings.Join(names[:listed], ", ")
	switch rest := len(names) - listed; {
	case rest > 0 && listed == 0:
		text = output.Plural(uint64(rest), "heuristic")
	case rest > 0:
		text += fmt.Sprintf(" and %d more", rest)
	}
	return reasonHead + text + reasonTail
}

// cap is a count plus headroom.
func (s *starter) cap(n uint64) uint64 { return withHeadroom(n, s.headroom) }

// money is a cost plus headroom, rounded up to the cent.
func (s *starter) money(usd float64) *yaml.Node {
	s.costCap = true
	c := withHeadroom(centsUp(usd), s.headroom)
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: tagFloat, Value: fmt.Sprintf("%d.%02d", c/100, c%100)}
}

// withHeadroom is max(1, n + ceil(n × percent / 100)) in integer
// arithmetic, pinned at the largest count rather than wrapping.
func withHeadroom(n, percent uint64) uint64 {
	// n × percent / 100 = (n/100) × percent + (n%100) × percent / 100
	hi, whole := bits.Mul64(n/100, percent)
	sum, carry := bits.Add64(n, whole, 0)
	sum, carry2 := bits.Add64(sum, (n%100*percent+99)/100, 0)
	if hi != 0 || carry != 0 || carry2 != 0 {
		return math.MaxUint64
	}
	return max(1, sum)
}

// centsUp rounds a positive amount of dollars up to whole cents.
// ponytail: amounts beyond 2^53 cents lose precision, far beyond any bill.
func centsUp(usd float64) uint64 {
	x := math.Ceil(usd * 100)
	if x >= math.MaxUint64 {
		return math.MaxUint64
	}
	c := uint64(x)
	// usd × 100 can round below the exact product, and its ceiling then one
	// cent short.
	if float64(c)/100 < usd {
		c++
	}
	return c
}

func add(m *yaml.Node, key string, value *yaml.Node) *yaml.Node {
	k := textNode(key)
	m.Content = append(m.Content, k, value)
	return k
}

// textNode writes any name so that it reads back unchanged: the encoder
// quotes what would otherwise be read as another type, and text that
// output.EscapeYAML must escape is double-quoted, where escapes are valid.
func textNode(s string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.ScalarNode, Tag: tagStr, Value: s}
	if output.YAMLNeedsDoubleQuotes(s) {
		n.Style = yaml.DoubleQuotedStyle
	}
	return n
}

func countNode(n uint64) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: tagInt, Value: strconv.FormatUint(n, 10)}
}
