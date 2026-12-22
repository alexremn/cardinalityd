// Package cli wires the command line to the analysis packages. It holds no
// analysis logic of its own.
package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/alexremn/cardinalityd/internal/buildinfo"
	"github.com/alexremn/cardinalityd/internal/fix"
	"github.com/alexremn/cardinalityd/internal/output"
	"github.com/alexremn/cardinalityd/internal/report"
)

// Process exit codes.
const (
	ExitOK    = 0
	ExitError = 1
	ExitUsage = 2
	// ExitIncomplete means --strict and a report, already written, with
	// warnings or incomplete metrics.
	ExitIncomplete = 3
	// ExitViolation means a check, already written, found the budget
	// violated.
	ExitViolation = 4
)

// IO is the process environment a command runs in.
type IO struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// Getenv looks up an environment variable.
	Getenv func(string) string
	// Now is the clock used to stamp reports and bound queries.
	Now func() time.Time
}

// usageError marks a mistake in how the command was invoked.
type usageError struct{ err error }

func (e usageError) Error() string { return e.err.Error() }
func (e usageError) Unwrap() error { return e.err }

func usagef(format string, args ...any) error {
	return usageError{err: fmt.Errorf(format, args...)}
}

// An error is printed with at most this many lines of at most this many
// runes each: the JSON and YAML libraries echo the offending input, such as
// a number literal of millions of digits.
const (
	maxErrorLines = 50
	maxErrorRunes = 2_000
)

// printError writes an error, one "error: " line per line of it. Errors
// can quote text received from a server or read from a file, so each line
// is shortened before it is sanitized, and never reaches the terminal raw.
func printError(w io.Writer, err error) {
	lines := strings.Split(err.Error(), "\n")
	shown, hidden := output.FirstRows(lines, maxErrorLines)
	for _, line := range shown {
		fmt.Fprintf(w, "error: %s\n", output.Sanitize(output.Truncate(line, maxErrorRunes)))
	}
	if hidden > 0 {
		fmt.Fprintf(w, "error: … %s\n", output.Plural(uint64(hidden), "more line"))
	}
}

// exitError fails a command, whose output has been written, with an exit
// code of its own.
type exitError struct {
	code int
	msg  string
}

func (e exitError) Error() string { return e.msg }

// incompleteError fails a --strict run whose output has been written.
type incompleteError struct{ warnings, incomplete uint64 }

func (e incompleteError) Error() string {
	var parts []string
	if e.warnings > 0 {
		parts = append(parts, output.Plural(e.warnings, "warning"))
	}
	if e.incomplete > 0 {
		parts = append(parts, output.Plural(e.incomplete, "incomplete metric"))
	}
	return "--strict: the report has " + strings.Join(parts, " and ")
}

// Execute runs the command line and returns the process exit code.
func Execute(ctx context.Context, args []string, streams IO) int {
	root := newRoot(streams)
	// A nil slice would make cobra fall back to os.Args.
	root.SetArgs(append([]string{}, args...))
	err := root.ExecuteContext(ctx)
	if err == nil {
		return ExitOK
	}
	printError(streams.Stderr, err)
	var incomplete incompleteError
	if errors.As(err, &incomplete) {
		return ExitIncomplete
	}
	var exit exitError
	if errors.As(err, &exit) {
		return exit.code
	}
	var usage usageError
	if errors.As(err, &usage) {
		fmt.Fprintln(streams.Stderr, "Run 'cardinalityd --help' for usage.")
		return ExitUsage
	}
	return ExitError
}

func newRoot(streams IO) *cobra.Command {
	root := &cobra.Command{
		Use:   "cardinalityd",
		Short: "Find the metrics and labels that drive time series cardinality",
		Long: `cardinalityd analyses the cardinality of Prometheus, OpenMetrics and
OpenTelemetry metrics.

It reads series from an exposition (a /metrics endpoint, a file or stdin),
from the HTTP API of a Prometheus-compatible backend, or from OTLP JSON (a
file such as the OpenTelemetry Collector's file exporter writes, or stdin).
It reports per metric its series, and per label the distinct values, top
values and entropy, with an estimated cost and the labels whose values look
unbounded.

The reports can gate a pull request or guard production: diff compares two
of them, such as those of the base and the head commit; check judges one
against a budget file and exits with code 4 when the budget is violated;
budget init writes a starter budget from a report.`,
		Version:       buildinfo.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          usageArgs(cobra.NoArgs),
		RunE:          func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	root.SetIn(streams.Stdin)
	root.SetOut(streams.Stdout)
	root.SetErr(streams.Stderr)
	root.SetVersionTemplate("cardinalityd " + buildinfo.Describe() + "\n")
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageError{err: err} })
	root.AddCommand(newAnalyze(streams), newTop(streams), newFix(streams), newDiff(streams), newCheck(streams), newBudget(streams))
	return root
}

// defaultRows is how many entries of each list the table and Markdown
// formats show: enough to act on, few enough for a log or a pull-request
// comment. JSON has all of them.
const defaultRows = 50

// checkOutput refuses a --format the command does not offer and a negative
// --limit.
func checkOutput(format string, formats []string, rows int) error {
	if !slices.Contains(formats, format) {
		last := len(formats) - 1
		return usagef("unknown --format %q: use %s or %s", format, strings.Join(formats[:last], ", "), formats[last])
	}
	if rows < 0 {
		return usagef("--limit must not be negative")
	}
	return nil
}

// checkOneStdin refuses - (stdin) for both of two arguments, named by names.
func checkOneStdin(a, b, names string) error {
	if a == stdinArg && b == stdinArg {
		return usagef("only one of %s can be - (stdin)", names)
	}
	return nil
}

// fileError reports that the file a command argument names could not be
// read. It names the file once: an *fs.PathError would name it again.
func fileError(what, path string, err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		err = pathErr.Err
	}
	return fmt.Errorf("read %s %q: %w", what, path, err)
}

// printWarnings puts warnings where they are seen when stdout carries data
// for a program rather than a table for a person.
func printWarnings(w io.Writer, warnings []string) {
	for _, warning := range warnings {
		fmt.Fprintf(w, "warning: %s\n", output.Sanitize(warning))
	}
}

// writeReportJSON prints r's warnings to stderr and writes r as JSON. A
// document larger than limit, the most check, diff and budget init read,
// gets a warning of its own first. It returns the warnings written.
func writeReportJSON(stdout, stderr io.Writer, r report.Report, limit int) ([]string, error) {
	var buf bytes.Buffer
	if err := output.WriteJSON(&buf, r); err != nil {
		return r.Warnings, err
	}
	if buf.Len() > limit {
		r.Warnings = append(slices.Clip(r.Warnings), fmt.Sprintf(
			"this report is larger than %d MiB, the most check, diff and budget init read; lower --top-k or --limit",
			limit>>20))
		buf.Reset()
		if err := output.WriteJSON(&buf, r); err != nil {
			return r.Warnings, err
		}
	}
	printWarnings(stderr, r.Warnings)
	if _, err := stdout.Write(buf.Bytes()); err != nil {
		return r.Warnings, fmt.Errorf("write JSON: %w", err)
	}
	return r.Warnings, nil
}

// strictly applies --strict once the output is written: a report with
// warnings or incomplete metrics becomes an incompleteError. A failed write
// is returned as it is.
func (o *options) strictly(written error, warnings []string, metrics []report.Metric) error {
	if written != nil || !o.strict {
		return written
	}
	var incomplete uint64
	for i := range metrics {
		if !metrics[i].Complete {
			incomplete++
		}
	}
	if len(warnings) == 0 && incomplete == 0 {
		return nil
	}
	return incompleteError{warnings: uint64(len(warnings)), incomplete: incomplete}
}

// usageArgs makes argument-count mistakes exit with the usage code.
func usageArgs(check cobra.PositionalArgs) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := check(cmd, args); err != nil {
			return usageError{err: err}
		}
		return nil
	}
}

const sourceExamples = `  # A /metrics endpoint, a file, or stdin
  cardinalityd %[1]s --source scrape --target http://localhost:9100/metrics
  curl -s http://localhost:9100/metrics | cardinalityd %[1]s --source scrape --target -

  # Prometheus, Thanos Query or VictoriaMetrics
  cardinalityd %[1]s --source prom-api --target http://localhost:9090

  # Grafana Mimir or Cortex: a tenant, and on a backend that cannot rank
  # metrics by size, --metric or --limit 0
  cardinalityd %[1]s --source prom-api --target http://mimir:9009/prometheus --header "X-Scope-OrgID: team-a"
  cardinalityd %[1]s --source prom-api --target http://cortex:9009/prometheus --header "X-Scope-OrgID: team-a" --limit 0

  # OpenTelemetry metrics, as the Collector's file exporter writes them
  cardinalityd %[1]s --source otlp --target metrics.jsonl`

func newAnalyze(streams IO) *cobra.Command {
	o := &options{}
	cmd := &cobra.Command{
		Use:     "analyze --source scrape|prom-api|otlp --target TARGET",
		Short:   "Report series, labels, distinct values, top values and entropy per metric",
		Example: fmt.Sprintf(sourceExamples, "analyze"),
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			r, err := o.run(cmd, streams)
			if err != nil {
				return err
			}
			if o.format == formatJSON {
				warnings, err := writeReportJSON(streams.Stdout, streams.Stderr, r, report.MaxFileBytes)
				return o.strictly(err, warnings, r.Metrics)
			}
			return o.strictly(report.WriteAnalyze(streams.Stdout, r, o.rows(true)), r.Warnings, r.Metrics)
		},
	}
	o.register(cmd.Flags(), true)
	return cmd
}

func newTop(streams IO) *cobra.Command {
	o := &options{}
	cmd := &cobra.Command{
		Use:     "top --source scrape|prom-api|otlp --target TARGET",
		Short:   "Rank the worst offenders by series and estimated cost",
		Example: fmt.Sprintf(sourceExamples, "top"),
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			r, err := o.run(cmd, streams)
			if err != nil {
				return err
			}
			if o.format == formatJSON {
				warnings, err := writeReportJSON(streams.Stdout, streams.Stderr, r, report.MaxFileBytes)
				return o.strictly(err, warnings, r.Metrics)
			}
			return o.strictly(report.WriteTop(streams.Stdout, r, o.rows(false)), r.Warnings, r.Metrics)
		},
	}
	o.register(cmd.Flags(), true)
	return cmd
}

func newFix(streams IO) *cobra.Command {
	// The report fix builds on still prices its series, with the default.
	o := &options{format: formatTable, printsRelabel: true, pricing: defaultPricing}
	cmd := &cobra.Command{
		Use:   "fix METRIC --source scrape|prom-api --target TARGET",
		Short: "Suggest relabel configuration for the findings on one metric",
		Long: `Prints a metric_relabel_configs fragment for every finding on the metric,
with the alternatives commented out.

Read the caveats in the output: removing or rewriting a label merges series,
and Prometheus does not aggregate merged samples. The findings and their fixes
are also part of 'analyze --format json'.

Relabel rules are Prometheus configuration, so fix does not take --source
otlp; 'analyze --source otlp --format json' has each finding's
recommendation.`,
		Example: `  cardinalityd fix http_requests_total --source prom-api --target http://localhost:9090`,
		Args:    usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			metric := args[0]
			if metric == "" {
				return usagef("the metric name must not be empty")
			}
			o.metrics = []string{metric}
			r, err := o.run(cmd, streams)
			if err != nil {
				return err
			}
			warnings := slices.Clone(r.Warnings)
			if len(r.Metrics) == 1 && !r.Metrics[0].Complete {
				warnings = append(warnings, fmt.Sprintf(
					"metric %q is incomplete: only part of it was analysed (some of its series or labels), "+
						"so findings may be missing", metric))
			}
			printWarnings(streams.Stderr, warnings)
			return o.strictly(fix.WriteYAML(streams.Stdout, metric, report.Suggestions(r, metric)), warnings, r.Metrics)
		},
	}
	o.register(cmd.Flags(), false)
	return cmd
}
