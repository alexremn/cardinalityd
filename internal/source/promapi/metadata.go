package promapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/alexremn/cardinalityd/internal/source"
)

// maxMetadataFamilies is the number of metric families asked for in the
// metadata call. A response listing that many may be a subset.
const maxMetadataFamilies = 10000

// metricTypeNames are the types a family can declare.
var metricTypeNames = []string{
	source.TypeCounter, source.TypeGauge, source.TypeHistogram, source.TypeGaugeHistogram,
	source.TypeSummary, source.TypeInfo, source.TypeStateSet,
}

// errMetadataSubset stops reading a metadata response that lists
// maxMetadataFamilies families.
var errMetadataSubset = errors.New("the metadata response may list only some families")

// metricTypes looks up the declared type of the targets' families in one
// call and resolves the targets' names against them. It returns nil when
// nothing is known.
//
// A failure is ignored, as for the build info: the types are informational,
// and a warning would fail every --strict run against a backend without the
// endpoint.
//
// There is no limit_per_metric: when scrape targets declare a family
// differently, which entry Prometheus kept would decide the type.
//
// ponytail: a backend with 10,000 or more metric families answers with a
// subset (Prometheus an arbitrary one that changes between calls), so no
// types are reported at all rather than types that flicker between runs;
// per-metric lookups with metric=<family> inside the workers would cover
// them at one request per metric.
func (s *Source) metricTypes(ctx context.Context, targets []target) map[string]string {
	query := url.Values{"limit": {strconv.Itoa(maxMetadataFamilies)}}
	resp, err := s.client.do(ctx, http.MethodGet, s.client.endpoint(query, "api", "v1", "metadata"), nil)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	families, err := decodeMetadata(newBoundedReader(resp.Body, smallBodyLimit, maxValueBytes), candidateFamilies(targets))
	if err != nil {
		return nil
	}
	var types map[string]string
	for _, t := range targets {
		if typ := source.TypeOf(families, t.name); typ != "" {
			if types == nil {
				types = map[string]string{}
			}
			types[t.name] = typ
		}
	}
	return types
}

// candidateFamilies lists the families whose type can decide a target's:
// its own name, and the family source.TypeOf derives it from by a suffix.
func candidateFamilies(targets []target) map[string]bool {
	out := make(map[string]bool, 2*len(targets))
	probe := map[string]string{}
	for _, t := range targets {
		out[t.name] = true
		for i := range len(t.name) {
			if t.name[i] != '_' {
				continue
			}
			family := t.name[:i]
			for _, typ := range metricTypeNames {
				clear(probe)
				probe[family] = typ
				if source.TypeOf(probe, t.name) == typ {
					out[family] = true
					break
				}
			}
		}
	}
	return out
}

// metadataDecoder reads a metadata response token by token. Families that
// are not candidates are skipped without being retained, so memory stays
// bounded by the number of selected metrics whatever the server sends.
type metadataDecoder struct {
	dec    *json.Decoder
	r      *boundedReader
	keep   map[string]bool
	types  map[string]string // family → the type its entries agree on, or ""
	listed int
	status string
}

// decodeMetadata returns the agreed type of each family in keep that the
// response lists; "" stands for none.
func decodeMetadata(r *boundedReader, keep map[string]bool) (map[string]string, error) {
	d := metadataDecoder{dec: json.NewDecoder(r), r: r, keep: keep, types: map[string]string{}}
	if err := d.run(); err != nil {
		return nil, err
	}
	return d.types, nil
}

func (d *metadataDecoder) run() error {
	if err := expectDelim(d.dec, '{'); err != nil {
		return err
	}
	for d.dec.More() {
		tok, err := nextToken(d.dec)
		if err != nil {
			return err
		}
		switch key, _ := tok.(string); key {
		case "status":
			err = decodeString(d.dec, "status", &d.status)
		case "data":
			err = d.data()
		default:
			err = skipValue(d.dec)
		}
		if err != nil {
			return err
		}
		d.r.reset()
	}
	if err := expectDelim(d.dec, '}'); err != nil {
		return err
	}
	if d.status != "success" {
		return fmt.Errorf("API status %q", sanitize(d.status))
	}
	return nil
}

// data reads the family → entries object.
func (d *metadataDecoder) data() error {
	tok, err := nextToken(d.dec)
	switch {
	case err != nil:
		return err
	case tok == nil:
		return nil
	case tok != json.Delim('{'):
		return fmt.Errorf("data: expected {, got %T", tok)
	}
	for d.dec.More() {
		tok, err := nextToken(d.dec)
		if err != nil {
			return err
		}
		family, _ := tok.(string) // inside an object, Token yields string keys or an error
		d.listed++
		if d.listed >= maxMetadataFamilies {
			return errMetadataSubset
		}
		if !d.keep[family] {
			err = skipValue(d.dec)
		} else {
			err = d.family(family)
		}
		if err != nil {
			return fmt.Errorf("family %d: %w", d.listed, err)
		}
		d.r.reset()
	}
	return expectDelim(d.dec, '}')
}

// family records the type a family's entries agree on. A family listed
// twice is one family, so its entries must agree across both.
func (d *metadataDecoder) family(name string) error {
	typ, err := d.entries()
	if err != nil {
		return err
	}
	if prev, seen := d.types[name]; seen && prev != typ {
		typ = ""
	}
	d.types[name] = typ
	return nil
}

// entries returns the type all entries agree on, or "" when they disagree,
// none is one of the seven types, or there are none. Entry order never
// decides.
func (d *metadataDecoder) entries() (string, error) {
	if isArray, err := openArray(d.dec); err != nil || !isArray {
		return "", err
	}
	agreed, mixed := "", false
	for i := 0; d.dec.More(); i++ {
		typ, err := d.entryType()
		if err != nil {
			return "", fmt.Errorf("entry %d: %w", i, err)
		}
		if i == 0 {
			agreed = typ
		}
		mixed = mixed || typ != agreed
	}
	if err := expectDelim(d.dec, ']'); err != nil {
		return "", err
	}
	if mixed || !slices.Contains(metricTypeNames, agreed) {
		return "", nil
	}
	return agreed, nil
}

// entryType reads one entry and returns its type; help and unit are skipped.
func (d *metadataDecoder) entryType() (string, error) {
	if err := expectDelim(d.dec, '{'); err != nil {
		return "", err
	}
	typ := ""
	for d.dec.More() {
		tok, err := nextToken(d.dec)
		if err != nil {
			return "", err
		}
		if key, _ := tok.(string); key == "type" {
			err = decodeString(d.dec, "type", &typ)
		} else {
			err = skipValue(d.dec)
		}
		if err != nil {
			return "", err
		}
	}
	if err := expectDelim(d.dec, '}'); err != nil {
		return "", err
	}
	// VictoriaMetrics (seen on v1.156.0) spells the gauge histogram type
	// with a space.
	if typ == "gauge histogram" {
		typ = source.TypeGaugeHistogram
	}
	return typ, nil
}
