package otlp

import (
	"errors"
	"fmt"

	"github.com/alexremn/cardinalityd/internal/source"
)

// kinds are the data kinds of a metric, as OTLP JSON names them.
var kinds = map[string]bool{"gauge": true, "sum": true, "histogram": true, "exponentialHistogram": true, "summary": true}

// metricState is what is known of the metric being read.
type metricState struct {
	name     string
	hash     uint64 // of the name, once known
	haveName bool
	badName  bool   // the name is not valid UTF-8
	kind     string // the data kind's key, "" until one is read
	typ      string
	// points counts its data points; delivered says whether one of them was
	// a series not seen before.
	points    uint64
	delivered bool
}

func (w *walker) metricsList() error { return w.arrayOf(w.metric) }

// metric reads one metric. Its series need its name, so a data kind that
// comes before the name is held until it arrives, within maxReorderBytes.
func (w *walker) metric() error {
	var m metricState
	var held []byte
	var heldAt int64
	err := w.objectOrNull(func(key string) error {
		switch {
		case key == "name":
			if err := w.once(&m.haveName, key); err != nil {
				return err
			}
			if err := w.metricName(&m); err != nil {
				return err
			}
			return w.release(&held, heldAt, m.kind, func() error { return w.kind(&m) })
		case kinds[key]:
			if present, err := w.kindPresent(&m, key); err != nil || !present {
				return err
			}
			if m.haveName {
				return w.in(key, func() error { return w.kind(&m) })
			}
			return w.hold(&held, &heldAt, "name", key)
		}
		return w.sc.skip()
	})
	if err == nil && held != nil {
		// No name came: the data points are counted, and no series built.
		err = w.release(&held, heldAt, m.kind, func() error { return w.kind(&m) })
	}
	if err != nil {
		if m.name != "" {
			return fmt.Errorf("metric %s: %w", quote(m.name), err)
		}
		return err
	}
	w.b.metricDone(&m)
	return nil
}

// metricName reads the name. One longer than the analysis accepts ends the
// run, as the analysis would; one that is not valid UTF-8 could merge with
// another, so its metric is skipped.
func (w *walker) metricName(m *metricState) error {
	return w.in("name", func() error {
		str, err := w.name("a metric name")
		if err != nil {
			return err
		}
		if str.replaced {
			m.badName = true
			return nil
		}
		m.name = str.text
		if m.name != "" {
			m.hash = w.b.metricHash(m.name)
		}
		return nil
	})
}

// kindPresent checks a data kind's key. A null value is no kind, as for an
// absent key.
func (w *walker) kindPresent(m *metricState, key string) (bool, error) {
	if c, err := w.sc.peek(); err == nil && c == 'n' {
		return false, w.sc.literal("null")
	}
	switch {
	case m.kind == key:
		return false, w.dup(key)
	case m.kind != "":
		return false, errors.New("it sets more than one of gauge, sum, histogram, exponentialHistogram and summary")
	}
	m.kind = key
	return true, nil
}

// kind reads a data kind's object: its data points and, for a sum, whether
// it is monotonic, which may come before or after the data points.
func (w *walker) kind(m *metricState) error {
	var seenPoints, seenMonotonic, monotonic bool
	err := w.objectOrNull(func(key string) error {
		switch {
		case key == "dataPoints":
			if err := w.once(&seenPoints, key); err != nil {
				return err
			}
			return w.in(key, func() error { return w.arrayOf(func() error { return w.dataPoint(m) }) })
		case key == "isMonotonic" && m.kind == "sum":
			if err := w.once(&seenMonotonic, key); err != nil {
				return err
			}
			var err error
			monotonic, err = w.inBool(key)
			return err
		}
		return w.sc.skip()
	})
	m.typ = typeOf(m.kind, monotonic)
	return err
}

func typeOf(kind string, monotonic bool) string {
	switch {
	case kind == "sum" && monotonic:
		return source.TypeCounter
	case kind == "gauge", kind == "sum":
		return source.TypeGauge
	case kind == "summary":
		return source.TypeSummary
	}
	return source.TypeHistogram
}

// dataPoint reads one data point and delivers its series. Only its
// attributes are kept; values, timestamps and exemplars are skipped.
func (w *walker) dataPoint(m *metricState) error {
	w.b.points++
	m.points++
	w.point = w.point[:0]
	var seen bool
	var found issues
	err := w.objectOrNull(func(key string) error {
		if key != "attributes" {
			return w.sc.skip()
		}
		if err := w.once(&seen, key); err != nil {
			return err
		}
		var err error
		w.point, found, err = w.attributes(key, w.point[:0], fromPoint)
		return err
	})
	if err == nil && m.name != "" && !m.badName {
		var delivered bool
		delivered, err = w.b.series(m, w.point, w.prepared(), found.or(w.resourceIssues))
		m.delivered = m.delivered || delivered
	}
	if err != nil {
		return err
	}
	return w.charge(1 + len(w.point))
}

// prepared returns the current scope's shared labels, preparing them on
// the scope's first data point.
func (w *walker) prepared() *shared {
	if !w.shared.ready {
		w.b.prepare(&w.shared, w.resource, w.scope)
	}
	return &w.shared
}
