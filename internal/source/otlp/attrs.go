package otlp

import (
	"errors"
	"fmt"

	"github.com/alexremn/cardinalityd/internal/source"
)

const (
	// maxAttributeBytes bounds one attribute, key and value, as written.
	// Backends cap a label value at 2 KiB (Mimir, Cortex) to 16 KiB, so a
	// larger attribute could not be stored anyway.
	maxAttributeBytes = 256 << 10
	// maxAttributeListBytes bounds one resource's, or one data point's,
	// attribute list as written; real resources carry a few KiB.
	maxAttributeListBytes = 1 << 20
	// maxResourceAttributes bounds a resource's attributes. A pod resource
	// with every Kubernetes label and annotation copied in, plus the
	// k8s.*, host, cloud, process and service attributes, comes to about
	// 150 in practice.
	maxResourceAttributes = 512
	// maxPointAttributes bounds a data point's attributes. Mimir and Cortex
	// store at most 30 labels per series by default.
	maxPointAttributes = 256
)

// issues says what was left out of a series' labels.
type issues struct {
	// badKey: an attribute whose key cannot be a label name.
	badKey bool
	// unknownKind: an attribute whose value is of no kind OTLP JSON knows.
	unknownKind string // its key; "" for none
}

func (i issues) or(other issues) issues {
	if i.unknownKind == "" {
		i.unknownKind = other.unknownKind
	}
	i.badKey = i.badKey || other.badKey
	return i
}

var errTooMany = errors.New("too many attributes")

// attributes reads the attribute list of field key into dst. The list is
// taken whole, within maxAttributeListBytes, and read in place.
func (w *walker) attributes(key string, dst []tagged, o origin) (_ []tagged, found issues, err error) {
	w.push(key)
	defer w.pop()
	c, err := w.sc.peek()
	switch {
	case err != nil:
		return dst, found, eofInside(err)
	case c == 'n':
		return dst, found, w.sc.literal("null")
	case c != '[':
		return dst, found, w.mismatch(c, "an array")
	}
	raw, err := w.sc.captured(maxAttributeListBytes, w.listBuf[:0])
	w.listBuf = raw
	if errors.Is(err, errCaptureFull) {
		return dst, found, w.limitError("an attribute list", maxAttributeListBytes)
	}
	if err != nil {
		return dst, found, err
	}
	limit := maxPointAttributes
	if o == fromResource {
		limit = maxResourceAttributes
	}
	read := 0
	err = w.inBytes(raw, w.sc.offset()-int64(len(raw)), func() error {
		return w.arrayOf(func() error {
			// Every element is work, whether or not it becomes a label.
			read++
			if read > limit {
				return errTooMany
			}
			t, issue, err := w.attribute(o)
			if issue == (issues{}) && err == nil {
				dst = append(dst, t)
			}
			found = found.or(issue)
			return err
		})
	})
	if errors.Is(err, errTooMany) {
		owner := "a data point"
		if o == fromResource {
			owner = "a resource"
		}
		err = fmt.Errorf("field %s: more than %d attributes, the most %s may have", w.field(), limit, owner)
	}
	return dst, found, eofInside(err)
}

// attribute reads one attribute, its key and value in either order, within
// maxAttributeBytes as written. An empty key, which the specification
// forbids, __name__, which the series contract reserves, and a key that is
// not valid UTF-8, which could read like another, cannot be label names;
// such an attribute, or one whose value is of no known kind, is reported
// and left out.
func (w *walker) attribute(o origin) (t tagged, found issues, err error) {
	c, err := w.sc.peek()
	if err != nil {
		return t, found, eofInside(err)
	}
	start := w.sc.offset()
	var key strResult
	var seenKey, seenValue bool
	w.valueBuf, w.unknownValue = w.valueBuf[:0], false
	if c != '{' {
		return t, found, w.mismatch(c, "an object")
	}
	err = w.sc.object(func(k string) error {
		switch k {
		case "key":
			if err := w.once(&seenKey, k); err != nil {
				return err
			}
			return w.in(k, func() error {
				var err error
				key, err = w.name("an attribute key")
				return err
			})
		case "value":
			if err := w.once(&seenValue, k); err != nil {
				return err
			}
			return w.in(k, func() error {
				var err error
				w.valueBuf, err = w.value(w.valueBuf, true)
				return wrapAttribute(err, seenKey, key.text, o)
			})
		}
		return w.sc.skip()
	})
	switch {
	case err != nil:
		return t, found, err
	case w.sc.offset()-start > maxAttributeBytes:
		return t, found, w.limitError("an attribute", maxAttributeBytes)
	case key.text == "" || key.text == metricNameLabel || key.replaced:
		found.badKey = true
	case w.unknownValue:
		found.unknownKind = key.text
	}
	return tagged{name: key.text, value: string(w.valueBuf), origin: o}, found, nil
}

// wrapAttribute names the attribute a value error belongs to, when its key
// came first.
func wrapAttribute(err error, haveKey bool, key string, o origin) error {
	if err == nil || !haveKey {
		return err
	}
	prefix := "attribute"
	if o == fromResource {
		prefix = "resource attribute"
	}
	return fmt.Errorf("%s %s: %w", prefix, quote(key), err)
}

// name reads a metric name or an attribute key: a string of at most
// source.MaxNameBytes once decoded, the most the analysis accepts. A longer
// one ends the run, as it would in the analysis.
func (w *walker) name(what string) (strResult, error) {
	c, err := w.sc.peek()
	switch {
	case err != nil:
		return strResult{}, eofInside(err)
	case c == 'n':
		return strResult{}, w.sc.literal("null")
	case c != '"':
		return strResult{}, w.mismatch(c, "a string")
	}
	// An escape takes at most six bytes for one byte it stands for.
	str, err := w.sc.str(6 * source.MaxNameBytes)
	if err == nil && (str.over || len(str.text) > source.MaxNameBytes) {
		err = fmt.Errorf("field %s: %s longer than %d bytes, the longest the analysis accepts", w.field(), what, source.MaxNameBytes)
	}
	return str, err
}
