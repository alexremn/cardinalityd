// Command cardinalityd analyses metric cardinality.
package main

import (
	"fmt"
	"os"

	"github.com/alexremn/cardinalityd/internal/buildinfo"
)

func main() {
	// Replaced by internal/cli once the commands land.
	fmt.Fprintf(os.Stdout, "cardinalityd %s (%s, %s)\n", buildinfo.Version, buildinfo.Commit, buildinfo.Date)
}
