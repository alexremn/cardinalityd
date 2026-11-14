// Package heuristics decides, from a sample of a label's distinct values,
// whether the label is unbounded by nature: an identifier, a timestamp, an
// address, a generated pod name or a raw request path.
//
// It is tuned against false positives as much as for recall. Status codes,
// CPU and shard numbers, histogram bounds and route templates are not
// flagged; neither is a label with one value, a label whose few values each
// span many series (a grouping dimension such as a cluster), nor an identity
// label of a small info metric. A request_id with two UUID values is.
package heuristics

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
)

// Heuristic names. Stable: they appear in the JSON contract.
const (
	UUID       = "uuid"
	HexID      = "hex-id"
	NumericID  = "numeric-id"
	Timestamp  = "timestamp"
	IPAddress  = "ip-address"
	PodSuffix  = "pod-suffix"
	PathWithID = "path-with-id"
)

// Action is the remediation a finding calls for. Stable identifiers.
type Action string

// Remediations a finding can call for.
const (
	ActionDropLabel      Action = "drop-label"
	ActionNormalizeLabel Action = "normalize-label"
)

// DefaultMinConfidence is the confidence below which findings are dropped
// unless Options says otherwise.
const DefaultMinConfidence = 0.5

const (
	// fewValues bounds the dimension and info-metric gates: a label with
	// fewer values can be a grouping dimension rather than an identifier.
	fewValues = 100
	// seriesPerValue is how many series per value, on average, make a label
	// with few values a grouping dimension. A histogram multiplies every value
	// of a real identifier by its buckets and a counter by its other labels,
	// so 10-60 series per value is normal for one; a cluster or region spans
	// hundreds or thousands. At tiny counts the two cannot be told apart, so
	// only the clear dimension case is removed and the volume term handles
	// the rest.
	seriesPerValue = 100
	maxConfidence  = 0.99
	maxExamples    = 3
)

var (
	defaultIgnoreLabels = [...]string{"le", "quantile", "instance", "job"}

	nouns = map[string]string{
		UUID:       "UUIDs",
		HexID:      "hexadecimal IDs",
		NumericID:  "numeric IDs",
		Timestamp:  "timestamps",
		IPAddress:  "IP addresses",
		PodSuffix:  "Kubernetes pod names with generated suffixes",
		PathWithID: "paths containing IDs",
	}
)

// DefaultIgnoreLabels returns a fresh copy of: le, quantile, instance, job.
func DefaultIgnoreLabels() []string {
	return slices.Clone(defaultIgnoreLabels[:])
}

// Names returns all heuristic names, ascending.
func Names() []string {
	return []string{HexID, IPAddress, NumericID, PathWithID, PodSuffix, Timestamp, UUID}
}

// Input is what Evaluate knows about one label of one metric.
type Input struct {
	Metric   string   // metric name
	Label    string   // label name
	Series   uint64   // series of the metric that carry the label; 0 = unknown
	Distinct uint64   // distinct values of the label within the metric
	Sample   []string // distinct values: a uniform sample, or all of them
}

// Options tunes Evaluate.
type Options struct {
	// MinConfidence drops weaker findings. Zero means DefaultMinConfidence.
	MinConfidence float64
	// IgnoreLabels are never evaluated. nil means DefaultIgnoreLabels();
	// an empty non-nil slice ignores nothing.
	IgnoreLabels []string
}

// Finding says that a label looks unbounded, and why.
type Finding struct {
	Heuristic  string
	Confidence float64  // (0,1), rounded to 2 decimals
	MatchRatio float64  // share of sampled values matching, rounded to 4 decimals
	Examples   []string // up to 3 matching values, ascending
	Action     Action
	Reason     string // one sentence for humans
}

// tally collects the sample values one heuristic matched.
type tally struct {
	matched []string
	strong  int // pod-suffix matches with a ReplicaSet or CronJob part
}

// Evaluate returns the findings for one label: Confidence desc, then
// Heuristic asc. Empty when the label is ignored or nothing qualifies.
//
// A label yields nothing when it has fewer than two values, when it has
// fewer than 100 values that each span 100 or more series on average, or when
// it has fewer than 100 values on an _info metric. Otherwise each heuristic
// that matches sample values scores specificity × match ratio × evidence,
// where evidence grows with the number of distinct values. The unrounded
// score is compared with MinConfidence.
func Evaluate(in Input, opts Options) []Finding {
	if skipped(in, opts.IgnoreLabels) {
		return nil
	}
	minConfidence := opts.MinConfidence
	if minConfidence == 0 {
		minConfidence = DefaultMinConfidence
	}

	tallies := tallySample(in.Sample)
	var findings []Finding
	for _, h := range Names() {
		t := tallies[h]
		if t == nil {
			continue
		}
		f, raw := finding(h, t, in)
		// A score that rounds to 0.00 is no evidence, whatever the threshold.
		if raw >= minConfidence && f.Confidence > 0 {
			findings = append(findings, f)
		}
	}
	slices.SortFunc(findings, func(a, b Finding) int {
		return cmp.Or(cmp.Compare(b.Confidence, a.Confidence), strings.Compare(a.Heuristic, b.Heuristic))
	})
	return findings
}

// skipped reports whether a label is out of scope whatever its values are.
func skipped(in Input, ignore []string) bool {
	if ignore == nil {
		ignore = defaultIgnoreLabels[:]
	}
	switch {
	case len(in.Sample) == 0, slices.Contains(ignore, in.Label):
		return true
	case in.Distinct < 2:
		// One value adds no series.
		return true
	case in.Series > 0 && in.Distinct < fewValues && in.Series >= seriesPerValue*in.Distinct:
		// A grouping dimension such as three clusters across thousands of
		// series; identifiers on histograms span far fewer per value.
		return true
	case strings.HasSuffix(in.Metric, "_info") && in.Distinct < fewValues:
		// Info metrics exist to carry identity labels.
		return true
	}
	return false
}

func tallySample(sample []string) map[string]*tally {
	tallies := make(map[string]*tally)
	for _, v := range sample {
		h, strong := classify(v)
		if h == "" {
			continue
		}
		t := tallies[h]
		if t == nil {
			t = &tally{}
			tallies[h] = t
		}
		t.matched = append(t.matched, v)
		if strong {
			t.strong++
		}
	}
	return tallies
}

// finding builds the finding for h and returns its unrounded confidence.
func finding(h string, t *tally, in Input) (f Finding, raw float64) {
	ratio := float64(len(t.matched)) / float64(len(in.Sample))
	specificity, evidence := score(h, t, in)
	raw = min(maxConfidence, specificity*ratio*evidence)
	action := ActionDropLabel
	if h == PathWithID {
		action = ActionNormalizeLabel
	}
	return Finding{
		Heuristic:  h,
		Confidence: round(raw, 2),
		MatchRatio: round(ratio, 4),
		Examples:   examples(t.matched),
		Action:     action,
		Reason: fmt.Sprintf("%d%% of %d sampled values look like %s",
			int(math.Round(ratio*100)), len(in.Sample), nouns[h]),
	}, raw
}

// examples returns the smallest distinct matched values, ascending.
func examples(matched []string) []string {
	sorted := slices.Compact(slices.Sorted(slices.Values(matched)))
	return slices.Clone(sorted[:min(len(sorted), maxExamples)])
}

func round(x float64, decimals int) float64 {
	scale := math.Pow10(decimals)
	return math.Round(x*scale) / scale
}
