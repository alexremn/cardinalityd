package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/alexremn/cardinalityd/internal/budget"
	"github.com/alexremn/cardinalityd/internal/buildinfo"
	"github.com/alexremn/cardinalityd/internal/output"
	"github.com/alexremn/cardinalityd/internal/report"
)

const formatGitHub = "github"

type checkOptions struct {
	budget, report, baseline string
	noBaseline, strict       bool
	format                   string
	rows                     int
}

func newCheck(streams IO) *cobra.Command {
	o := &checkOptions{}
	cmd := &cobra.Command{
		Use:   "check --budget FILE --report FILE|- [--baseline FILE|- | --no-baseline]",
		Short: "Check a report against a cardinality budget file and fail when it is exceeded",
		Long: `Checks a report that 'analyze --format json' wrote against a budget file:
caps on the series of each metric, the distinct values of each label, the
total series and cost and the series and cost of each owner; the labels
outside a rule's allowed list; the findings; and, against a baseline report
such as one of the base commit of a pull request, new metrics, new labels and
growth.

The report and the baseline are files, or - for stdin (one of the two). A
budget with rules relative to a baseline needs --baseline, or --no-baseline
to skip those rules; the default new_labels: deny is such a rule.

check reads nothing else. Its output is written first; then it exits with 0
within budget, 4 when the budget is violated, 3 with --strict when the check
passed but something could not be judged or there are warnings, 2 on a usage
error, and 1 when a file cannot be read or is not valid, or the inputs cannot
be judged together.`,
		Example: `  # A pull request: reports of the base and the head commit, then the check
  cardinalityd analyze --source scrape --target http://localhost:8080/metrics --format json > base.json
  cardinalityd analyze --source scrape --target http://localhost:8080/metrics --format json > head.json
  cardinalityd check --budget cardinality-budget.yaml --report head.json --baseline base.json

  # The same as annotations of a GitHub Actions step, and as its job summary
  cardinalityd check --budget cardinality-budget.yaml --report head.json --baseline base.json --format github
  cardinalityd check --budget cardinality-budget.yaml --report head.json --baseline base.json \
    --format markdown >> "$GITHUB_STEP_SUMMARY"

  # A nightly guard of production, without a baseline
  cardinalityd analyze --source prom-api --target http://prometheus:9090 --format json |
    cardinalityd check --budget cardinality-budget.yaml --report - --no-baseline`,
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error { return o.run(cmd.Context(), streams) },
	}
	f := cmd.Flags()
	f.StringVar(&o.budget, "budget", "", "budget file (required)")
	f.StringVar(&o.report, "report", "", "report to check, as 'analyze --format json' writes it, or - for stdin (required)")
	f.StringVar(&o.baseline, "baseline", "", "report to compare with, such as one of the base commit, or - for stdin")
	f.BoolVar(&o.noBaseline, "no-baseline", false, "skip the rules relative to a baseline; the result lists them")
	f.StringVar(&o.format, "format", formatTable, "output format: table, json, markdown or github")
	f.IntVar(&o.rows, flagLimit, defaultRows,
		"entries of each list that table, markdown and github show; 0 for all. json is not cut by this flag")
	f.BoolVar(&o.strict, "strict", false,
		"after the output, exit with code 3 if the check passed with incomplete entries or warnings")
	return cmd
}

func (o *checkOptions) run(ctx context.Context, streams IO) error {
	if err := o.validate(); err != nil {
		return err
	}
	b, err := loadBudget(o.budget)
	if err != nil {
		return err
	}
	if rules := b.BaselineRules(); len(rules) > 0 && o.baseline == "" && !o.noBaseline {
		return usagef("the budget has rules relative to a baseline (%s): pass --baseline with a report of the base, "+
			"or --no-baseline to skip them", strings.Join(rules, ", "))
	}
	head, err := readReport(o.report, streams.Stdin)
	if err != nil {
		return err
	}
	var base *report.Report
	if o.baseline != "" {
		r, err := readReport(o.baseline, streams.Stdin)
		if err != nil {
			return err
		}
		base = &r
	}
	res, err := budget.Evaluate(ctx, budget.Input{
		ToolVersion: buildinfo.Version,
		Now:         streams.Now(),
		BudgetFile:  o.budget,
		Budget:      b,
		Report:      head,
		Baseline:    base,
	})
	if err != nil {
		return err
	}
	if err := o.write(streams, res); err != nil {
		return err
	}
	return o.verdict(res)
}

func (o *checkOptions) validate() error {
	switch {
	case o.budget == "":
		return usagef("--budget is required")
	case o.report == "":
		return usagef("--report is required")
	}
	if err := checkOutput(o.format, []string{formatTable, formatJSON, formatMarkdown, formatGitHub}, o.rows); err != nil {
		return err
	}
	if err := checkOneStdin(o.report, o.baseline, "--report and --baseline"); err != nil {
		return err
	}
	switch {
	case o.baseline != "" && o.noBaseline:
		return usagef("--baseline and --no-baseline exclude each other")
	case o.baseline != "" && sameFile(o.report, o.baseline):
		return usagef("--report and --baseline name the same file %q: the baseline must be a report of the base", o.baseline)
	}
	return nil
}

// sameFile reports two arguments that name one file, by path or by inode.
func sameFile(a, b string) bool {
	if a == stdinArg || b == stdinArg {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	sa, errA := os.Stat(a)
	sb, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(sa, sb)
}

func loadBudget(path string) (*budget.Budget, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fileError("budget", path, err)
	}
	defer f.Close()
	b, err := budget.Load(f)
	if err != nil {
		return nil, fileError("budget", path, err)
	}
	return b, nil
}

func (o *checkOptions) write(streams IO, r budget.Result) error {
	switch o.format {
	case formatJSON:
		printWarnings(streams.Stderr, r.Warnings)
		return output.WriteJSON(streams.Stdout, r)
	case formatGitHub:
		printWarnings(streams.Stderr, r.Warnings)
		return budget.WriteGitHub(streams.Stdout, r, o.rows)
	case formatMarkdown:
		return budget.WriteMarkdown(streams.Stdout, r, o.rows)
	}
	return budget.WriteTable(streams.Stdout, r, o.rows)
}

// verdict turns a failed check into exit code 4 and, with --strict, a
// passed one with something left unjudged into exit code 3.
func (o *checkOptions) verdict(r budget.Result) error {
	if n := r.Summary.Denied; n > 0 { // exactly when the result is fail
		return exitError{code: ExitViolation, msg: "the budget is violated: " + output.Plural(uint64(n), "denied violation")}
	}
	// The summary counts the incomplete entries the result does not list too.
	if !o.strict || (r.Summary.Incomplete == 0 && len(r.Warnings) == 0) {
		return nil
	}
	var parts []string
	if n := len(r.Warnings); n > 0 {
		parts = append(parts, output.Plural(uint64(n), "warning"))
	}
	switch n := r.Summary.Incomplete; {
	case n == 1:
		parts = append(parts, "1 incomplete entry")
	case n > 1:
		parts = append(parts, output.Count(uint64(n))+" incomplete entries")
	}
	return exitError{code: ExitIncomplete, msg: "--strict: the check has " + strings.Join(parts, " and ")}
}
