package budget

import (
	"bufio"
	"fmt"
	"io"
	"strings"

	"github.com/alexremn/cardinalityd/internal/output"
)

// WriteTable renders a result for a terminal or a CI log. rows caps every
// list; zero shows everything. Every line starts with fixed text: a CI
// runner reads a log line that begins with "::" as a command.
func WriteTable(w io.Writer, r Result, rows int) error {
	bw := bufio.NewWriter(w)
	fmt.Fprintf(bw, "%s: %s\n\n", strings.ToUpper(r.Result), tally(&r))
	fmt.Fprintf(bw, "Budget:   %s (version %d)\n", output.Short(r.Budget.File), r.Budget.Version)
	fmt.Fprintf(bw, "Report:   %s\n", refLine(&r.Report))
	if r.Baseline != nil {
		fmt.Fprintf(bw, "Baseline: %s\n", refLine(r.Baseline))
	}
	denied, warned, waived := split(r.Violations)
	s, vj := r.Summary, violationListing(&r)
	message := func(v Violation) string { return v.Rule + ": " + v.Message }
	section(bw, "VIOLATIONS", "violation", denied, s.Denied, vj, rows, message)
	section(bw, "WARNED", "violation", warned, s.Warned, vj, rows, message)
	section(bw, "WAIVED", "violation", waived, s.Waived, vj, rows, func(v Violation) string {
		return v.Rule + ": " + v.Message + " (waiver: " + v.WaiverReason + ")"
	})
	section(bw, "INCOMPLETE", "incomplete entry", r.Incomplete, s.Incomplete, incompleteListing(&r), rows,
		func(e Incomplete) string { return e.Kind + ": " + e.Message })
	if n := r.Summary.PreexistingFindings; n > 0 {
		fmt.Fprintf(bw, "\nPre-existing findings: %s on labels that have findings in the baseline too; they were not judged.\n",
			output.Plural(uint64(n), "finding"))
	}
	notApplied := notApplied(r.Waivers)
	section(bw, "WAIVERS NOT APPLIED", "waiver", notApplied, len(notApplied), listing{}, rows, func(w WaiverUse) string {
		status := w.Status
		if w.Status == waiverExpired {
			status += " " + w.Expires
		}
		return status + ": " + waiverSubject(&w) + " (" + w.Reason + ")"
	})
	unmatched := unmatched(r.Rules)
	section(bw, "RULES THAT MATCHED NO METRIC", "rule", unmatched, len(unmatched), listing{}, rows, output.Quote)
	section(bw, "BASELINE RULES SKIPPED (--no-baseline)", "rule", r.SkippedRules, len(r.SkippedRules), listing{}, rows,
		func(s string) string { return s })
	section(bw, "WARNINGS", "warning", r.Warnings, len(r.Warnings), listing{}, rows, func(s string) string { return s })
	return bw.Flush()
}

func refLine(ref *ReportRef) string {
	return fmt.Sprintf("%s, generated %s: %s", output.Short(ref.Source.Describe()), output.Short(ref.GeneratedAt), coverageOf(ref))
}

// section writes a heading and one "- " line per item; nothing when the
// list is empty. noun is the singular of an item, total the length of the
// whole list, which the result may list only part of (json).
func section[T any](w io.Writer, heading, noun string, items []T, total int, json listing, rows int, line func(T) string) {
	if total == 0 {
		return
	}
	shown, _ := output.FirstRows(items, rows)
	fmt.Fprintf(w, "\n%s\n", heading)
	for _, item := range shown {
		fmt.Fprintf(w, "- %s\n", output.Sanitize(line(item)))
	}
	if hidden := total - len(shown); hidden > 0 {
		fmt.Fprintln(w, hiddenLine(hidden, noun, json))
	}
}
