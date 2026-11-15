package otlp

import (
	"context"
	"errors"
)

const (
	// maxReorderBytes is how much of a value, as written, is held while the
	// field that must come before it has not arrived; past it the order is
	// an error. Every producer checked writes the fields in protobuf order,
	// so only small objects ever need it.
	maxReorderBytes = 1 << 20
	// workPerCheck is how much work, counted in attributes read and labels
	// handled, passes between context checks, so that cancellation takes
	// effect after a bounded amount of work whatever the input is made of.
	workPerCheck = 1 << 15
)

var errSnakeCase = errors.New("field resource_metrics: OTLP JSON uses lowerCamelCase field names, resourceMetrics, " +
	"not the protobuf field names")

// walker reads OTLP documents from a scanner and hands every data point's
// series to the builder as soon as the data point is read. It holds one
// resource's labels, one scope, one metric's name and kind and one data
// point's labels at a time, each within its own limit.
type walker struct {
	ctx  context.Context
	sc   *scanner
	b    *builder
	path []segment

	resource       []tagged // the current resource's labels
	resourceIssues issues   // what was left out of them
	scope          scope
	shared         shared // the resource's and the scope's labels, once prepared
	point          []tagged

	listBuf      []byte // one attribute list, as written
	valueBuf     []byte // one attribute value, rendered
	unknownValue bool   // the value read last had no known kind somewhere
}

func newWalker(ctx context.Context, sc *scanner, b *builder) *walker {
	return &walker{ctx: ctx, sc: sc, b: b}
}

// charge counts work and checks the context once enough has passed.
func (w *walker) charge(n int) error {
	w.b.work += n
	if w.b.work < workPerCheck {
		return nil
	}
	w.b.work = 0
	return w.ctx.Err()
}

// document reads one ExportMetricsServiceRequest or MetricsData.
func (w *walker) document() error {
	var known, seen, metrics, other bool
	if c, err := w.sc.peek(); err == nil && c != '{' {
		return w.mismatch(c, "an object")
	}
	err := w.sc.object(func(key string) error {
		switch key {
		case "resourceMetrics":
			if err := w.once(&seen, key); err != nil {
				return err
			}
			known = true
			return w.in(key, func() error {
				return w.arrayOf(func() error { metrics = true; return w.resourceMetrics() })
			})
		case "resource_metrics":
			return errSnakeCase
		case "resourceSpans", "resourceLogs", "resourceProfiles":
			// One file exporter can serve the pipelines of several signals.
			known = true
			present, err := w.skipPresent()
			other = other || present
			return err
		}
		return w.sc.skip()
	})
	switch {
	case err != nil:
		return err
	case !metrics && other:
		w.b.otherSignals++
	case !known:
		w.b.unknownDocs++
	}
	return nil
}

// fields records which of an object's fields have been read.
type fields struct{ first, list bool }

// resourceMetrics reads one resource and its scopes. The resource must be
// known before a series is built, so scopeMetrics that come first are held
// until it arrives, within maxReorderBytes.
func (w *walker) resourceMetrics() error {
	w.resource, w.resourceIssues = w.resource[:0], issues{}
	var seen fields
	var held []byte
	var heldAt int64
	err := w.objectOrNull(func(key string) error {
		switch key {
		case "resource":
			if err := w.once(&seen.first, key); err != nil {
				return err
			}
			if err := w.in(key, w.resourceObject); err != nil {
				return err
			}
			return w.release(&held, heldAt, "scopeMetrics", w.scopeMetricsList)
		case "scopeMetrics":
			if err := w.once(&seen.list, key); err != nil {
				return err
			}
			if seen.first {
				return w.in(key, w.scopeMetricsList)
			}
			return w.hold(&held, &heldAt, "resource", key)
		}
		return w.sc.skip()
	})
	if err != nil {
		return err
	}
	// No resource at all: the held scopes have an empty one.
	return w.release(&held, heldAt, "scopeMetrics", w.scopeMetricsList)
}

func (w *walker) resourceObject() error {
	var seen bool
	return w.objectOrNull(func(key string) error {
		if key != "attributes" {
			return w.sc.skip()
		}
		if err := w.once(&seen, key); err != nil {
			return err
		}
		var err error
		w.resource, w.resourceIssues, err = w.attributes(key, w.resource[:0], fromResource)
		return err
	})
}

func (w *walker) scopeMetricsList() error { return w.arrayOf(w.scopeMetrics) }

// scopeMetrics reads one scope and its metrics, holding metrics that come
// before the scope as resourceMetrics holds scopes.
func (w *walker) scopeMetrics() error {
	var seen fields
	var held []byte
	var heldAt int64
	w.setScope(scope{})
	err := w.objectOrNull(func(key string) error {
		switch key {
		case "scope":
			if err := w.once(&seen.first, key); err != nil {
				return err
			}
			var sc scope
			if err := w.in(key, func() error { return w.scopeObject(&sc) }); err != nil {
				return err
			}
			w.setScope(sc)
			return w.release(&held, heldAt, "metrics", w.metricsList)
		case "metrics":
			if err := w.once(&seen.list, key); err != nil {
				return err
			}
			if seen.first {
				return w.in(key, w.metricsList)
			}
			return w.hold(&held, &heldAt, "scope", key)
		}
		return w.sc.skip()
	})
	if err != nil {
		return err
	}
	return w.release(&held, heldAt, "metrics", w.metricsList)
}

// scope is what identifies an instrumentation scope.
type scope struct{ name, version string }

func (w *walker) scopeObject(sc *scope) error {
	var seenName, seenVersion bool
	return w.objectOrNull(func(key string) error {
		var err error
		switch key {
		case "name":
			if err = w.once(&seenName, key); err == nil {
				sc.name, err = w.inValueString(key)
			}
		case "version":
			if err = w.once(&seenVersion, key); err == nil {
				sc.version, err = w.inValueString(key)
			}
		default:
			err = w.sc.skip()
		}
		return err
	})
}

// setScope makes sc the current scope; its shared labels are prepared when
// its first data point needs them.
func (w *walker) setScope(sc scope) {
	w.scope = sc
	w.shared.ready = false
}

// hold captures the value at the scanner, which needs the field first to
// be read before it, within maxReorderBytes.
func (w *walker) hold(held *[]byte, at *int64, first, key string) error {
	if _, err := w.sc.peek(); err != nil {
		return eofInside(err)
	}
	*at = w.sc.offset()
	raw, err := w.sc.captured(maxReorderBytes, nil)
	if errors.Is(err, errCaptureFull) {
		return w.orderError(first, key)
	}
	*held = raw
	return err
}

// release reads a held value, if any, as the field key, in place and with
// offsets as in the input.
func (w *walker) release(held *[]byte, at int64, key string, read func() error) error {
	raw := *held
	if raw == nil {
		return nil
	}
	*held = nil
	return w.inBytes(raw, at, func() error { return w.in(key, read) })
}

// inBytes runs read with the scanner on raw, the bytes at offset at of the
// input.
func (w *walker) inBytes(raw []byte, at int64, read func() error) error {
	outer := w.sc
	w.sc = newBytesScanner(raw, at)
	w.sc.depth = outer.depth
	defer func() { w.sc = outer }()
	return read()
}
