package cli

import (
	"github.com/spf13/cobra"

	"github.com/alexremn/cardinalityd/internal/buildinfo"
	"github.com/alexremn/cardinalityd/internal/diff"
	"github.com/alexremn/cardinalityd/internal/output"
)

const formatMarkdown = "markdown"

func newDiff(streams IO) *cobra.Command {
	var format string
	var rows int
	cmd := &cobra.Command{
		Use:   "diff BASE.json HEAD.json",
		Short: "Compare two reports: metrics, labels and findings added, removed or changed",
		Long: `Compares two reports that 'analyze --format json' wrote, such as those of
the base and the head commit of a pull request. For each metric it shows
whether it was added, removed or changed and how its series count changed,
for each label how its distinct values changed, and which findings were
added and which resolved.

Either report can be - for stdin. diff reads nothing else: it exits with 0
whatever changed, with 1 when a report cannot be read or is not a report,
and with 2 on a usage error.`,
		Example: `  # A pull request: analyse the service built from the base commit and from
  # the head commit, then compare the two reports
  cardinalityd analyze --source scrape --target http://localhost:8080/metrics --format json > base.json
  cardinalityd analyze --source scrape --target http://localhost:8080/metrics --format json > head.json
  cardinalityd diff base.json head.json

  # The same as a GitHub Actions job summary
  cardinalityd diff base.json head.json --format markdown >> "$GITHUB_STEP_SUMMARY"

  # The head report from stdin
  cardinalityd analyze --source otlp --target metrics.jsonl --format json | cardinalityd diff base.json -`,
		Args: usageArgs(cobra.ExactArgs(2)),
		RunE: func(_ *cobra.Command, args []string) error {
			if err := checkOneStdin(args[0], args[1], "BASE and HEAD"); err != nil {
				return err
			}
			if err := checkOutput(format, []string{formatTable, formatJSON, formatMarkdown}, rows); err != nil {
				return err
			}
			base, err := readReport(args[0], streams.Stdin)
			if err != nil {
				return err
			}
			head, err := readReport(args[1], streams.Stdin)
			if err != nil {
				return err
			}
			r := diff.Compare(buildinfo.Version, base, head)
			switch format {
			case formatJSON:
				printWarnings(streams.Stderr, r.Warnings)
				return output.WriteJSON(streams.Stdout, r)
			case formatMarkdown:
				return diff.WriteMarkdown(streams.Stdout, r, rows)
			}
			return diff.WriteTable(streams.Stdout, r, rows)
		},
	}
	f := cmd.Flags()
	f.StringVar(&format, "format", formatTable, "output format: table, json or markdown")
	f.IntVar(&rows, flagLimit, defaultRows,
		"rows of each list that table and markdown show: metrics, the labels under each metric, and each list of findings; "+
			"0 for all. json always has all")
	return cmd
}
