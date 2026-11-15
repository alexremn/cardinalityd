package otlp

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/alexremn/cardinalityd/internal/source"
)

// A reference model of the series an input delivers, worked out the plain
// way: a map of labels per data point, filled from the lowest precedence
// up, and a set of the series written out. It shares no code with the
// builder, whose summed hashes it checks.

// mAttr is an attribute as written; unknown: its value is of no known kind.
type mAttr struct {
	key, value string
	unknown    bool
}

type mMetric struct {
	name   string
	kinded bool // it sets one of the data kinds
	points [][]mAttr
}

type mScope struct {
	name, version string
	metrics       []mMetric
}

type mResource struct {
	attrs  []mAttr
	scopes []mScope
}

type mDoc []mResource

// modelSeries returns the series docs deliver, in order, and how often each
// rule decided a label, so that a test can tell that every rule was met.
func modelSeries(docs []mDoc) (series []string, hits map[string]int) {
	hits = map[string]int{}
	seen := map[string]bool{}
	for _, d := range docs {
		for _, r := range d {
			for _, sc := range r.scopes {
				var scopeLabels []mAttr
				if sc.name != "" {
					scopeLabels = append(scopeLabels, mAttr{key: "otel.scope.name", value: sc.name})
				}
				if sc.version != "" {
					scopeLabels = append(scopeLabels, mAttr{key: "otel.scope.version", value: sc.version})
				}
				for _, m := range sc.metrics {
					if m.name == "" || !m.kinded {
						continue
					}
					for _, p := range m.points {
						labels, from := map[string]string{}, map[string]string{}
						layer(labels, from, scopeLabels, "scope", hits)
						layer(labels, from, r.attrs, "resource", hits)
						layer(labels, from, p, "point", hits)
						s := written(m.name, labels)
						if seen[s] {
							hits["repeated series"]++
							continue
						}
						seen[s] = true
						series = append(series, s)
					}
				}
			}
		}
	}
	return series, hits
}

// layer sets the labels the list attrs, named what, wins: over the lists
// before it, every one; within it, the first usable attribute of each key.
func layer(labels, from map[string]string, attrs []mAttr, what string, hits map[string]int) {
	set := map[string]bool{}
	for _, a := range attrs {
		switch {
		case a.unknown:
			hits["value of no known kind"]++
		case a.key == "" || a.key == "__name__":
			hits["unusable key "+strconv.Quote(a.key)]++
		case set[a.key]:
			hits["repeated key in "+what]++
		default:
			if prev, ok := from[a.key]; ok {
				hits[what+" over "+prev]++
			}
			if a.value == "" {
				hits["empty value"]++
			}
			set[a.key] = true
			labels[a.key], from[a.key] = a.value, what
		}
	}
}

// written is a series in the notation of the tests; an empty value is no
// label.
func written(metric string, labels map[string]string) string {
	s := source.Series{Metric: metric}
	for _, name := range slices.Sorted(maps.Keys(labels)) {
		if labels[name] != "" {
			s.Labels = append(s.Labels, source.Label{Name: name, Value: labels[name]})
		}
	}
	return notation(s)
}

func TestStream_MatchesTheReferenceModel(t *testing.T) {
	const inputs = 1200
	hits := map[string]int{}
	for i := range inputs {
		g := gen{rand.New(rand.NewPCG(uint64(i), 1))}
		docs := g.docs()
		in := g.input(docs)

		series, _, err := stream(t, in)

		if err != nil {
			t.Fatalf("input %d: %v\n%s", i, err, in)
		}
		want, h := modelSeries(docs)
		if !slices.Equal(series, want) {
			t.Fatalf("input %d:\n%s\nseries %q\nmodel  %q", i, in, series, want)
		}
		// The model reads the input through encoding/json alike, as FuzzStream
		// has it do.
		if read, ok := modelInput([]byte(in)); !ok {
			t.Fatalf("input %d: the model declines it\n%s", i, in)
		} else if fromJSON, _ := modelSeries(read); !slices.Equal(fromJSON, want) {
			t.Fatalf("input %d: read through encoding/json, the model has %q, not %q", i, fromJSON, want)
		}
		for rule, n := range h {
			hits[rule] += n
		}
	}
	for _, rule := range []string{
		"point over resource", "point over scope", "resource over scope",
		"repeated key in point", "repeated key in resource", `unusable key ""`, `unusable key "__name__"`,
		"value of no known kind", "empty value", "repeated series",
	} {
		if hits[rule] == 0 {
			t.Errorf("no input met the rule %q", rule)
		}
	}
}

// gen writes random inputs from a small alphabet that meets every rule of
// how a series is made: keys repeated and unusable, empty values and values
// of no known kind, labels of each list colliding with the others' and with
// the scope's, several resources, scopes and metrics to a document, exports
// repeated, and each part written in each way it may be.
type gen struct{ r *rand.Rand }

var (
	genKeys   = []string{"a", "b", "otel.scope.name", "otel.scope.version", "__name__", ""}
	genValues = []string{"x", "y", "7", ""}
)

func (g gen) n(lo, hi int) int       { return lo + g.r.IntN(hi-lo+1) }
func (g gen) one(s ...string) string { return s[g.r.IntN(len(s))] }

func (g gen) attrs() []mAttr {
	out := make([]mAttr, g.n(0, 4))
	for i := range out {
		out[i] = mAttr{key: g.one(genKeys...), value: g.one(genValues...), unknown: g.r.IntN(6) == 0}
	}
	return out
}

func (g gen) docs() []mDoc {
	var docs []mDoc
	for range g.n(1, 4) {
		if len(docs) > 0 && g.r.IntN(3) == 0 {
			docs = append(docs, docs[g.r.IntN(len(docs))]) // an export repeated
			continue
		}
		d := make(mDoc, g.n(1, 3))
		for i := range d {
			r := mResource{attrs: g.attrs()}
			for range g.n(1, 3) {
				sc := mScope{name: g.one("", "s", "t"), version: g.one("", "1")}
				for range g.n(1, 3) {
					m := mMetric{name: g.one("m", "n", ""), kinded: g.r.IntN(8) != 0}
					for range g.n(1, 3) {
						m.points = append(m.points, g.attrs())
					}
					sc.metrics = append(sc.metrics, m)
				}
				r.scopes = append(r.scopes, sc)
			}
			d[i] = r
		}
		docs = append(docs, d)
	}
	return docs
}

// input writes docs as OTLP JSON, a document to a line.
func (g gen) input(docs []mDoc) string {
	var b strings.Builder
	for _, d := range docs {
		resources := make([]string, len(d))
		for i, r := range d {
			resources[i] = g.resource(r)
		}
		b.WriteString(`{"resourceMetrics":[` + strings.Join(resources, ",") + "]}\n")
	}
	return b.String()
}

// object writes the fields that are not "" in a random order.
func (g gen) object(fields ...string) string {
	kept := slices.DeleteFunc(fields, func(f string) bool { return f == "" })
	g.r.Shuffle(len(kept), func(i, j int) { kept[i], kept[j] = kept[j], kept[i] })
	return "{" + strings.Join(kept, ",") + "}"
}

// field writes "name":value; one that is empty is sometimes left out.
func (g gen) field(name, value string, empty bool) string {
	if empty && g.r.IntN(3) == 0 {
		return ""
	}
	return strconv.Quote(name) + ":" + value
}

// text writes a string; the empty one sometimes as null, which reads alike.
func (g gen) text(s string) string {
	if s == "" && g.r.IntN(2) == 0 {
		return "null"
	}
	return strconv.Quote(s)
}

func (g gen) list(attrs []mAttr) string {
	if len(attrs) == 0 {
		return g.one("[]", "null")
	}
	parts := make([]string, len(attrs))
	for i, a := range attrs {
		parts[i] = g.object(g.field("key", g.text(a.key), a.key == ""), g.field("value", g.value(a), !a.unknown && a.value == ""))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func (g gen) value(a mAttr) string {
	switch {
	case a.unknown:
		return g.one(`{"string_value":"x"}`, `{"futureValue":{}}`, `{"futureValue":null}`)
	case a.value == "":
		return g.one(`{}`, `null`, `{"stringValue":""}`, `{"stringValue":null}`, `{"intValue":null}`)
	case a.value == "7":
		return g.one(`{"intValue":"7"}`, `{"intValue":7}`, `{"stringValue":"7"}`)
	}
	return g.object(`"stringValue":`+strconv.Quote(a.value), g.one("", `"futureValue":1`))
}

func (g gen) resource(r mResource) string {
	scopes := make([]string, len(r.scopes))
	for i, sc := range r.scopes {
		scopes[i] = g.scope(sc)
	}
	empty := len(r.attrs) == 0
	body := g.object(g.field("attributes", g.list(r.attrs), empty), g.one("", `"droppedAttributesCount":0`))
	if empty {
		body = g.one(body, "null")
	}
	return g.object(g.field("resource", body, empty), `"scopeMetrics":[`+strings.Join(scopes, ",")+`]`, g.one("", `"schemaUrl":"u"`))
}

func (g gen) scope(sc mScope) string {
	metrics := make([]string, len(sc.metrics))
	for i, m := range sc.metrics {
		metrics[i] = g.metric(m)
	}
	empty := sc.name == "" && sc.version == ""
	// A scope's own attributes are not labels.
	body := g.object(g.field("name", g.text(sc.name), sc.name == ""), g.field("version", g.text(sc.version), sc.version == ""),
		g.field("attributes", g.list(g.attrs()), true))
	if empty {
		body = g.one(body, "null")
	}
	return g.object(g.field("scope", body, empty), `"metrics":[`+strings.Join(metrics, ",")+`]`)
}

func (g gen) metric(m mMetric) string {
	points := make([]string, len(m.points))
	for i, p := range m.points {
		points[i] = g.point(p)
	}
	kind := ""
	switch {
	case m.kinded:
		kind = strconv.Quote(g.one("gauge", "sum", "histogram", "exponentialHistogram", "summary")) + ":" +
			g.object(`"dataPoints":[`+strings.Join(points, ",")+`]`, g.one("", `"isMonotonic":true`))
	case g.r.IntN(2) == 0:
		kind = `"gauge":null`
	}
	return g.object(g.field("name", g.text(m.name), m.name == ""), kind, `"unit":"1"`)
}

func (g gen) point(p []mAttr) string {
	if len(p) == 0 && g.r.IntN(4) == 0 {
		return "null" // a data point without attributes
	}
	return g.object(g.field("attributes", g.list(p), len(p) == 0), `"timeUnixNano":"1"`, g.one(`"asDouble":1`, `"asInt":"2"`))
}

// modelInput reads an input the source accepted into the model through
// encoding/json rather than the scanner, for FuzzStream to hold the source
// to the model. It declines, with false, what the model does not cover: an
// object that repeats a key, which decoding into maps would hide; a value
// other than a string or a small integer, which the model does not render;
// and a key or metric name holding U+FFFD, which may stand for invalid
// UTF-8 that the source leaves out.
func modelInput(data []byte) ([]mDoc, bool) {
	if repeatsAKey(data) {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var docs []mDoc
	for {
		var o jsonObject
		switch err := dec.Decode(&o); {
		case err == io.EOF:
			return docs, true
		case err != nil:
			return nil, false
		}
		resources, ok := jsonList(o, "resourceMetrics")
		if !ok {
			return nil, false
		}
		var d mDoc
		for _, ro := range resources {
			r, ok := modelResource(ro)
			if !ok {
				return nil, false
			}
			d = append(d, r)
		}
		docs = append(docs, d)
	}
}

func modelResource(o jsonObject) (mResource, bool) {
	resource, okR := jsonField[jsonObject](o, "resource")
	attrs, okA := modelAttrs(resource)
	scopes, okS := jsonList(o, "scopeMetrics")
	r := mResource{attrs: attrs}
	if !okR || !okA || !okS {
		return r, false
	}
	for _, so := range scopes {
		scope, okO := jsonField[jsonObject](so, "scope")
		name, okN := jsonField[string](scope, "name")
		version, okV := jsonField[string](scope, "version")
		metrics, okL := jsonList(so, "metrics")
		if !okO || !okN || !okV || !okL {
			return r, false
		}
		sc := mScope{name: name, version: version}
		for _, mo := range metrics {
			m, ok := modelMetric(mo)
			if !ok {
				return r, false
			}
			sc.metrics = append(sc.metrics, m)
		}
		r.scopes = append(r.scopes, sc)
	}
	return r, true
}

type jsonObject = map[string]any

// jsonField reads field key of o as a T, null or absent as T's zero value.
func jsonField[T any](o jsonObject, key string) (T, bool) {
	var zero T
	if o[key] == nil {
		return zero, true
	}
	v, ok := o[key].(T)
	return v, ok
}

// jsonList reads field key of o as an array of objects, a null element as
// a nil one.
func jsonList(o jsonObject, key string) ([]jsonObject, bool) {
	arr, ok := jsonField[[]any](o, key)
	out := make([]jsonObject, len(arr))
	for i, e := range arr {
		if e != nil {
			out[i], ok = e.(jsonObject)
			if !ok {
				return nil, false
			}
		}
	}
	return out, ok
}

func modelMetric(o jsonObject) (mMetric, bool) {
	name, ok := jsonField[string](o, "name")
	m := mMetric{name: name}
	if !ok || strings.ContainsRune(name, utf8.RuneError) {
		return m, false
	}
	for _, kind := range []string{"gauge", "sum", "histogram", "exponentialHistogram", "summary"} {
		if o[kind] == nil {
			continue
		}
		body, okB := jsonField[jsonObject](o, kind)
		points, okP := jsonList(body, "dataPoints")
		if m.kinded || !okB || !okP {
			return m, false
		}
		m.kinded = true
		for _, p := range points {
			attrs, ok := modelAttrs(p)
			if !ok {
				return m, false
			}
			m.points = append(m.points, attrs)
		}
	}
	return m, true
}

// modelKinds are the kinds of an attribute value.
var modelKinds = []string{"stringValue", "boolValue", "intValue", "doubleValue", "arrayValue", "kvlistValue", "bytesValue"}

// smallInt is an integer the model renders: as written, it is as rendered.
var smallInt = regexp.MustCompile(`^(0|[1-9]\d{0,17})$`)

func modelAttrs(o jsonObject) ([]mAttr, bool) {
	list, ok := jsonField[[]any](o, "attributes")
	out := make([]mAttr, 0, len(list))
	for _, e := range list {
		ao, isObject := e.(jsonObject)
		key, okK := jsonField[string](ao, "key")
		value, okV := jsonField[jsonObject](ao, "value")
		if !isObject || !okK || !okV || strings.ContainsRune(key, utf8.RuneError) {
			return nil, false
		}
		a := mAttr{key: key}
		kind := ""
		for k, v := range value {
			switch {
			case !slices.Contains(modelKinds, k):
				a.unknown = true
			case v == nil:
			case kind != "":
				return nil, false
			default:
				kind = k
			}
		}
		switch kind {
		case "":
		case "stringValue":
			a.unknown = false
			if a.value, ok = value[kind].(string); !ok {
				return nil, false
			}
		case "intValue":
			a.unknown = false
			a.value = jsonText(value[kind])
			if !smallInt.MatchString(a.value) {
				return nil, false
			}
		default:
			return nil, false
		}
		out = append(out, a)
	}
	return out, ok
}

// jsonText is a string or number as text.
func jsonText(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	}
	return ""
}

// repeatsAKey reports whether an object in data repeats a key.
func repeatsAKey(data []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	var objects []map[string]bool // nil for an array
	wantKey := false
	for {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '{':
				objects, wantKey = append(objects, map[string]bool{}), true
				continue
			case '[':
				objects, wantKey = append(objects, nil), false
				continue
			}
			objects = objects[:len(objects)-1]
		} else if wantKey {
			keys, key := objects[len(objects)-1], tok.(string)
			if keys[key] {
				return true
			}
			keys[key], wantKey = true, false
			continue
		}
		// A value ended; in an object, a key comes next.
		wantKey = len(objects) > 0 && objects[len(objects)-1] != nil
	}
}
