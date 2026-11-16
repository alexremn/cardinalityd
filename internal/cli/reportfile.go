package cli

import (
	"io"
	"os"

	"github.com/alexremn/cardinalityd/internal/report"
)

// stdinArg is the argument that stands for the command's stdin.
const stdinArg = "-"

// readReport reads the report a command argument names: a file, or "-" for
// stdin. The error names the argument.
func readReport(arg string, stdin io.Reader) (report.Report, error) {
	r, err := openReport(arg, stdin)
	if err != nil {
		return report.Report{}, fileError("report", arg, err)
	}
	return r, nil
}

func openReport(arg string, stdin io.Reader) (report.Report, error) {
	if arg == stdinArg {
		return report.Read(stdin)
	}
	f, err := os.Open(arg)
	if err != nil {
		return report.Report{}, err
	}
	defer f.Close()
	return report.Read(f)
}
