package budget

import (
	"bufio"
	"fmt"
	"io"
	"strings"

	"github.com/alexremn/cardinalityd/internal/output"
)

const githubTitle = "cardinalityd budget"

// The escaping of the GitHub Actions runner's own parser of workflow
// commands (actions/runner, ActionCommand.cs). A property value also ends
// at ':' and ','.
var (
	githubMessage  = strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A")
	githubProperty = strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A", ":", "%3A", ",", "%2C")
)

// WriteGitHub renders a result as GitHub Actions workflow commands, one per
// line, so that a plain run: step annotates the pull request. The summary
// comes first: GitHub shows only the first ten annotations of each level of
// a step. rows caps the violations; zero writes all of them.
func WriteGitHub(w io.Writer, r Result, rows int) error {
	bw := bufio.NewWriter(w)
	level := "notice"
	switch {
	case r.Result == Fail:
		level = "error"
	case r.Summary.Warned > 0 || r.Summary.Incomplete > 0 || len(r.Warnings) > 0:
		level = "warning"
	}
	summary := fmt.Sprintf("%s: %s", strings.ToUpper(r.Result), tally(&r))
	if n := len(r.Warnings); n > 0 {
		summary += "; " + output.Plural(uint64(n), "warning")
	}
	command(bw, level, githubTitle, summary)
	denied, warned, _ := split(r.Violations)
	shown, _ := output.FirstRows(append(denied, warned...), rows)
	for i := range shown {
		v := &shown[i]
		level := "error"
		if v.Level == Warn {
			level = "warning"
		}
		command(bw, level, githubTitle+": "+v.Rule, v.Message)
	}
	if hidden := r.Summary.Denied + r.Summary.Warned - len(shown); hidden > 0 {
		fmt.Fprintln(bw, hiddenLine(hidden, "violation", violationListing(&r)))
	}
	return bw.Flush()
}

// command writes one workflow command. Text is sanitized before it is
// escaped, so no character of a name can end the command or start another.
func command(w io.Writer, level, title, message string) {
	fmt.Fprintf(w, "::%s title=%s::%s\n", level, githubProperty.Replace(output.Sanitize(title)), githubMessage.Replace(output.Sanitize(message)))
}
