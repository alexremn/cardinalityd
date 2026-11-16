package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/alexremn/cardinalityd/internal/budget"
)

const (
	defaultHeadroom = 20
	maxHeadroom     = 1000
)

func newBudget(streams IO) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "budget",
		Short: "Work with cardinality budget files",
		Long: `A budget file says how large the metrics of a service may be: caps on series,
distinct label values and cost, which labels a metric may have, and which
findings are accepted. 'cardinalityd check' checks a report against it.`,
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(newBudgetInit(streams))
	return cmd
}

func newBudgetInit(streams IO) *cobra.Command {
	var reportArg string
	var headroom int
	cmd := &cobra.Command{
		Use:   "init --report FILE|- [--headroom PERCENT]",
		Short: "Write a starter budget for a report to stdout",
		Long: `Writes a starter budget to stdout: the sizes the report has today plus headroom
as caps, a rule with the labels of each metric, and a waiver with a
placeholder reason for each label with findings. 'cardinalityd check' passes
the report with it. Review it before relying on it: the caps of a report with
warnings or incomplete metrics may be too low, and every waiver needs a real
reason.`,
		Example: `  cardinalityd analyze --source scrape --target http://localhost:8080/metrics --format json > report.json
  cardinalityd budget init --report report.json > cardinality-budget.yaml
  cardinalityd check --budget cardinality-budget.yaml --report report.json --no-baseline`,
		Args: usageArgs(cobra.NoArgs),
		RunE: func(_ *cobra.Command, _ []string) error {
			if reportArg == "" {
				return usagef("--report is required")
			}
			if headroom < 0 || headroom > maxHeadroom {
				return usagef("--headroom must be between 0 and %d", maxHeadroom)
			}
			r, err := readReport(reportArg, streams.Stdin)
			if err != nil {
				return err
			}
			doc, warnings, err := budget.Init(r, uint64(headroom))
			if err != nil {
				return err
			}
			printWarnings(streams.Stderr, warnings)
			if _, err := streams.Stdout.Write(doc); err != nil {
				return fmt.Errorf("write the starter budget: %w", err)
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&reportArg, "report", "", "report, as 'analyze --format json' writes it, or - for stdin (required)")
	f.IntVar(&headroom, "headroom", defaultHeadroom, "percent added to every cap, 0 to 1000")
	return cmd
}
