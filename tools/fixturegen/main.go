// Command fixturegen writes a deterministic synthetic Prometheus exposition
// and, on request, the exact truth about its cardinality as indented JSON.
//
//	fixturegen [-seed N] [-scale N] [-mutate] [-o FILE] [-truth FILE]
//
// Errors exit 1, bad flags 2.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/alexremn/cardinalityd/internal/fixtures"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is main minus the process: it returns the exit code.
func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("fixturegen", flag.ContinueOnError)
	flags.SetOutput(stderr)
	seed := flags.Uint64("seed", 1, "seed for the pseudo-random label values")
	scale := flags.Int("scale", fixtures.DefaultScale, "series per exploding metric")
	mutate := flags.Bool("mutate", false, "add one exploding label per heuristic to control metrics")
	out := flags.String("o", "-", "exposition file, - for stdout")
	truthPath := flags.String("truth", "", "also write the truth as indented JSON to this file")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "fixturegen: unexpected argument %q\n", flags.Arg(0))
		flags.Usage()
		return 2
	}
	if err := generate(fixtures.Spec{Seed: *seed, Scale: *scale, Mutate: *mutate}, *out, *truthPath, stdout); err != nil {
		fmt.Fprintf(stderr, "fixturegen: %v\n", err)
		return 1
	}
	return 0
}

// generate writes the exposition to out ("-" is stdout), then the truth to
// truthPath unless it is empty.
func generate(spec fixtures.Spec, out, truthPath string, stdout io.Writer) error {
	var truth fixtures.Truth
	exposition := func(w io.Writer) (err error) {
		truth, err = fixtures.Generate(w, spec)
		return err
	}
	var err error
	if out == "-" {
		err = exposition(stdout)
	} else {
		err = writeFile(out, exposition)
	}
	if err != nil || truthPath == "" {
		return err
	}
	return writeFile(truthPath, func(w io.Writer) error {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(truth)
	})
}

// writeFile fills path with write. A failed Close is an error too: the data
// may not have reached the disk.
func writeFile(path string, write func(io.Writer) error) error {
	lf := &lazyFile{path: path}
	err := write(lf)
	if lf.f != nil {
		err = errors.Join(err, lf.f.Close())
	}
	return err
}

// lazyFile creates its file on the first write, so a run that fails before
// writing, such as on an invalid scale, leaves an existing file untouched.
type lazyFile struct {
	path string
	f    *os.File
}

func (l *lazyFile) Write(p []byte) (int, error) {
	if l.f == nil {
		f, err := os.Create(l.path)
		if err != nil {
			return 0, err
		}
		l.f = f
	}
	return l.f.Write(p)
}
