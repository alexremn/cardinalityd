package diff

import (
	"bufio"
	"fmt"
	"io"
	"strings"

	"github.com/alexremn/cardinalityd/internal/output"
)

// WriteMarkdown renders the result as GitHub-flavoured Markdown, for a job
// summary or a pull-request comment. rows limits the metrics and each list
// of findings; zero shows all of them.
//
// The names in a result come from the code under review, so every string of
// the result is written as a code span: raw, it could add links, images,
// HTML or mentions to the comment, or break its tables.
func WriteMarkdown(w io.Writer, r Result, rows int) error {
	bw := bufio.NewWriter(w)
	fmt.Fprint(bw, "## cardinalityd diff\n\n")
	for _, line := range header(r, output.MarkdownShortCode) {
		fmt.Fprintf(bw, "- **%s:** %s\n", line[0], line[1])
	}
	if !hasChanges(r) {
		fmt.Fprintf(bw, "\n%s\n", noChanges)
	}
	markdownMetrics(bw, r.Metrics, rows)
	for _, list := range findingLists(r) {
		markdownFindings(bw, list.title, list.findings, rows)
	}
	if len(r.Warnings) > 0 {
		fmt.Fprint(bw, "\n### Warnings\n\n")
		for _, warning := range r.Warnings {
			fmt.Fprintf(bw, "- %s\n", output.MarkdownCode(warning))
		}
	}
	return bw.Flush()
}

func markdownMetrics(w io.Writer, metrics []Metric, rows int) {
	if len(metrics) == 0 {
		return
	}
	fmt.Fprint(w, "\n### Metrics\n\n| Metric / label | Status | Base | Head | Delta |\n|:---|:---|---:|---:|---:|\n")
	shown, hidden := output.FirstRows(metrics, rows)
	for i := range shown {
		m := &shown[i]
		markdownRow(w, metricRow(m, output.MarkdownShortCell))
		for _, row := range labelRows(m, rows, "↳ ", output.MarkdownShortCell) {
			markdownRow(w, row)
		}
	}
	// A table ends only at a blank line: text right below would be a row.
	writeNotes(w, shown)
	output.WriteNotShown(w, hidden, "metric")
}

func markdownFindings(w io.Writer, title string, findings []Finding, rows int) {
	if len(findings) == 0 {
		return
	}
	fmt.Fprintf(w, "\n### %s\n\n| Metric | Label | Finding | Confidence | Distinct values |\n|:---|:---|:---|---:|---:|\n", title)
	shown, hidden := output.FirstRows(findings, rows)
	for i := range shown {
		markdownRow(w, findingRow(&shown[i], output.MarkdownShortCell))
	}
	output.WriteNotShown(w, hidden, "finding")
}

func markdownRow(w io.Writer, cells []string) {
	fmt.Fprintf(w, "| %s |\n", strings.Join(cells, " | "))
}
