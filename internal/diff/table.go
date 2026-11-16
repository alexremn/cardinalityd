package diff

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/alexremn/cardinalityd/internal/output"
)

const (
	noChanges      = "No metric, label or finding changed."
	unitsNote      = "The numbers are series for a metric and distinct values for a label; ~ marks an estimate."
	incompleteNote = "Numbers marked * are of a metric incomplete in base or head: they compare partial data."
	absent         = "-"
)

// WriteTable renders the result for a terminal. rows limits the metrics and
// each list of findings; zero shows all of them.
func WriteTable(w io.Writer, r Result, rows int) error {
	bw := bufio.NewWriter(w)
	for _, line := range header(r, output.Short) {
		fmt.Fprintf(bw, "%-10s%s\n", line[0]+":", line[1])
	}
	if !hasChanges(r) {
		fmt.Fprintf(bw, "\n%s\n", noChanges)
	}
	if err := tableMetrics(bw, r.Metrics, rows); err != nil {
		return err
	}
	for _, list := range findingLists(r) {
		if err := tableFindings(bw, list.title, list.findings, rows); err != nil {
			return err
		}
	}
	if len(r.Warnings) > 0 {
		fmt.Fprintln(bw, "\nWARNINGS")
		for _, warning := range r.Warnings {
			fmt.Fprintf(bw, "- %s\n", output.Sanitize(warning))
		}
	}
	return bw.Flush()
}

func tableMetrics(w io.Writer, metrics []Metric, rows int) error {
	if len(metrics) == 0 {
		return nil
	}
	fmt.Fprintln(w, "\nMETRICS")
	t := output.NewTable(
		output.Column{Header: "METRIC / LABEL"},
		output.Column{Header: "STATUS"},
		output.Column{Header: "BASE", Align: output.Right},
		output.Column{Header: "HEAD", Align: output.Right},
		output.Column{Header: "DELTA", Align: output.Right},
	)
	shown, hidden := output.FirstRows(metrics, rows)
	for i := range shown {
		m := &shown[i]
		t.Row(metricRow(m, output.Short)...)
		for _, row := range labelRows(m, rows, "  ", output.Short) {
			t.Row(row...)
		}
	}
	if err := t.Write(w); err != nil {
		return err
	}
	writeNotes(w, shown)
	output.WriteNotShown(w, hidden, "metric")
	return nil
}

func tableFindings(w io.Writer, title string, findings []Finding, rows int) error {
	if len(findings) == 0 {
		return nil
	}
	fmt.Fprintf(w, "\n%s\n", strings.ToUpper(title))
	t := output.NewTable(
		output.Column{Header: "METRIC"},
		output.Column{Header: "LABEL"},
		output.Column{Header: "FINDING"},
		output.Column{Header: "CONFIDENCE", Align: output.Right},
		output.Column{Header: "DISTINCT", Align: output.Right},
	)
	shown, hidden := output.FirstRows(findings, rows)
	for i := range shown {
		t.Row(findingRow(&shown[i], output.Short)...)
	}
	if err := t.Write(w); err != nil {
		return err
	}
	output.WriteNotShown(w, hidden, "finding")
	return nil
}

// The rest is shared by the table and the Markdown view. quote makes a
// string from the result safe and short for the view.

// header returns the lines both views start with: each side, then the
// summary.
func header(r Result, quote func(string) string) [][2]string {
	s := r.Summary
	return [][2]string{
		{"Base", sideText(r.Base, quote)},
		{"Head", sideText(r.Head, quote)},
		{"Change", fmt.Sprintf("%s series, %s analysed, %s/month estimated",
			signed(s.TotalSeriesDelta), signed(s.AnalyzedSeriesDelta), signedUSD(s.EstimatedMonthlyCostUSDDelta))},
		{"Metrics", fmt.Sprintf("%d changed, %d added, %d removed, %d unchanged",
			s.MetricsChanged, s.MetricsAdded, s.MetricsRemoved, s.MetricsUnchanged)},
		{"Labels", fmt.Sprintf("%d added, %d removed on the metrics both reports have", s.LabelsAdded, s.LabelsRemoved)},
		{"Findings", fmt.Sprintf("%d added, %d resolved", s.FindingsAdded, s.FindingsResolved)},
	}
}

func sideText(s Side, quote func(string) string) string {
	return fmt.Sprintf("%s, generated %s: %s series, %s analysed",
		quote(s.Source.Describe()), quote(s.GeneratedAt), output.Count(s.TotalSeries), output.Count(s.AnalyzedSeries))
}

func hasChanges(r Result) bool {
	return len(r.Metrics) > 0 || len(r.FindingsAdded) > 0 || len(r.FindingsResolved) > 0
}

type findingList struct {
	title    string
	findings []Finding
}

func findingLists(r Result) []findingList {
	return []findingList{{"Findings added", r.FindingsAdded}, {"Findings resolved", r.FindingsResolved}}
}

// metricRow returns name, status, base series, head series and delta. "-"
// stands for the side without the metric, "*" marks an incomplete one.
func metricRow(m *Metric, quote func(string) string) []string {
	mark := ""
	if !m.Complete {
		mark = "*"
	}
	return []string{quote(m.Name), quote(m.Status),
		number(m.Status != Added, "", m.BaseSeries, mark), number(m.Status != Removed, "", m.HeadSeries, mark),
		signed(m.SeriesDelta)}
}

// labelRow is metricRow for a label, with its distinct values.
func labelRow(l *Label, indent string, quote func(string) string) []string {
	approx := ""
	if !l.DistinctValuesExact {
		approx = "~"
	}
	return []string{indent + quote(l.Name), quote(l.Status),
		number(l.Status != Added, approx, l.BaseDistinctValues, ""), number(l.Status != Removed, approx, l.HeadDistinctValues, ""),
		signed(l.DistinctValuesDelta)}
}

// labelRows returns the rows of a metric's labels, at most rows of them
// unless rows is zero, and then a row saying how many more there are: one
// metric can have more labels than a job summary has room for.
func labelRows(m *Metric, rows int, indent string, quote func(string) string) [][]string {
	shown, hidden := output.FirstRows(m.Labels, rows)
	out := make([][]string, 0, len(shown)+1)
	for i := range shown {
		out = append(out, labelRow(&shown[i], indent, quote))
	}
	if hidden > 0 {
		out = append(out, []string{indent + "… " + output.Plural(uint64(hidden), "more label"), "", "", "", ""})
	}
	return out
}

func findingRow(f *Finding, quote func(string) string) []string {
	return []string{quote(f.Metric), quote(f.Label), quote(f.Name), percent(f.Confidence), output.Count(f.DistinctValues)}
}

func number(present bool, prefix string, n uint64, suffix string) string {
	if !present {
		return absent
	}
	return prefix + output.Count(n) + suffix
}

// writeNotes explains the numbers of the metrics shown.
func writeNotes(w io.Writer, shown []Metric) {
	fmt.Fprintf(w, "\n%s\n", unitsNote)
	for i := range shown {
		if !shown[i].Complete {
			fmt.Fprintln(w, incompleteNote)
			return
		}
	}
}

// signed formats a delta with its sign: +1,234, -5 or 0.
func signed(d int64) string {
	switch {
	case d > 0:
		return "+" + output.Count(uint64(d))
	case d < 0:
		// -d of MinInt64 is MinInt64 again, whose uint64 is its magnitude.
		return "-" + output.Count(uint64(-d))
	}
	return "0"
}

func signedUSD(v float64) string {
	switch {
	case v > 0:
		return "+" + output.USD(v)
	case v < 0:
		return "-" + output.USD(-v)
	}
	return output.USD(0)
}

// percent renders a confidence, which carries two decimals, as a whole
// percentage, as the report tables do.
func percent(confidence float64) string {
	return strconv.FormatFloat(math.Round(confidence*100), 'f', 0, 64) + "%"
}
