package scrape

import (
	"strings"

	"github.com/prometheus/common/model"

	"github.com/alexremn/cardinalityd/internal/source"
)

// maxFamilies caps the TYPE declarations kept, which an exposition of TYPE
// lines alone could otherwise grow to hundreds of megabytes outside the
// analysis' memory limit.
const maxFamilies = 100_000

// typeIndex collects the declared family types and the metric names seen,
// so that every name is resolved against all declarations once the
// exposition has been read. It holds at most maxFamilies declarations and
// one entry per metric name, not per series.
type typeIndex struct {
	families map[string]string
	names    map[string]struct{}
	// overflow records that a declaration was dropped at the cap.
	overflow bool
}

func newTypeIndex() *typeIndex {
	return &typeIndex{families: map[string]string{}, names: map[string]struct{}{}}
}

// declare records a TYPE line. The name is copied: it aliases the parser's
// buffer. A family already known is updated even at the cap.
func (x *typeIndex) declare(family []byte, typ model.MetricType) {
	if _, known := x.families[string(family)]; !known && len(x.families) >= maxFamilies {
		x.overflow = true
		return
	}
	// The parser leaves the escapes of a quoted name in place, so a family
	// named with \" or \\ never matches its series and stays untyped.
	x.families[string(family)] = string(typ)
}

func (x *typeIndex) see(metric string) {
	if _, seen := x.names[metric]; !seen {
		// The name shares its memory with the series' whole label set.
		x.names[strings.Clone(metric)] = struct{}{}
	}
}

// resolve returns the type of every seen name that has one, or nil.
func (x *typeIndex) resolve() map[string]string {
	var out map[string]string
	for name := range x.names {
		if t := source.TypeOf(x.families, name); t != "" {
			if out == nil {
				out = map[string]string{}
			}
			out[name] = t
		}
	}
	return out
}
