package promapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/alexremn/cardinalityd/internal/source"
)

const (
	// bytesPerSeries and seriesSlack size the guard on a series response:
	// generous for real label sets, finite for a server that ignores limit.
	bytesPerSeries = 8192
	seriesSlack    = 1 << 20
	// maxValueBytes bounds one series object, warning or skipped member.
	maxValueBytes = 1 << 20
	// maxKeptWarnings bounds the warnings kept from one series response.
	maxKeptWarnings = 10
)

// clampWarning is the warning Grafana Mimir adds when a per-tenant limit
// lowered the requested one, as in "results may be truncated due to
// querier.max-series-query-limit (requested limit: 1000002, enforced: 1000)".
// It is sent whether or not anything was cut.
var clampWarning = regexp.MustCompile(`may be truncated .*\benforced: (\d+)\)`)

// cutFrom reports whether a server warning says results were cut, and from
// how many results on that holds. A plain truncation warning holds at any
// size. A clamp warning holds only for a response with as many results as
// the enforced limit: with fewer, the server returned everything it had.
func cutFrom(warning string) (from int, isCut bool) {
	if !strings.Contains(warning, "truncated") {
		return 0, false
	}
	m := clampWarning.FindStringSubmatch(warning)
	if m == nil {
		return 0, true
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, true
	}
	return n, true
}

// cutBy reports whether any of the warnings says a response of n results
// was cut.
func cutBy(warnings []string, n int) bool {
	for _, w := range warnings {
		if from, isCut := cutFrom(w); isCut && n >= from {
			return true
		}
	}
	return false
}

// keptWarnings returns what a response's warnings say besides a cut, which
// the caller reports in its own words: sanitised, at most maxKeptWarnings
// of them, and a count of the rest.
func keptWarnings(warnings []string) []string {
	var out []string
	dropped := 0
	for _, w := range warnings {
		switch _, isCut := cutFrom(w); {
		case isCut:
		case len(out) < maxKeptWarnings:
			out = append(out, sanitize(w))
		default:
			dropped++
		}
	}
	if dropped > 0 {
		out = append(out, fmt.Sprintf("… and %d more", dropped))
	}
	return out
}

// seriesResult is what a series response says besides the series.
type seriesResult struct {
	truncated bool
	warnings  []string
}

// seriesBodyLimit is the most bytes read from one series response.
func seriesBodyLimit(maxSeries int) int64 {
	if maxSeries >= (math.MaxInt64-seriesSlack)/bytesPerSeries-1 {
		return math.MaxInt64 - 1
	}
	return int64(maxSeries+1)*bytesPerSeries + seriesSlack
}

// fetchSeries streams one metric's series to emit. Asking for one series
// more than the cap tells a full result from a truncated one.
func (s *Source) fetchSeries(ctx context.Context, w window, metric string, emit func(source.Series) error) (seriesResult, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	maxSeries := s.opts.MaxSeriesPerMetric
	form := url.Values{
		"match[]": {metricSelector(metric)},
		"start":   {w.start},
		"end":     {w.end},
		"limit":   {strconv.Itoa(min(maxSeries, math.MaxInt-1) + 1)},
		// Thanos Query answers a timeout or an unavailable store with an
		// empty success unless told otherwise; the others ignore it.
		"partial_response": {"false"},
	}
	resp, err := s.client.do(ctx, http.MethodPost, s.client.endpoint(nil, "api", "v1", "series"), form)
	if err != nil {
		return seriesResult{}, err
	}
	// Closing an unread body drops the connection instead of draining it,
	// which is what a truncated stream wants.
	defer func() { _ = resp.Body.Close() }()
	body := newBoundedReader(resp.Body, seriesBodyLimit(maxSeries), maxValueBytes)
	res, err := decodeSeries(body, metric, maxSeries, emit)
	if err != nil {
		return res, fmt.Errorf("decode series response: %w", err)
	}
	return res, nil
}

// decodeSeries reads a series response token by token, so memory stays
// bounded by one series however long the response is. It delivers at most
// maxSeries series and stops reading as soon as it sees one more.
func decodeSeries(r *boundedReader, metric string, maxSeries int, emit func(source.Series) error) (seriesResult, error) {
	d := seriesDecoder{dec: json.NewDecoder(r), r: r, metric: metric, max: maxSeries, emit: emit, cutAt: -1}
	err := d.run()
	// A cut a warning reports from a size on applies once the whole response
	// is counted; the warnings may come before or after the data.
	if !d.res.truncated && d.cutAt >= 0 && d.delivered+d.foreign >= d.cutAt {
		d.res.truncated = true
		if d.cutText != "" {
			d.res.warnings = append(d.res.warnings, d.cutText)
		}
	}
	// Neither cut may pass unnoticed: a server ignoring the matcher must not
	// just make the metric look smaller.
	if d.dropped > 0 {
		d.res.warnings = append(d.res.warnings, fmt.Sprintf("… and %d more", d.dropped))
	}
	if d.foreign > 0 {
		d.res.warnings = append(d.res.warnings, fmt.Sprintf("%d series of other metrics in the response were ignored", d.foreign))
	}
	return d.res, err
}

type seriesDecoder struct {
	dec       *json.Decoder
	r         *boundedReader
	metric    string
	max       int
	delivered int
	foreign   int // series of other metrics skipped
	dropped   int // server warnings beyond maxKeptWarnings
	cutAt     int // series count from which a warning reports a cut; -1 none
	cutText   string
	stopped   bool
	emit      func(source.Series) error
	env       apiEnvelope
	res       seriesResult
}

func (d *seriesDecoder) run() error {
	if err := expectDelim(d.dec, '{'); err != nil {
		return err
	}
	hasStatus := false
	for d.dec.More() {
		tok, err := nextToken(d.dec)
		if err != nil {
			return err
		}
		key, _ := tok.(string) // inside an object, Token yields string keys or an error
		hasStatus = hasStatus || key == "status"
		if err := d.member(key); err != nil {
			return err
		}
		if d.stopped {
			// Only a status already seen can be checked; the rest is unread.
			if hasStatus && d.env.Status != "success" {
				return apiStatusError(&d.env)
			}
			return nil
		}
	}
	if err := expectDelim(d.dec, '}'); err != nil {
		return err
	}
	if !hasStatus || d.env.Status != "success" {
		return apiStatusError(&d.env)
	}
	return nil
}

func (d *seriesDecoder) member(key string) error {
	switch key {
	case "status":
		return decodeString(d.dec, "status", &d.env.Status)
	case "errorType":
		return decodeString(d.dec, "errorType", &d.env.ErrorType)
	case "error":
		return decodeString(d.dec, "error", &d.env.Error)
	case "warnings":
		return d.warnings()
	case "data":
		return d.data()
	default:
		return skipValue(d.dec)
	}
}

func (d *seriesDecoder) warnings() error {
	if isArray, err := openArray(d.dec); err != nil || !isArray {
		return err
	}
	for i := 0; d.dec.More(); i++ {
		var w string
		if err := d.dec.Decode(&w); err != nil {
			return fmt.Errorf("warning %d: %w", i, err)
		}
		d.r.reset()
		from, isCut := cutFrom(w)
		switch {
		case isCut && (d.cutAt < 0 || from < d.cutAt):
			d.cutAt = from
			// A plain truncation needs no explanation; a server-side cap
			// below the requested limit does.
			d.cutText = ""
			if from > 0 {
				d.cutText = sanitize(w)
			}
		case isCut:
		case len(d.res.warnings) < maxKeptWarnings:
			d.res.warnings = append(d.res.warnings, sanitize(w))
		default:
			d.dropped++
		}
	}
	return expectDelim(d.dec, ']')
}

func (d *seriesDecoder) data() error {
	if isArray, err := openArray(d.dec); err != nil || !isArray {
		return err
	}
	for i := 0; d.dec.More(); i++ {
		ser, ok, err := d.element()
		if err != nil {
			return fmt.Errorf("series %d: %w", i, err)
		}
		d.r.reset()
		if !ok {
			d.foreign++
			continue
		}
		if d.delivered == d.max {
			d.res.truncated, d.stopped = true, true
			return nil
		}
		if err := d.emit(ser); err != nil {
			return err
		}
		d.delivered++
	}
	return expectDelim(d.dec, ']')
}

// element reads one label set token by token, which keeps JSON order: a
// repeated label name keeps its first value. It reports false for a set
// that belongs to another metric.
func (d *seriesDecoder) element() (source.Series, bool, error) {
	if err := expectDelim(d.dec, '{'); err != nil {
		return source.Series{}, false, err
	}
	name, hasName := "", false
	labels := make([]source.Label, 0, 8)
	for d.dec.More() {
		k, err := nextToken(d.dec)
		if err != nil {
			return source.Series{}, false, err
		}
		v, err := nextToken(d.dec)
		if err != nil {
			return source.Series{}, false, err
		}
		value, isString := v.(string)
		if !isString && v != nil {
			return source.Series{}, false, fmt.Errorf("label value is not a string, got %T", v)
		}
		switch key, _ := k.(string); {
		case key == "__name__":
			if !hasName {
				name, hasName = value, true
			}
		case key != "":
			labels = append(labels, source.Label{Name: key, Value: value})
		}
	}
	if err := expectDelim(d.dec, '}'); err != nil {
		return source.Series{}, false, err
	}
	if name != "" && name != d.metric {
		return source.Series{}, false, nil
	}
	return source.Series{Metric: d.metric, Labels: uniqueSorted(labels)}, true, nil
}

// uniqueSorted sorts labels by name, keeps the first occurrence of each name
// and then drops empty values, since an empty value means the label is absent.
func uniqueSorted(labels []source.Label) []source.Label {
	slices.SortStableFunc(labels, func(a, b source.Label) int { return strings.Compare(a.Name, b.Name) })
	out := make([]source.Label, 0, len(labels))
	for i, l := range labels {
		if (i == 0 || l.Name != labels[i-1].Name) && l.Value != "" {
			out = append(out, l)
		}
	}
	return out
}

func decodeString(dec *json.Decoder, what string, dst *string) error {
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// skipValue consumes one JSON value of any shape token by token.
func skipValue(dec *json.Decoder) error {
	depth := 0
	for {
		tok, err := nextToken(dec)
		if err != nil {
			return err
		}
		switch tok {
		case json.Delim('{'), json.Delim('['):
			depth++
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
		if depth == 0 {
			return nil
		}
	}
}

// openArray consumes the start of an array; it reports false for null.
func openArray(dec *json.Decoder) (bool, error) {
	tok, err := nextToken(dec)
	if err != nil {
		return false, err
	}
	if tok == nil {
		return false, nil
	}
	if tok != json.Delim('[') {
		return false, fmt.Errorf("expected array, got %T", tok)
	}
	return true, nil
}

// expectDelim consumes one delimiter. Errors name the token's type, never
// its server-provided text.
func expectDelim(dec *json.Decoder, want json.Delim) error {
	tok, err := nextToken(dec)
	if err != nil {
		return err
	}
	if tok != want {
		return fmt.Errorf("expected %v, got %T", want, tok)
	}
	return nil
}

// metricSelector matches exactly one metric name. strconv.Quote yields a
// valid PromQL string literal whatever the name contains.
func metricSelector(metric string) string {
	return "{__name__=" + strconv.Quote(metric) + "}"
}

// nextToken is dec.Token with the end of input reported as unexpected: every
// caller still expects more of the response.
func nextToken(dec *json.Decoder) (json.Token, error) {
	tok, err := dec.Token()
	if errors.Is(err, io.EOF) {
		return nil, io.ErrUnexpectedEOF
	}
	return tok, err
}
