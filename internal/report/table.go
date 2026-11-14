package report

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/alexremn/cardinalityd/internal/output"
)

const (
	// maxNameWidth keeps one hostile or very long name from wrecking a table.
	maxNameWidth = 60
	// topValuesShown is how many top values fit on a table row; JSON has all.
	topValuesShown = 3
	maxValueWidth  = 24
	unownedLabel   = "(unowned)"
)

// WriteAnalyze renders the per-metric, per-label view. rows limits the
// metrics shown; zero shows every metric in the report.
func WriteAnalyze(w io.Writer, r Report, rows int) error {
	bw := bufio.NewWriter(w)
	writeHeader(bw, r)
	shown := r.Metrics
	if rows > 0 && len(shown) > rows {
		shown = shown[:rows]
	}
	for i := range shown {
		m := &shown[i]
		fmt.Fprintf(bw, "\n#%d %s%s  %s series (%s)  %s/month%s\n",
			i+1, name(m.Name), typeNote(m.Type), output.Count(m.Series), output.Percent(m.Share),
			output.USD(m.EstimatedMonthlyCostUSD), incompleteNote(m))
		if len(m.Labels) == 0 {
			fmt.Fprintln(bw, "(no labels)")
			continue
		}
		if err := labelTable(m).Write(bw); err != nil {
			return err
		}
	}
	writeHidden(bw, len(r.Metrics)-len(shown))
	if err := writeFooter(bw, r); err != nil {
		return err
	}
	return bw.Flush()
}

// writeHidden says how many metrics of the report a view left out, so a
// shortened view is never mistaken for the whole report.
func writeHidden(w io.Writer, hidden int) {
	if hidden > 0 {
		fmt.Fprintf(w, "\n… %s not shown; the findings below cover them too\n", output.Plural(uint64(hidden), "more metric"))
	}
}

// WriteTop renders the one-line-per-metric ranking. rows limits the ranking;
// zero shows every metric in the report.
func WriteTop(w io.Writer, r Report, rows int) error {
	bw := bufio.NewWriter(w)
	writeHeader(bw, r)
	fmt.Fprintln(bw)

	findings := map[string]int{}
	for i := range r.Findings {
		findings[r.Findings[i].Metric]++
	}
	t := output.NewTable(
		output.Column{Header: "RANK", Align: output.Right},
		output.Column{Header: "METRIC", MaxWidth: maxNameWidth},
		output.Column{Header: "SERIES", Align: output.Right},
		output.Column{Header: "SHARE", Align: output.Right},
		output.Column{Header: "COST/MONTH", Align: output.Right},
		output.Column{Header: "WORST LABEL", MaxWidth: maxNameWidth},
		output.Column{Header: "FINDINGS", Align: output.Right},
	)
	shown := r.Metrics
	if rows > 0 && len(shown) > rows {
		shown = shown[:rows]
	}
	incomplete := false
	for i := range shown {
		m := &shown[i]
		series := output.Count(m.Series)
		if !m.Complete {
			series += "*"
			incomplete = true
		}
		t.Row(strconv.Itoa(i+1), m.Name, series, output.Percent(m.Share),
			output.USD(m.EstimatedMonthlyCostUSD), worstLabel(m), strconv.Itoa(findings[m.Name]))
	}
	if err := t.Write(bw); err != nil {
		return err
	}
	if incomplete {
		fmt.Fprintln(bw, "* incomplete: the backend truncated this metric, its label statistics cover a subset")
	}
	writeHidden(bw, len(r.Metrics)-len(shown))
	if err := writeOwners(bw, r); err != nil {
		return err
	}
	if err := writeFooter(bw, r); err != nil {
		return err
	}
	return bw.Flush()
}

func writeHeader(w io.Writer, r Report) {
	backend := ""
	if r.Source.Backend != "" {
		backend = " (" + strings.TrimSpace(r.Source.Backend+" "+r.Source.BackendVersion) + ")"
	}
	fmt.Fprintf(w, "Source:   %s %s%s\n", name(r.Source.Type), name(r.Source.Target), name(backend))
	fmt.Fprintf(w, "Series:   %s total, %s analyzed in %s\n",
		output.Count(r.Summary.TotalSeries), output.Count(r.Summary.AnalyzedSeries),
		output.Plural(uint64(len(r.Metrics)), "metric"))
	fmt.Fprintf(w, "Cost:     %s/month estimated for the analyzed series (%s, price data of %s)\n",
		output.USD(r.Summary.EstimatedMonthlyCostUSD), name(r.Pricing.Provider), name(r.Pricing.DataUpdated))
	fmt.Fprintf(w, "Findings: %d\n", len(r.Findings))
}

func labelTable(m *Metric) *output.Table {
	t := output.NewTable(
		output.Column{Header: "LABEL", MaxWidth: maxNameWidth},
		output.Column{Header: "DISTINCT", Align: output.Right},
		output.Column{Header: "SERIES", Align: output.Right},
		output.Column{Header: "ENTROPY", Align: output.Right},
		output.Column{Header: "TOP VALUES"},
	)
	for i := range m.Labels {
		l := &m.Labels[i]
		t.Row(l.Name, approx(!l.DistinctValuesExact)+output.Count(l.DistinctValues), output.Count(l.Series),
			approx(!l.DistributionExact)+strconv.FormatFloat(l.EntropyScore, 'f', 2, 64), topValues(l))
	}
	return t
}

func topValues(l *Label) string {
	parts := make([]string, 0, topValuesShown+1)
	for i, v := range l.TopValues {
		if i == topValuesShown {
			parts = append(parts, "…")
			break
		}
		// Sanitise before truncating so a replaced control sequence cannot
		// push the visible text past the limit.
		value := output.Truncate(output.Sanitize(v.Value), maxValueWidth)
		parts = append(parts, fmt.Sprintf("%s (%s)", value, output.Count(v.Series)))
	}
	return strings.Join(parts, ", ")
}

func worstLabel(m *Metric) string {
	if len(m.Labels) == 0 {
		return "-"
	}
	// Labels arrive ordered by distinct values, highest first.
	l := &m.Labels[0]
	return fmt.Sprintf("%s (%s%s)", output.Truncate(output.Sanitize(l.Name), maxNameWidth-16),
		approx(!l.DistinctValuesExact), output.Count(l.DistinctValues))
}

// approx marks an estimated number.
func approx(estimated bool) string {
	if estimated {
		return "~"
	}
	return ""
}

// typeNote shows a known metric type next to the metric name.
func typeNote(typ string) string {
	if typ == "" {
		return ""
	}
	return " (" + name(typ) + ")"
}

func incompleteNote(m *Metric) string {
	if m.Complete {
		return ""
	}
	return "  [incomplete: the backend truncated this metric, its label statistics cover a subset]"
}

func writeOwners(w io.Writer, r Report) error {
	if len(r.Owners) == 0 {
		return nil
	}
	fmt.Fprintln(w, "\nBY OWNER")
	t := output.NewTable(
		output.Column{Header: "OWNER", MaxWidth: maxNameWidth},
		output.Column{Header: "SERIES", Align: output.Right},
		output.Column{Header: "SHARE", Align: output.Right},
		output.Column{Header: "COST/MONTH", Align: output.Right},
	)
	for _, o := range r.Owners {
		owner := o.Owner
		if owner == "" {
			owner = unownedLabel
		}
		t.Row(owner, output.Count(o.Series), output.Percent(o.Share), output.USD(o.EstimatedMonthlyCostUSD))
	}
	return t.Write(w)
}

func writeFooter(w io.Writer, r Report) error {
	if len(r.Findings) > 0 {
		fmt.Fprintln(w, "\nFINDINGS")
		t := output.NewTable(
			output.Column{Header: "METRIC", MaxWidth: maxNameWidth},
			output.Column{Header: "LABEL", MaxWidth: maxNameWidth},
			output.Column{Header: "FINDING"},
			output.Column{Header: "CONFIDENCE", Align: output.Right},
			output.Column{Header: "DISTINCT", Align: output.Right},
			output.Column{Header: "EXAMPLE", MaxWidth: 40},
			output.Column{Header: "FIX"},
		)
		for i := range r.Findings {
			f := &r.Findings[i]
			example := ""
			if len(f.Examples) > 0 {
				example = f.Examples[0]
			}
			t.Row(f.Metric, f.Label, f.Name, wholePercent(f.Confidence),
				approx(!f.DistinctValuesExact)+output.Count(f.DistinctValues), example, f.SuggestedFix.Action)
		}
		if err := t.Write(w); err != nil {
			return err
		}
		if hasRelabel(r.Findings) {
			fmt.Fprintln(w, "\nRun `cardinalityd fix <metric>` with the same source flags for relabel configuration.")
		} else {
			fmt.Fprintln(w, "\nWhat to change for each finding is in --format json, under suggested_fix.recommendation.")
		}
	}
	if len(r.Warnings) > 0 {
		fmt.Fprintln(w, "\nWARNINGS")
		for _, warning := range r.Warnings {
			fmt.Fprintf(w, "- %s\n", output.Sanitize(warning))
		}
	}
	return nil
}

// hasRelabel reports whether any finding comes with relabel rules, which
// is when `cardinalityd fix` has something to print.
func hasRelabel(findings []Finding) bool {
	return slices.ContainsFunc(findings, func(f Finding) bool { return len(f.SuggestedFix.Options) > 0 })
}

// wholePercent renders a confidence, which carries two decimals, as a whole
// percentage.
func wholePercent(ratio float64) string {
	return strconv.Itoa(int(math.Round(ratio*100))) + "%"
}

// name makes an untrusted string safe and short enough for a heading line.
func name(s string) string {
	return output.Truncate(output.Sanitize(s), 2*maxNameWidth)
}
