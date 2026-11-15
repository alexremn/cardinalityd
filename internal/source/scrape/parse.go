package scrape

import (
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"io"

	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/textparse"

	"github.com/alexremn/cardinalityd/internal/source"
)

// ctxCheckEvery is how many parser entries pass between context checks.
const ctxCheckEvery = 4096

// parse delivers every series of body to sink. On error the returned Stats
// still count what was delivered.
func parse(ctx context.Context, body []byte, contentType string, sink source.Sink) (source.Stats, error) {
	var stats source.Stats
	p, err := textparse.New(body, contentType, labels.NewSymbolTable(), textparse.ParserOptions{FallbackContentType: "text/plain"})
	// With a fallback content type New always returns a parser; the nil
	// cases guard against that changing.
	switch {
	case p == nil && err != nil:
		return stats, fmt.Errorf("parse exposition: %w", quotedError{err})
	case p == nil:
		return stats, errors.New("parse exposition: no parser for the content type")
	case err != nil:
		// A parser plus an error means the fallback content type was used.
		stats.Warnings = append(stats.Warnings, sanitize(err.Error()))
	}
	var (
		lbls labels.Labels
		buf  = make([]source.Label, 0, 16)
		// seen holds one hash per delivered series. Prometheus keeps a single
		// sample per series and scrape, so a repeated series is one series.
		// ponytail: an accidental 64-bit collision would drop a distinct
		// series; the odds are about 1 in a million at five million series.
		// Keep full keys if that ever matters.
		seen       = make(map[uint64]struct{})
		hash       = newSeriesHash()
		duplicates uint64
		types      = newTypeIndex()
	)
	for i := 0; ; i++ {
		if i%ctxCheckEvery == 0 {
			if err := ctx.Err(); err != nil {
				return stats, err
			}
		}
		entry, err := p.Next()
		if errors.Is(err, io.EOF) {
			if duplicates > 0 {
				stats.Warnings = append(stats.Warnings, fmt.Sprintf(
					"%d duplicate series ignored: a series can appear only once in an exposition", duplicates))
			}
			// An empty answer is valid, and is rarely what was meant.
			if stats.TotalSeries == 0 {
				stats.Warnings = append(stats.Warnings, "the exposition contains no series")
			}
			if types.overflow {
				stats.Warnings = append(stats.Warnings, fmt.Sprintf(
					"the exposition declares more than %d metric families; the types of the rest are unknown", maxFamilies))
			}
			stats.MetricTypes = types.resolve()
			return stats, nil
		}
		if err != nil {
			return stats, fmt.Errorf("parse exposition: %w", quotedError{err})
		}
		if entry == textparse.EntryType {
			types.declare(p.Type())
			continue
		}
		if entry != textparse.EntrySeries && entry != textparse.EntryHistogram {
			continue
		}
		p.Labels(&lbls)
		series, err := toSeries(lbls, buf[:0])
		if err != nil {
			return stats, fmt.Errorf("parse exposition: %w", err)
		}
		buf = series.Labels
		key := seriesKey(hash, series)
		if _, dup := seen[key]; dup {
			duplicates++
			continue
		}
		seen[key] = struct{}{}
		types.see(series.Metric)
		if err := sink.Series(series); err != nil {
			return stats, err
		}
		stats.TotalSeries++
	}
}

// newSeriesHash returns the hash of one run's series, seeded at random so
// that an exposition cannot be prepared to make two series collide.
func newSeriesHash() *maphash.Hash {
	var h maphash.Hash
	h.SetSeed(maphash.MakeSeed())
	return &h
}

// seriesKey hashes the identity of a series: its metric name and labels.
func seriesKey(h *maphash.Hash, s source.Series) uint64 {
	h.Reset()
	_, _ = h.WriteString(s.Metric)
	for _, l := range s.Labels {
		// 0xff cannot occur in a name or value: both are valid UTF-8.
		_ = h.WriteByte(0xff)
		_, _ = h.WriteString(l.Name)
		_ = h.WriteByte(0xff)
		_, _ = h.WriteString(l.Value)
	}
	return h.Sum64()
}

// toSeries converts parsed labels into a series in buf, enforcing what
// Prometheus enforces before it stores a series: a metric name, valid UTF-8
// names and values, and label names that occur once, whatever their values.
// Empty values mean "absent".
func toSeries(lbls labels.Labels, buf []source.Label) (source.Series, error) {
	if lbls.Get(model.MetricNameLabel) == "" {
		return source.Series{}, errors.New("series without a metric name")
	}
	if !lbls.IsValid(model.UTF8Validation) {
		return source.Series{}, fmt.Errorf("invalid metric or label name or value in %s", sanitize(lbls.String()))
	}
	var metric, prev, dup string
	lbls.Range(func(l labels.Label) {
		// Range yields names in order, so a repeat is always adjacent.
		if l.Name == prev {
			dup = l.Name
		}
		prev = l.Name
		switch {
		case l.Value == "":
		case l.Name == model.MetricNameLabel:
			metric = l.Value
		default:
			buf = append(buf, source.Label{Name: l.Name, Value: l.Value})
		}
	})
	if dup != "" {
		return source.Series{}, fmt.Errorf("label name %q is not unique in %s", sanitize(dup), sanitize(lbls.String()))
	}
	return source.Series{Metric: metric, Labels: buf}, nil
}
