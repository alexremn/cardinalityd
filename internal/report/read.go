package report

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/alexremn/cardinalityd/internal/output"
	"github.com/alexremn/cardinalityd/internal/source"
)

// Limits on what Read accepts. A report can come from an unprivileged job
// and be read by a privileged one, so the memory it can take is bounded:
//
//   - raw JSON, up to MaxFileBytes: the decoder reads an element of a
//     top-level array whole before its size can be checked;
//   - decoded strings, at most as many bytes as the text;
//   - at most maxElements decoded array elements, each at most 176 bytes (a
//     Finding; a relabel rule or a Label is 80, a top value 32), plus spare
//     slice capacity: under 1.3 GB in theory, and less in practice, since a
//     finding needs at least 53 bytes of text;
//   - the decoded form of one element of a top-level array at a time, which
//     is decoded only if its raw JSON is at most maxElementBytes.
//
// Names are at most source.MaxNameBytes, as the analysis makes them: later
// output repeats them, such as once per violation of a budget.
//
// Measured (TestScaleReadMemory, four runs): a 60 MiB document of 1.1
// million minimal findings is read at a peak heap of 417 to 426 MiB and keeps
// 195 MiB; one of empty top values is refused at a peak of 415 to 456 MiB.
const (
	// MaxFileBytes is the largest report document Read accepts.
	MaxFileBytes = 64 << 20
	// maxElementBytes bounds one element of the top-level metrics, findings,
	// owners and warnings arrays: a larger one is refused, not decoded.
	maxElementBytes = 8 << 20
	// maxElements bounds the array elements of a document: the top-level
	// elements and every array element inside them.
	maxElements = 5_000_000
	// maxTargetBytes bounds source.target, a URL or a file path. The other
	// strings of the source, the tool, the pricing and generated_at are
	// bounded like names, by source.MaxNameBytes: check copies the source
	// and generated_at into its result, budget init the pricing into a budget.
	maxTargetBytes = 4096
)

// Read decodes a report (the JSON that `analyze --format json` writes) and
// checks that it is one this version understands.
//
// A report is input from outside: in a pull-request gate its metric names,
// label names and label values come from the code under review. Later code
// indexes metrics and labels by name, so a name that is empty or repeated is
// an error rather than something to drop.
func Read(r io.Reader) (Report, error) {
	in := &cappedReader{LimitedReader: io.LimitedReader{R: r, N: MaxFileBytes + 1}}
	d, err := decodeDocument(in)
	var refused refusal
	switch {
	case in.N == 0:
		return Report{}, fmt.Errorf("report exceeds %d MiB", MaxFileBytes>>20)
	case in.err != nil:
		return Report{}, in.err
	case errors.As(err, &refused):
		return Report{}, refused.error
	case err != nil:
		return Report{}, fmt.Errorf("not a cardinalityd report: %w", err)
	}
	return d.report()
}

// refusal is a rule of Read that the document breaks. Its message says what
// is wrong by itself, so Read returns it as it is.
type refusal struct{ error }

func refusef(format string, args ...any) error { return refusal{fmt.Errorf(format, args...)} }

// cappedReader reads at most N bytes and keeps the error of the underlying
// reader, so that a failing file is not reported as a malformed document.
type cappedReader struct {
	io.LimitedReader
	err error
}

func (c *cappedReader) Read(p []byte) (int, error) {
	n, err := c.LimitedReader.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		c.err = err
	}
	return n, err
}

// document is a report as decoded: a nil field was missing or null.
type document struct {
	Kind          *string
	SchemaVersion *string
	Tool          *Tool
	GeneratedAt   *string
	Source        *Source
	Pricing       *Pricing
	Summary       *Summary
	Metrics       []Metric
	Findings      []Finding
	Owners        []Owner
	Warnings      []string

	elements    int                 // array elements decoded so far
	metricNames map[string]struct{} // names of the metrics decoded so far
}

// decodeDocument decodes the top-level object key by key and its arrays
// element by element, so that neither the whole raw document nor more than
// one raw element is held next to the decoded report.
func decodeDocument(r io.Reader) (*document, error) {
	d := &document{metricNames: map[string]struct{}{}}
	dec := json.NewDecoder(r)
	tok, err := dec.Token()
	switch {
	case errors.Is(err, io.EOF):
		return d, errors.New("the document is empty")
	case err != nil:
		return d, err
	case tok != json.Delim('{'):
		return d, errors.New("the document is not a JSON object")
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return d, err
		}
		key, _ := tok.(string) // inside an object the decoder yields only string keys here
		if err := d.decode(dec, key); err != nil {
			return d, fmt.Errorf("%s: %w", output.Quote(key), err)
		}
	}
	if _, err := dec.Token(); err != nil { // the closing brace
		return d, err
	}
	// Streamed rather than through dec.Token, which skips white space too
	// but buffers all of it and scans it again on every read: ten times
	// slower on a document padded to MaxFileBytes.
	_, err = io.Copy(whiteSpace{}, io.MultiReader(dec.Buffered(), r))
	return d, err
}

func (d *document) decode(dec *json.Decoder, key string) error {
	var target any
	switch key {
	case "metrics":
		return decodeArray(dec, key, &d.Metrics, d.metric)
	case "findings":
		return decodeArray(dec, key, &d.Findings, d.finding)
	case "owners":
		return decodeArray(dec, key, &d.Owners, d.owner)
	case "warnings":
		return decodeArray(dec, key, &d.Warnings, func(*string, json.RawMessage) error { return d.count(1) })
	case "summary":
		return d.decodeSummary(dec)
	case "kind":
		target = &d.Kind
	case "schema_version":
		target = &d.SchemaVersion
	case "tool":
		target = &d.Tool
	case "generated_at":
		target = &d.GeneratedAt
	case "source":
		target = &d.Source
	case "pricing":
		target = &d.Pricing
	default:
		target = new(json.RawMessage) // fields may be added within version 1
	}
	if err := dec.Decode(target); err != nil {
		return err
	}
	if err := d.checkStrings(); err != nil {
		return err
	}
	return d.identity()
}

// checkStrings refuses a string of the source, the tool, the pricing or
// generated_at longer than its limit, as soon as it is decoded.
func (d *document) checkStrings() error {
	type field struct {
		key, value string
		limit      int
	}
	var fields []field
	if d.Source != nil {
		fields = append(fields, field{"source.target", d.Source.Target, maxTargetBytes},
			field{"source.type", d.Source.Type, source.MaxNameBytes}, field{"source.backend", d.Source.Backend, source.MaxNameBytes},
			field{"source.backend_version", d.Source.BackendVersion, source.MaxNameBytes})
	}
	if d.Tool != nil {
		fields = append(fields, field{"tool.name", d.Tool.Name, source.MaxNameBytes}, field{"tool.version", d.Tool.Version, source.MaxNameBytes})
	}
	if d.Pricing != nil {
		fields = append(fields, field{"pricing.provider", d.Pricing.Provider, source.MaxNameBytes},
			field{"pricing.unit", d.Pricing.Unit, source.MaxNameBytes}, field{"pricing.currency", d.Pricing.Currency, source.MaxNameBytes},
			field{"pricing.data_updated", d.Pricing.DataUpdated, source.MaxNameBytes})
	}
	if d.GeneratedAt != nil {
		fields = append(fields, field{"generated_at", *d.GeneratedAt, source.MaxNameBytes})
	}
	for _, f := range fields {
		if len(f.value) > f.limit {
			return refusef("report has a %q of %d bytes, more than the %d it may have", f.key, len(f.value), f.limit)
		}
	}
	return nil
}

// identity refuses another kind of document or another schema version as
// soon as either is read: a diff result or a later report differs in shape,
// and saying what it is beats failing on that shape.
func (d *document) identity() error {
	if d.Kind != nil && *d.Kind != "report" {
		return refusef("this is a cardinalityd %s result, not a report",
			output.Short(*d.Kind))
	}
	if d.SchemaVersion != nil && *d.SchemaVersion != SchemaVersion {
		return refusef("report schema version %s is not supported: this cardinalityd reads version %s",
			output.Quote(*d.SchemaVersion), SchemaVersion)
	}
	return nil
}

// decodeArray decodes a JSON array or null one element at a time: each
// element is read as raw JSON, checked against maxElementBytes, decoded and
// passed with its raw JSON to visit, which checks it.
func decodeArray[T any](dec *json.Decoder, key string, out *[]T, visit func(*T, json.RawMessage) error) error {
	tok, err := dec.Token()
	switch {
	case err != nil:
		return err
	case tok == nil:
		*out = nil
		return nil
	case tok != json.Delim('['):
		return errors.New("not an array")
	}
	s := []T{}
	for dec.More() {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return err
		}
		if len(raw) > maxElementBytes {
			return refusef("report has an element of %q larger than %d MiB", key, maxElementBytes>>20)
		}
		var v T
		if err := json.Unmarshal(raw, &v); err != nil {
			return err
		}
		if err := visit(&v, raw); err != nil {
			return err
		}
		s = append(s, v)
	}
	if _, err := dec.Token(); err != nil { // the closing bracket
		return err
	}
	*out = s
	return nil
}

// count adds n decoded array elements and refuses the document beyond
// maxElements.
func (d *document) count(n int) error {
	d.elements += n
	if d.elements > maxElements {
		return refusef("report has more than %s array elements", output.Count(maxElements))
	}
	return nil
}

// decodeSummary decodes the summary and requires its counts: a count that
// is missing would read as zero and pass every cap.
func (d *document) decodeSummary(dec *json.Decoder) error {
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return err
	}
	var keys struct {
		TotalSeries     *uint64  `json:"total_series"`
		AnalyzedSeries  *uint64  `json:"analyzed_series"`
		AnalyzedMetrics *int     `json:"analyzed_metrics"`
		Cost            *float64 `json:"estimated_monthly_cost_usd"`
	}
	if err := json.Unmarshal(raw, &keys); err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &d.Summary); err != nil || d.Summary == nil {
		return err // null is reported as a missing summary
	}
	for _, k := range []struct {
		key     string
		present bool
	}{
		{"total_series", keys.TotalSeries != nil}, {"analyzed_series", keys.AnalyzedSeries != nil},
		{"analyzed_metrics", keys.AnalyzedMetrics != nil}, {"estimated_monthly_cost_usd", keys.Cost != nil},
	} {
		if !k.present {
			return refusef("not a cardinalityd report: \"summary.%s\" is missing", k.key)
		}
	}
	// A result built from the report copies these and promises they are not
	// negative.
	s := d.Summary
	for _, n := range []struct {
		key      string
		negative bool
	}{
		{"analyzed_metrics", s.AnalyzedMetrics < 0}, {"findings", s.Findings < 0},
		{"estimated_monthly_cost_usd", s.EstimatedMonthlyCostUSD < 0},
		{"total_estimated_monthly_cost_usd", s.TotalEstimatedMonthlyCostUSD < 0},
	} {
		if n.negative {
			return refusef("not a cardinalityd report: \"summary.%s\" is negative", n.key)
		}
	}
	return nil
}

// metricKeys are the keys of a metric that must be present: missing, they
// would read as no series, an incomplete metric and no labels.
type metricKeys struct {
	Series   *uint64 `json:"series"`
	Complete *bool   `json:"complete"`
	Labels   []struct {
		DistinctValues *uint64 `json:"distinct_values"`
	} `json:"labels"`
}

// metric checks a decoded metric and raw, its JSON: a name that is set,
// short enough and new; the keys of metricKeys; label names that are set,
// short enough and distinct, each label with its distinct values; and
// owners short enough.
func (d *document) metric(m *Metric, raw json.RawMessage) error {
	if m.Name == "" {
		return refusef("report lists a metric without a name")
	}
	if err := checkName("a metric name", m.Name); err != nil {
		return err
	}
	if _, dup := d.metricNames[m.Name]; dup {
		return refusef("report lists metric %s twice", output.Quote(m.Name))
	}
	d.metricNames[m.Name] = struct{}{}
	var keys metricKeys
	if err := json.Unmarshal(raw, &keys); err != nil {
		return err
	}
	for _, k := range []struct {
		key     string
		present bool
	}{{"series", keys.Series != nil}, {"complete", keys.Complete != nil}, {"labels", m.Labels != nil}} {
		if !k.present {
			return refusef("report lists metric %s without %q", output.Quote(m.Name), k.key)
		}
	}
	if m.EstimatedMonthlyCostUSD < 0 {
		return refusef("report lists metric %s with a negative \"estimated_monthly_cost_usd\"", output.Quote(m.Name))
	}
	if err := checkLabels(m, &keys); err != nil {
		return err
	}
	n := 1 + len(m.Labels) + len(m.Owners)
	for i := range m.Owners {
		if err := checkName("an owner", m.Owners[i].Owner); err != nil {
			return err
		}
	}
	for i := range m.Labels {
		n += len(m.Labels[i].TopValues)
	}
	return d.count(n)
}

func checkLabels(m *Metric, keys *metricKeys) error {
	seen := make(map[string]struct{}, len(m.Labels))
	for i := range m.Labels {
		name := m.Labels[i].Name
		if name == "" {
			return refusef("report lists a label without a name on metric %s", output.Quote(m.Name))
		}
		if err := checkName("a label name", name); err != nil {
			return err
		}
		if _, dup := seen[name]; dup {
			return refusef("report lists label %s twice on metric %s", output.Quote(name), output.Quote(m.Name))
		}
		seen[name] = struct{}{}
		// Both decodes read the same array, so the indexes match.
		if i >= len(keys.Labels) || keys.Labels[i].DistinctValues == nil {
			return refusef("report lists label %s of metric %s without \"distinct_values\"", output.Quote(name), output.Quote(m.Name))
		}
	}
	return nil
}

// finding checks that a decoded finding names its metric, label and
// heuristic, which is how later code matches findings, in names short
// enough, and that its confidence is there and a share: missing, it would
// read as zero, below every min_confidence.
func (d *document) finding(f *Finding, raw json.RawMessage) error {
	if f.Metric == "" || f.Label == "" || f.Name == "" {
		return refusef("report lists a finding that does not name its metric, label and heuristic")
	}
	for _, n := range []struct{ what, name string }{
		{"a finding's metric name", f.Metric}, {"a finding's label name", f.Label}, {"a finding's heuristic name", f.Name},
	} {
		if err := checkName(n.what, n.name); err != nil {
			return err
		}
	}
	var keys struct {
		Confidence *float64 `json:"confidence"`
	}
	if err := json.Unmarshal(raw, &keys); err != nil {
		return err
	}
	if keys.Confidence == nil {
		return refusef("report lists a finding on metric %s without \"confidence\"", output.Quote(f.Metric))
	}
	if f.Confidence < 0 || f.Confidence > 1 {
		return refusef("report lists a finding on metric %s with confidence %v, outside 0 to 1", output.Quote(f.Metric), f.Confidence)
	}
	n := 1 + len(f.Examples) + len(f.SuggestedFix.Options)
	for i := range f.SuggestedFix.Options {
		rules := f.SuggestedFix.Options[i].Relabel
		n += len(rules)
		for j := range rules {
			n += len(rules[j].SourceLabels)
		}
	}
	return d.count(n)
}

// owner checks a decoded owner: a name short enough, and its series and
// cost, which would read as zero, within every cap, if they were missing.
func (d *document) owner(o *Owner, raw json.RawMessage) error {
	if err := checkName("an owner", o.Owner); err != nil {
		return err
	}
	var keys struct {
		Series *uint64  `json:"series"`
		Cost   *float64 `json:"estimated_monthly_cost_usd"`
	}
	if err := json.Unmarshal(raw, &keys); err != nil {
		return err
	}
	for _, k := range []struct {
		key     string
		present bool
	}{{"series", keys.Series != nil}, {"estimated_monthly_cost_usd", keys.Cost != nil}} {
		if !k.present {
			return refusef("report lists owner %s without %q", output.Quote(o.Owner), k.key)
		}
	}
	if o.EstimatedMonthlyCostUSD < 0 {
		return refusef("report lists owner %s with a negative \"estimated_monthly_cost_usd\"", output.Quote(o.Owner))
	}
	return d.count(1)
}

// checkName refuses a name longer than the analysis makes one.
func checkName(what, name string) error {
	if len(name) > source.MaxNameBytes {
		return refusef("report lists %s of %d bytes, more than the %d a name may have", what, len(name), source.MaxNameBytes)
	}
	return nil
}

// whiteSpace accepts only the white space JSON allows between values.
type whiteSpace struct{}

func (whiteSpace) Write(p []byte) (int, error) {
	if len(bytes.TrimLeft(p, " \t\n\r")) > 0 {
		return 0, errors.New("more data follows the JSON object")
	}
	return len(p), nil
}

// report checks that every required key was there and not null.
func (d *document) report() (Report, error) {
	for _, f := range []struct {
		key     string
		present bool
	}{
		{"schema_version", d.SchemaVersion != nil}, {"tool", d.Tool != nil}, {"generated_at", d.GeneratedAt != nil},
		{"source", d.Source != nil}, {"pricing", d.Pricing != nil}, {"summary", d.Summary != nil},
		{"metrics", d.Metrics != nil}, {"findings", d.Findings != nil}, {"warnings", d.Warnings != nil},
	} {
		if !f.present {
			return Report{}, fmt.Errorf("not a cardinalityd report: %q is missing", f.key)
		}
	}
	return Report{
		SchemaVersion: *d.SchemaVersion,
		Tool:          *d.Tool,
		GeneratedAt:   *d.GeneratedAt,
		Source:        *d.Source,
		Pricing:       *d.Pricing,
		Summary:       *d.Summary,
		Metrics:       d.Metrics,
		Findings:      d.Findings,
		Owners:        d.Owners,
		Warnings:      d.Warnings,
	}, nil
}
