package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/alexremn/cardinalityd/internal/report"
)

// workflowCommandNames are the commands the GitHub Actions runner registers
// (actions/runner, src/Runner.Worker/ActionCommandManager.cs), compared
// without case, as the runner does.
var workflowCommandNames = map[string]bool{
	"error": true, "warning": true, "notice": true, "debug": true, "group": true, "endgroup": true,
	"add-mask": true, "add-matcher": true, "remove-matcher": true, "stop-commands": true, "echo": true,
	"set-output": true, "save-state": true, "set-env": true, "add-path": true, "internal-set-repo-path": true,
}

// logLines splits output where the runner's line reader does.
var logLines = regexp.MustCompile(`\r\n|\r|\n`)

// assertNoWorkflowCommands fails the test if a line of output is a GitHub
// Actions workflow command. It ports the two parsers of actions/runner
// (src/Runner.Common/ActionCommand.cs): TryParseV2, a line that starts with
// "::" after white space, then a command name and "::"; and TryParse, "##["
// anywhere in a line, then a command name and a later "]".
func assertNoWorkflowCommands(t *testing.T, output string) {
	t.Helper()
	for i, line := range logLines.Split(output, -1) {
		if name, ok := workflowCommand(line); ok {
			t.Errorf("line %d is the workflow command %q: %q", i+1, name, line)
		}
	}
}

func workflowCommand(line string) (string, bool) {
	if rest, ok := strings.CutPrefix(strings.TrimLeftFunc(line, unicode.IsSpace), "::"); ok {
		if end := strings.Index(rest, "::"); end >= 0 && isWorkflowCommandName(rest[:end]) {
			return rest[:end], true
		}
	}
	if start := strings.Index(line, "##["); start >= 0 {
		rest := line[start+len("##["):]
		if end := strings.IndexByte(rest, ']'); end >= 0 && isWorkflowCommandName(rest[:end]) {
			return rest[:end], true
		}
	}
	return "", false
}

// isWorkflowCommandName reads the name the way the runner does: the
// command information up to its first space.
func isWorkflowCommandName(info string) bool {
	name, _, _ := strings.Cut(info, " ")
	return workflowCommandNames[strings.ToLower(name)]
}

func TestWorkflowCommand_PortsTheRunnersParsers(t *testing.T) {
	commands := []string{
		"::error::x", "  ::add-mask::s", "\t::warning file=a.go,line=1::m", " ::notice::n", "::ERROR::x",
		"foo ##[error]x", "##[group]Run", "a ##[add-mask ]s", "x ##[stop-commands]t",
	}
	plain := []string{
		"a::error::x", "::error x", "::nope::x", "##[nope]x", "##[error", "# #[error]x",
		"�:error::x", "#�#[error]x", "",
	}
	for _, line := range commands {
		if _, ok := workflowCommand(line); !ok {
			t.Errorf("%q is a workflow command, but the port does not see one", line)
		}
	}
	for _, line := range plain {
		if name, ok := workflowCommand(line); ok {
			t.Errorf("%q is not a workflow command, but the port reads %q", line, name)
		}
	}
}

// hostileExposition has a metric, label names and label values that are
// workflow commands, and a finding on the label named like one.
func hostileExposition() string {
	var b strings.Builder
	b.WriteString("# TYPE ::error::pwned counter\n")
	for i := range 30 {
		value := "::stop-commands::t"
		if i%2 == 1 {
			value = "##[add-mask]secret"
		}
		fmt.Fprintf(&b, "::error::pwned{\"##[add-mask]secret\"=\"%08x-0000-4000-8000-%012x\",\"::stop-commands::t\"=%q} %d\n",
			i, i, value, i)
	}
	return b.String()
}

func TestOutput_NoLineIsAWorkflowCommand(t *testing.T) {
	// Arrange
	exposition := hostileExposition()
	scrape := []string{"--source", "scrape", "--target", "-"}
	dir := t.TempDir()
	base, head := filepath.Join(dir, "base.json"), filepath.Join(dir, "head.json")
	writeFile(t, base, mustRun(t, "up{job=\"a\"} 1\n", append([]string{"analyze"}, append(scrape, "--format", "json")...)...))
	writeFile(t, head, mustRun(t, exposition, append([]string{"analyze"}, append(scrape, "--format", "json")...)...))
	runs := make([][]string, 0, 13)
	runs = append(runs,
		append([]string{"analyze"}, scrape...),
		append([]string{"analyze", "--format", "json"}, scrape...),
		append([]string{"top"}, scrape...),
		append([]string{"top", "--format", "json"}, scrape...),
		append([]string{"fix", "::error::pwned"}, scrape...),
		append([]string{"analyze", "--format", "json", "--metric", "::error::pwned", "--metric", "##[add-mask]nope"}, scrape...),
		[]string{"diff", filepath.Join(dir, "##[add-mask]missing.json"), head},
	)
	for _, format := range []string{"table", "json", "markdown"} {
		runs = append(runs, []string{"diff", base, head, "--format", format}, []string{"diff", head, base, "--format", format})
	}

	for _, args := range runs {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			// Act
			got := run(t, exposition, nil, args...)

			// Assert
			want := ExitOK
			if strings.Contains(args[1], "missing") {
				want = ExitError
			}
			if got.code != want {
				t.Fatalf("exit %d, want %d; stderr %q", got.code, want, got.stderr)
			}
			if !strings.Contains(got.stdout+got.stderr, ":error::pwned") && !strings.Contains(got.stderr, "#[add-mask]missing") {
				t.Fatalf("the hostile names are not in the output:\n%s%s", got.stdout, got.stderr)
			}
			assertNoWorkflowCommands(t, got.stdout+"\n"+got.stderr)
		})
	}
}

// hostileBudget names an owner, a waiver reason, matches and an
// ignore_labels pattern like workflow commands.
const hostileBudget = `version: 1
defaults: {max_series: 1, max_label_values: 1, ignore_labels: ["::warning::*"]}
metrics:
  - match: "::error::*"
    max_series: 2
  - match: "##[group]never_*"
owners: [{owner: "##[add-mask]team", max_series: 1}]
waivers:
  - {metric: "::error::pwned", label: "##[add-mask]secret", reason: "::error::accepted ##[add-mask]r"}
  - {metric: "::notice::gone", reason: "##[endgroup] unused"}
`

// githubLine is a line --format github means to write: one of its three
// workflow commands, or the line that says how many were left out.
var githubLine = regexp.MustCompile("^(::(error|warning|notice) title=cardinalityd budget(%3A [a-z_]+)?::.*|… [0-9,]+ more violations? not shown; `--format json` has all of them)$")

func TestOutput_CheckAndBudgetInitWriteNoWorkflowCommand(t *testing.T) {
	// Arrange
	dir := filepath.Join(t.TempDir(), "##[add-mask]dir")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	teams := filepath.Join(dir, "teams.yaml")
	writeFile(t, teams, "version: 1\nrules:\n  - owner: \"##[add-mask]team\"\n    match:\n      \"::stop-commands::t\": [\"*\"]\n")
	head, base, starred := filepath.Join(dir, "head.json"), filepath.Join(dir, "base.json"), filepath.Join(dir, "starred.json")
	headDoc := mustRun(t, hostileExposition(), "analyze", "--source", "scrape", "--target", "-", "--format", "json", "--teams", teams)
	writeFile(t, head, headDoc)
	writeFile(t, base, mustRun(t, "# TYPE ::error::pwned counter\n::error::pwned{\"::stop-commands::t\"=\"a\"} 1\n",
		"analyze", "--source", "scrape", "--target", "-", "--format", "json"))
	writeFile(t, starred, strings.ReplaceAll(headDoc, `"::error::pwned"`, `"::error::pw*ned"`))
	budget := filepath.Join(dir, "::error::budget.yaml")
	writeFile(t, budget, hostileBudget)
	strictBudget := filepath.Join(dir, "##[group]strict.yaml")
	writeFile(t, strictBudget, "version: 1\ndefaults: {findings: allow, new_labels: allow}\nowners: [{owner: \"##[add-mask]absent\", max_series: 1000}]\n")
	yamlError := filepath.Join(dir, "##[error]bad.yaml")
	writeFile(t, yamlError, "version: 1\ndefaults: {max_series: \"::error::x ##[add-mask]y\"}\n")
	hidden := filepath.Join(dir, "hidden.yaml")
	writeFile(t, hidden, "version: 1\ndefaults: {ignore_labels: [\"##[add-mask]*\"]}\nmetrics: [{match: m, labels: {allowed: [\"##[add-mask]secret\"]}}]\n")
	check := []string{"check", "--budget", budget, "--report", head, "--baseline", base}
	tests := []struct {
		name string
		args []string
		code int
	}{
		{"check table", check, ExitViolation},
		{"check json", append(check[:len(check):len(check)], "--format", "json"), ExitViolation},
		{"check markdown", append(check[:len(check):len(check)], "--format", "markdown"), ExitViolation},
		{"check strict", []string{"check", "--budget", strictBudget, "--report", head, "--baseline", base, "--format", "json", "--strict"}, ExitIncomplete},
		{"check without the budget", []string{"check", "--budget", filepath.Join(dir, "##[add-mask]missing.yaml"), "--report", head}, ExitError},
		{"check with a YAML error", []string{"check", "--budget", yamlError, "--report", head}, ExitError},
		{"check with a hidden label", []string{"check", "--budget", hidden, "--report", head}, ExitError},
		{"budget init", []string{"budget", "init", "--report", starred}, ExitOK},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := run(t, "", nil, tt.args...)

			// Assert
			if got.code != tt.code {
				t.Fatalf("exit %d, want %d; stderr %q", got.code, tt.code, got.stderr)
			}
			if out := got.stdout + got.stderr; !strings.Contains(out, ":error::") && !strings.Contains(out, "#[add-mask]") {
				t.Fatalf("the hostile names are not in the output:\n%s", out)
			}
			assertNoWorkflowCommands(t, got.stdout+"\n"+got.stderr)
		})
	}
	t.Run("check github", func(t *testing.T) {
		for _, rows := range []string{"0", "1"} {
			got := run(t, "", nil, append(check[:len(check):len(check)], "--format", "github", "--limit", rows)...)

			if got.code != ExitViolation {
				t.Fatalf("exit %d, want %d; stderr %q", got.code, ExitViolation, got.stderr)
			}
			for _, line := range logLines.Split(strings.TrimSuffix(got.stdout, "\n"), -1) {
				if !githubLine.MatchString(line) {
					t.Errorf("--limit %s: a line that is not one of the intended commands: %q", rows, line)
				}
			}
			assertNoWorkflowCommands(t, got.stderr)
		}
	})
}

// rawNames carry what the sanitizer exists for: a line break, a carriage
// return, the line separators of Unicode and of ISO 8859, ESC, a bidi
// override, and the two forms of a workflow command.
var rawNames = []string{"line\nbreak", "cr\rret", "ls\u2028sep", "nel\u0085x", "esc\x1b[31m", "bidi\u202eevil", "::error::w", "a ##[error]b"}

// assertNoRawControls fails the test if output holds a character that is
// not printable, other than the line feeds that end its lines.
func assertNoRawControls(t *testing.T, output string) {
	t.Helper()
	for i, line := range strings.Split(output, "\n") {
		if strings.ContainsFunc(line, func(r rune) bool { return !unicode.IsPrint(r) }) {
			t.Errorf("line %d holds a raw control or format character: %q", i+1, line)
		}
	}
}

// escapedName is a hostile name as an escape writes it: \n, \r, \x1b, \u2028.
var escapedName = regexp.MustCompile(`\\[nr]|\\x1b|\\u(2028|0085|202e)`)

// yamlText writes s as a YAML double-quoted scalar: YAML reads Go's
// escapes \n, \r, \xHH and \uHHHH alike.
func yamlText(s string) string { return strconv.Quote(s) }

func TestOutput_HostileNamesReachNoTerminalRaw(t *testing.T) {
	// Arrange
	hostileDir, hostileFile := "dir\x1b[31m\u202e::error::d", "budget\u2028.yaml"
	dir := filepath.Join(t.TempDir(), hostileDir)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	headMetrics := make([]report.Metric, 0, len(rawNames))
	baseMetrics := make([]report.Metric, 0, len(rawNames))
	findings := make([]report.Finding, 0, len(rawNames))
	for _, n := range rawNames {
		headMetrics = append(headMetrics, report.Metric{Name: n + "_m", Series: 2, Complete: true,
			Labels: []report.Label{{Name: n, Series: 2, DistinctValues: 2, DistinctValuesExact: true, TopValues: []report.Value{}}}})
		baseMetrics = append(baseMetrics, report.Metric{Name: n + "_m", Series: 2, Complete: true, Labels: []report.Label{}})
		findings = append(findings, report.Finding{Metric: n + "_m", Label: n, Name: "uuid", Confidence: 0.9, Examples: []string{n}})
	}
	head := builtReport(headMetrics)
	head.Findings, head.Owners = findings, []report.Owner{{Owner: rawNames[1], Series: 16}}
	head.Warnings = []string{"warning " + rawNames[0] + rawNames[5]}
	headPath, basePath := filepath.Join(dir, "head.json"), filepath.Join(dir, "base.json")
	writeFile(t, headPath, readFile(t, writeReport(t, head)))
	writeFile(t, basePath, readFile(t, writeReport(t, builtReport(baseMetrics))))
	budgetPath := filepath.Join(dir, hostileFile)
	writeFile(t, budgetPath, "version: 1\ndefaults: {max_series: 1, max_label_values: 1}\nmetrics:\n"+
		"  - {match: "+yamlText(rawNames[0]+"_m")+", labels: {max_values: {"+yamlText(rawNames[0])+": 1}}}\n"+
		"owners: [{owner: "+yamlText(rawNames[1])+", max_series: 1}, {owner: "+yamlText(rawNames[2])+", max_series: 1}]\n"+
		"waivers:\n  - {metric: "+yamlText(rawNames[3]+"_m")+", label: "+yamlText(rawNames[3])+", reason: "+yamlText("reason "+rawNames[4]+rawNames[5])+"}\n"+
		"  - {metric: "+yamlText("gone "+rawNames[0])+", reason: "+yamlText("unused "+rawNames[1])+"}\n")
	bad := func(name, content string) string {
		path := filepath.Join(dir, name)
		writeFile(t, path, content)
		return path
	}
	headDoc := readFile(t, headPath)
	check := []string{"check", "--budget", budgetPath, "--report", headPath, "--baseline", basePath}
	tests := []struct {
		name  string
		stdin string
		args  []string
		code  int
	}{
		{"check table", "", check, ExitViolation},
		{"check json", "", append(check[:len(check):len(check)], "--format", "json"), ExitViolation},
		{"check markdown", "", append(check[:len(check):len(check)], "--format", "markdown"), ExitViolation},
		{"check github", "", append(check[:len(check):len(check)], "--format", "github"), ExitViolation},
		{"check from stdin", headDoc, []string{"check", "--budget", budgetPath, "--report", "-", "--baseline", basePath, "--format", "json"}, ExitViolation},
		{"diff table", "", []string{"diff", basePath, headPath}, ExitOK},
		{"diff json", "", []string{"diff", basePath, headPath, "--format", "json"}, ExitOK},
		{"diff markdown", "", []string{"diff", basePath, headPath, "--format", "markdown"}, ExitOK},
		{"budget init", "", []string{"budget", "init", "--report", headPath}, ExitOK},
		{"a repeated metric", "", []string{"diff", basePath, bad("dup.json", strings.Replace(headDoc, `"name": "cr\rret_m"`, `"name": "line\nbreak_m"`, 1))}, ExitError},
		{"an over-long name", "", []string{"diff", basePath, bad("long.json", strings.Replace(headDoc, `"name": "cr\rret_m"`, `"name": "`+strings.Repeat("\u2028", 400)+`"`, 1))}, ExitError},
		{"a later schema version", "", []string{"diff", basePath, bad("v2.json", strings.Replace(headDoc, `"schema_version": "1"`, `"schema_version": "2\u2028##[error]x"`, 1))}, ExitError},
		{"another kind of document", "", []string{"diff", basePath, bad("kind.json", strings.Replace(headDoc, `"schema_version": "1"`, `"schema_version": "1", "kind": "x\nb\u202e::error::k"`, 1))}, ExitError},
		{"an unknown key in the budget", "", []string{"check", "--budget", bad("key.yaml", "version: 1\n"+yamlText("##[error]\u2028"+rawNames[0])+": 1\n"), "--report", headPath}, ExitError},
		{"a repeated key in the budget", "", []string{"check", "--budget", bad("rep.yaml", "version: 1\ntotal: {"+yamlText("max_series\u202e")+": 1, "+yamlText("max_series\u202e")+": 2}\n"), "--report", headPath}, ExitError},
		{"a repeated match in the budget", "", []string{"check", "--budget", bad("match.yaml", "version: 1\nmetrics: [{match: "+yamlText(rawNames[4])+"}, {match: "+yamlText(rawNames[4])+"}]\n"), "--report", headPath}, ExitError},
		{"a format that is a command", "", []string{"check", "--budget", budgetPath, "--report", headPath, "--format", "##[error]x\u2028y"}, ExitUsage},
		{"a command that is a command", "", []string{"::error::x\u202e"}, ExitUsage},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := run(t, tt.stdin, nil, tt.args...)

			// Assert
			if got.code != tt.code {
				t.Fatalf("exit %d, want %d; stderr %q", got.code, tt.code, got.stderr)
			}
			out := got.stdout + got.stderr
			if !strings.Contains(out, "\uFFFD") && !escapedName.MatchString(out) {
				t.Fatalf("no sign of the hostile names in the output:\n%s", out)
			}
			assertNoRawControls(t, out)
			if strings.HasPrefix(tt.name, "check") && tt.code == ExitViolation && !strings.HasSuffix(tt.name, "table") &&
				!strings.HasSuffix(tt.name, "markdown") && !strings.HasPrefix(got.stderr, "warning: ") {
				t.Errorf("stderr %q: the check's warnings are not on it", got.stderr)
			}
			if !strings.HasSuffix(tt.name, "github") {
				assertNoWorkflowCommands(t, out)
			} else {
				// Workflow commands are what this format writes on purpose.
				for _, line := range logLines.Split(strings.TrimSuffix(got.stdout, "\n"), -1) {
					if !githubLine.MatchString(line) {
						t.Errorf("a line that is not one of the intended commands: %q", line)
					}
				}
				assertNoWorkflowCommands(t, got.stderr)
				if !strings.HasPrefix(got.stderr, "warning: ") {
					t.Errorf("stderr %q: the check's warnings are not on it", got.stderr)
				}
			}
		})
	}
}
