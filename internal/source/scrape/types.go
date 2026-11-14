package scrape

import (
	"strings"

	"github.com/prometheus/common/model"

	"github.com/alexremn/cardinalityd/internal/source"
)

// typeIndex collects the declared family types and the metric names seen,
// so that every name is resolved against all declarations once the
// exposition has been read. It grows with the number of metric names, not
// with the number of series.
type typeIndex struct {
	families map[string]string
	names    map[string]struct{}
}

func newTypeIndex() *typeIndex {
	return &typeIndex{families: map[string]string{}, names: map[string]struct{}{}}
}

// declare records a TYPE line. The name is copied: it aliases the parser's
// buffer.
func (x *typeIndex) declare(family []byte, typ model.MetricType) {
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
