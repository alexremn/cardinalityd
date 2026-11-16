// Package fixtures generates deterministic synthetic Prometheus expositions
// whose cardinality is known exactly. Tests, golden files, the demo and the
// end-to-end run assert against the Truth it returns.
//
// The exposition holds healthy control metrics, which no cardinality
// heuristic should flag, and one exploding metric per heuristic, whose
// exploding label takes a fresh value of the heuristic's shape on every
// series.
//
// With Spec.Mutate, control metrics also gain one exploding label per
// heuristic: the pull request that adds an unbounded label to an existing
// metric, for comparing against the exposition without it.
package fixtures

import (
	"bufio"
	"cmp"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"

	"github.com/cespare/xxhash/v2"
)

// DefaultScale is the number of series per exploding metric when Spec.Scale
// is zero.
const DefaultScale = 200

const (
	// maxScale keeps every value space far from exhaustion so that drawing
	// unique values terminates; the smallest space, 5–8 digit path IDs, holds
	// about 1e8 values.
	// ponytail: uniqueness by redraw against a hash set costs ~16 B per
	// series and needs this cap; a seeded format-preserving permutation of
	// the series index would remove both.
	maxScale = 10_000_000
	// pcgStream is the fixed second PCG word; the seed is the first.
	pcgStream = 0x63617264696e616c // "cardinal"
	// mutateStream draws the mutated labels' values, so that Mutate leaves
	// the values of the exploding metrics as they are.
	mutateStream = 0x6d7574617465 // "mutate"
)

// Spec selects what Generate writes.
type Spec struct {
	// Seed selects the pseudo-random values. Same seed → identical bytes.
	Seed uint64
	// Scale is the number of series of each exploding metric. Zero means
	// DefaultScale.
	Scale int
	// Mutate adds one exploding label per heuristic to control metrics.
	Mutate bool
}

// LabelTruth is the exact number of distinct values a label takes within a
// metric.
type LabelTruth struct {
	Name     string `json:"name"`
	Distinct int    `json:"distinct"`
}

// MetricTruth describes one series name of the exposition, as an analyzer
// sees it: a histogram's _bucket, _sum and _count are three metrics.
type MetricTruth struct {
	Name   string       `json:"name"`
	Series int          `json:"series"`
	Labels []LabelTruth `json:"labels"` // ascending by name
	// Heuristic is the finding expected on ExplodingLabel; empty for controls.
	Heuristic      string `json:"heuristic,omitempty"`
	ExplodingLabel string `json:"exploding_label,omitempty"`
}

// Mutation is a label Spec.Mutate added to a control metric, with the
// finding it must get.
type Mutation struct {
	Metric    string `json:"metric"`
	Label     string `json:"label"`
	Heuristic string `json:"heuristic"`
}

// Truth is what a generated exposition contains.
type Truth struct {
	Metrics []MetricTruth `json:"metrics"` // ascending by name
	Series  int           `json:"series"`
	// Mutations is empty without Spec.Mutate. Ascending by metric, then label.
	Mutations []Mutation `json:"mutations,omitempty"`
}

// Generate writes a Prometheus text-format (0.0.4) exposition and returns
// what it contains. A Scale above 10,000,000 is an error: the value spaces
// that keep exploding labels unique are finite.
func Generate(w io.Writer, spec Spec) (Truth, error) {
	if spec.Scale < 0 || spec.Scale > maxScale {
		return Truth{}, fmt.Errorf("fixture scale %d is outside [0, %d]", spec.Scale, maxScale)
	}
	scale := cmp.Or(spec.Scale, DefaultScale)
	if err := write(w, spec, scale); err != nil {
		return Truth{}, fmt.Errorf("write fixture exposition: %w", err)
	}
	return truth(scale, spec.Mutate), nil
}

func write(w io.Writer, spec Spec, scale int) error {
	e := &expo{w: bufio.NewWriter(w)}
	mutated := rand.New(rand.NewPCG(spec.Seed, mutateStream)) //nolint:gosec // G404: reproducible test data, not secrets
	for _, f := range crossFamilies {
		if err := e.cross(f, mutationsOf(f.name, spec.Mutate), mutated); err != nil {
			return err
		}
	}
	if err := e.histogram(); err != nil {
		return err
	}
	r := rand.New(rand.NewPCG(spec.Seed, pcgStream)) //nolint:gosec // G404: reproducible test data, not secrets
	for i := range exploders {
		if err := e.exploding(r, &exploders[i], scale); err != nil {
			return err
		}
	}
	return e.w.Flush()
}

func truth(scale int, mutate bool) Truth {
	metrics := make([]MetricTruth, 0, len(crossFamilies)+3+len(exploders))
	for _, f := range crossFamilies {
		metrics = append(metrics, crossTruth(f.name, f.dims, mutationsOf(f.name, mutate)...))
	}
	byHandler := []dim{{"handler", handlers}}
	metrics = append(metrics,
		crossTruth(histogramFamily+"_bucket", []dim{{"handler", handlers}, {"le", buckets}}),
		crossTruth(histogramFamily+"_sum", byHandler),
		crossTruth(histogramFamily+"_count", byHandler),
	)
	for _, x := range exploders {
		metrics = append(metrics, MetricTruth{
			Name:           x.name,
			Series:         scale,
			Labels:         sortLabels([]LabelTruth{{x.label, scale}, {"env", min(scale, len(envs))}}),
			Heuristic:      x.heuristic,
			ExplodingLabel: x.label,
		})
	}
	slices.SortFunc(metrics, func(a, b MetricTruth) int { return strings.Compare(a.Name, b.Name) })
	t := Truth{Metrics: metrics}
	for _, m := range metrics {
		t.Series += m.Series
	}
	if mutate {
		for _, m := range mutations {
			t.Mutations = append(t.Mutations, Mutation{Metric: m.family, Label: m.label, Heuristic: m.heuristic})
		}
	}
	return t
}

// crossTruth describes a control family; each mutated label takes a fresh
// value on every series.
func crossTruth(name string, dims []dim, mutated ...mutation) MetricTruth {
	series := combinations(dims)
	labels := make([]LabelTruth, 0, len(dims)+len(mutated))
	for _, d := range dims {
		labels = append(labels, LabelTruth{Name: d.name, Distinct: len(d.values)})
	}
	for _, m := range mutated {
		labels = append(labels, LabelTruth{Name: m.label, Distinct: series})
	}
	return MetricTruth{Name: name, Series: series, Labels: sortLabels(labels)}
}

// mutationsOf returns the mutations a family hosts; none without Mutate.
func mutationsOf(family string, mutate bool) []mutation {
	var out []mutation
	for _, m := range mutations {
		if mutate && m.family == family {
			out = append(out, m)
		}
	}
	return out
}

func sortLabels(l []LabelTruth) []LabelTruth {
	slices.SortFunc(l, func(a, b LabelTruth) int { return strings.Compare(a.Name, b.Name) })
	return l
}

func combinations(dims []dim) int {
	n := 1
	for _, d := range dims {
		n *= len(d.values)
	}
	return n
}

// expo writes exposition lines through one reused line buffer.
type expo struct {
	w   *bufio.Writer
	buf []byte
}

func (e *expo) header(name, typ, help string) error {
	e.buf = fmt.Appendf(e.buf[:0], "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
	_, err := e.w.Write(e.buf)
	return err
}

// series writes one sample line; kv alternates label names and values.
func (e *expo) series(name, value string, kv ...string) error {
	e.buf = append(e.buf[:0], name...)
	for i := 0; i+1 < len(kv); i += 2 {
		if i == 0 {
			e.buf = append(e.buf, '{')
		} else {
			e.buf = append(e.buf, ',')
		}
		e.buf = append(e.buf, kv[i]...)
		e.buf = append(e.buf, '=', '"')
		e.buf = appendEscaped(e.buf, kv[i+1])
		e.buf = append(e.buf, '"')
	}
	if len(kv) > 0 {
		e.buf = append(e.buf, '}')
	}
	e.buf = append(e.buf, ' ')
	e.buf = append(e.buf, value...)
	e.buf = append(e.buf, '\n')
	_, err := e.w.Write(e.buf)
	return err
}

// cross writes one series per combination of the family's label values,
// the last dim varying fastest, followed by a fresh value from r for each
// mutated label.
func (e *expo) cross(f family, mutated []mutation, r *rand.Rand) error {
	if err := e.header(f.name, f.typ, f.help); err != nil {
		return err
	}
	kv := make([]string, 2*len(f.dims), 2*(len(f.dims)+len(mutated)))
	seen := make([]map[uint64]struct{}, len(mutated))
	for j := range seen {
		seen[j] = map[uint64]struct{}{}
	}
	for i := range combinations(f.dims) {
		kv = kv[:2*len(f.dims)]
		rest := i
		for d := len(f.dims) - 1; d >= 0; d-- {
			values := f.dims[d].values
			kv[2*d], kv[2*d+1] = f.dims[d].name, values[rest%len(values)]
			rest /= len(values)
		}
		for j := range mutated {
			kv = append(kv, mutated[j].label, draw(r, mutated[j].value, seen[j]))
		}
		if err := e.series(f.name, strconv.Itoa(i+1), kv...); err != nil {
			return err
		}
	}
	return nil
}

// histogram writes per handler cumulative buckets whose +Inf equals _count.
func (e *expo) histogram() error {
	if err := e.header(histogramFamily, "histogram", "Request latency by route."); err != nil {
		return err
	}
	for h, handler := range handlers {
		step := h + 1
		for k, le := range buckets {
			if err := e.series(histogramFamily+"_bucket", strconv.Itoa(step*(k+1)), "handler", handler, "le", le); err != nil {
				return err
			}
		}
		count := step * len(buckets)
		sum := strconv.FormatFloat(float64(count)/8, 'g', -1, 64)
		if err := e.series(histogramFamily+"_sum", sum, "handler", handler); err != nil {
			return err
		}
		if err := e.series(histogramFamily+"_count", strconv.Itoa(count), "handler", handler); err != nil {
			return err
		}
	}
	return nil
}

func (e *expo) exploding(r *rand.Rand, x *exploder, scale int) error {
	if err := e.header(x.name, x.typ, x.help); err != nil {
		return err
	}
	seen := make(map[uint64]struct{}, scale)
	for i := range scale {
		v := draw(r, x.value, seen)
		if err := e.series(x.name, strconv.Itoa(i%100+1), x.label, v, "env", envs[i%len(envs)]); err != nil {
			return err
		}
	}
	return nil
}

// draw returns a value not drawn before. seen holds hashes rather than
// values to keep memory at a few bytes per series; a collision between
// distinct values only costs a redraw, and xxhash keeps even that
// deterministic.
func draw(r *rand.Rand, gen func(*rand.Rand) string, seen map[uint64]struct{}) string {
	for {
		v := gen(r)
		h := xxhash.Sum64String(v)
		if _, dup := seen[h]; !dup {
			seen[h] = struct{}{}
			return v
		}
	}
}

// appendEscaped appends s escaped as a text-format label value.
func appendEscaped(b []byte, s string) []byte {
	for i := range len(s) {
		switch c := s[i]; c {
		case '\\':
			b = append(b, `\\`...)
		case '"':
			b = append(b, `\"`...)
		case '\n':
			b = append(b, `\n`...)
		default:
			b = append(b, c)
		}
	}
	return b
}
