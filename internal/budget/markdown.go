package budget

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/alexremn/cardinalityd/internal/output"
)

// WriteMarkdown renders a result as GitHub-flavoured Markdown, for a job
// summary or a pull-request comment. rows caps every list; zero shows
// everything. Every string from the budget or the reports is written as a
// code span, so that none of it is read as markup, a link or a mention.
func WriteMarkdown(w io.Writer, r Result, rows int) error {
	bw := bufio.NewWriter(w)
	fmt.Fprintf(bw, "## cardinalityd budget: %s\n\n%s.\n\n", strings.ToUpper(r.Result), tally(&r))
	fmt.Fprintf(bw, "- Budget: %s (version %d)\n", output.MarkdownShortCode(r.Budget.File), r.Budget.Version)
	fmt.Fprintf(bw, "- Report: %s\n", refMarkdown(&r.Report))
	if r.Baseline != nil {
		fmt.Fprintf(bw, "- Baseline: %s\n", refMarkdown(r.Baseline))
	}
	denied, warned, waived := split(r.Violations)
	s, vj := r.Summary, violationListing(&r)
	violationTable(bw, "Violations", denied, s.Denied, vj, rows, false)
	violationTable(bw, "Warned", warned, s.Warned, vj, rows, false)
	violationTable(bw, "Waived", waived, s.Waived, vj, rows, true)
	list(bw, "Incomplete", "incomplete entry", r.Incomplete, s.Incomplete, incompleteListing(&r), rows,
		func(e Incomplete) string { return e.Kind + ": " + output.MarkdownCode(e.Message) })
	if n := r.Summary.PreexistingFindings; n > 0 {
		fmt.Fprintf(bw, "\n%s on labels that have findings in the baseline too were not judged.\n",
			output.Plural(uint64(n), "pre-existing finding"))
	}
	waiverTable(bw, notApplied(r.Waivers), rows)
	unmatched := unmatched(r.Rules)
	list(bw, "Rules that matched no metric", "rule", unmatched, len(unmatched), listing{}, rows, output.MarkdownCode)
	list(bw, "Baseline rules skipped (--no-baseline)", "rule", r.SkippedRules, len(r.SkippedRules), listing{}, rows, output.MarkdownCode)
	list(bw, "Warnings", "warning", r.Warnings, len(r.Warnings), listing{}, rows, output.MarkdownCode)
	return bw.Flush()
}

func refMarkdown(ref *ReportRef) string {
	return fmt.Sprintf("%s, generated %s: %s", output.MarkdownShortCode(ref.Source.Describe()), output.MarkdownShortCode(ref.GeneratedAt),
		coverageOf(ref))
}

// violationTable writes the violations from their fields, never from their
// messages. total is how many violations the table is about, of which the
// result lists only part when json says so.
func violationTable(w io.Writer, heading string, violations []Violation, total int, json listing, rows int, withReason bool) {
	if total == 0 {
		return
	}
	shown, _ := output.FirstRows(violations, rows)
	header := "| Rule | Metric | Label | Owner | Finding | Actual | Limit |\n|---|---|---|---|---|--:|--:|"
	if withReason {
		header = "| Rule | Metric | Label | Owner | Finding | Reason |\n|---|---|---|---|---|---|"
	}
	fmt.Fprintf(w, "\n### %s\n\n%s\n", heading, header)
	for i := range shown {
		v := &shown[i]
		actual, limit := amounts(v)
		tail := actual + " | " + limit
		if withReason {
			tail = cell(v.WaiverReason)
		}
		fmt.Fprintf(w, "| %s | %s | %s | %s | %s | %s |\n", v.Rule, cell(v.Metric), cell(v.Label), cell(v.Owner), findingCell(v), tail)
	}
	writeHidden(w, total-len(shown), "violation", json)
}

func findingCell(v *Violation) string {
	if v.Finding == "" || v.Confidence == nil {
		return ""
	}
	return cell(v.Finding) + " (" + strconv.Itoa(int(math.Round(*v.Confidence*100))) + "%)"
}

func waiverTable(w io.Writer, waivers []WaiverUse, rows int) {
	if len(waivers) == 0 {
		return
	}
	shown, hidden := output.FirstRows(waivers, rows)
	fmt.Fprint(w, "\n### Waivers not applied\n\n| Status | Metric | Label | Expires | Reason |\n|---|---|---|---|---|\n")
	for _, u := range shown {
		fmt.Fprintf(w, "| %s | %s | %s | %s | %s |\n", u.Status, cell(u.Metric), cell(u.Label), u.Expires, cell(u.Reason))
	}
	output.WriteNotShown(w, hidden, "waiver")
}

// list writes a heading and one bullet per item; nothing when the list is
// empty. noun is the singular of an item, total the length of the whole
// list, which the result may list only part of (json).
func list[T any](w io.Writer, heading, noun string, items []T, total int, json listing, rows int, line func(T) string) {
	if total == 0 {
		return
	}
	shown, _ := output.FirstRows(items, rows)
	fmt.Fprintf(w, "\n### %s\n\n", heading)
	for _, item := range shown {
		fmt.Fprintf(w, "- %s\n", line(item))
	}
	writeHidden(w, total-len(shown), noun, json)
}

// writeHidden writes hiddenLine after a blank line, which also ends a
// Markdown table; nothing when nothing was left out.
func writeHidden(w io.Writer, hidden int, noun string, json listing) {
	if hidden > 0 {
		fmt.Fprintf(w, "\n%s\n", hiddenLine(hidden, noun, json))
	}
}

// cell renders a name for a table cell, shortened; an absent name stays empty.
func cell(s string) string {
	if s == "" {
		return ""
	}
	return output.MarkdownShortCell(s)
}
