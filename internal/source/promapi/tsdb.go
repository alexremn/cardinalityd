package promapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/alexremn/cardinalityd/internal/source"
)

const (
	// maxTSDBLimit is the largest limit Prometheus accepts on the TSDB
	// status endpoint; above it the request fails with 400.
	maxTSDBLimit = 10000
	// detectOnlyLimit is enough to tell the backends apart.
	detectOnlyLimit = 10
)

// errThanosReceive is a TSDB status listing one entry per tenant, as the
// remote-write port of Thanos Receive serves it.
var errThanosReceive = errors.New("the TSDB status lists one entry per tenant, as Thanos Receive does; " +
	"Thanos Receive has no query API and is not supported: point the tool at Thanos Query instead")

// nameCount is one entry of the TSDB status lists.
type nameCount struct {
	Name  string `json:"name"`
	Value uint64 `json:"value"`
}

type headStats struct {
	NumSeries uint64 `json:"numSeries"`
}

// tsdbStatus covers the TSDB status members of both backends; each leaves
// out the other's.
type tsdbStatus struct {
	HeadStats                    *headStats  `json:"headStats"`
	TotalSeries                  *uint64     `json:"totalSeries"`
	SeriesCountByMetricName      []nameCount `json:"seriesCountByMetricName"`
	SeriesCountByLabelName       []nameCount `json:"seriesCountByLabelName"`
	LabelValueCountByLabelName   []nameCount `json:"labelValueCountByLabelName"`
	SeriesCountByFocusLabelValue []nameCount `json:"seriesCountByFocusLabelValue"`
	SeriesCountByLabelValuePair  []nameCount `json:"seriesCountByLabelValuePair"`
}

// tsdbData is the data member of a TSDB status response. An array, one
// object per tenant, is recorded instead of decoded.
type tsdbData struct {
	tsdbStatus
	perTenant bool
}

// UnmarshalJSON decodes an object into tsdbStatus and only notes an array.
func (d *tsdbData) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '[' {
		d.perTenant = true
		return nil
	}
	return json.Unmarshal(b, &d.tsdbStatus)
}

// target is one metric to analyse.
type target struct {
	name     string
	reported uint64
}

// tsdbLimit is the list length requested from the TSDB status endpoint and
// the most metrics ever selected from it.
func tsdbLimit(o *Options) int {
	switch {
	case len(o.Metrics) > 0:
		return detectOnlyLimit
	case o.Limit == 0 || o.Limit > maxTSDBLimit:
		return maxTSDBLimit
	default:
		return o.Limit
	}
}

// fetchTSDBStatus sends the global TSDB status call. Prometheus reads limit
// and VictoriaMetrics reads topN; each ignores the other.
func (s *Source) fetchTSDBStatus(ctx context.Context) (tsdbStatus, error) {
	n := strconv.Itoa(tsdbLimit(&s.opts))
	// Four lists, from Prometheus and VictoriaMetrics, of at most the
	// largest N: it is one call per run, and a server that ignores a smaller
	// limit is still cut here rather than failing the run.
	d, err := s.tsdbCall(ctx, url.Values{"limit": {n}, "topN": {n}}, bodyLimit(4*maxTSDBLimit))
	switch {
	case err != nil:
		return tsdbStatus{}, err
	case d.perTenant:
		return tsdbStatus{}, errThanosReceive
	}
	return d.tsdbStatus, nil
}

// tsdbCall sends one TSDB status request. A response with warnings counts
// as failed: Thanos Query turns a failing store into a warning next to
// zeroed numbers.
func (s *Source) tsdbCall(ctx context.Context, q url.Values, limit int64) (tsdbData, error) {
	r, err := getResponse[tsdbData](ctx, s.client, s.client.endpoint(q, "api", "v1", "status", "tsdb"), limit)
	if err == nil && len(r.Warnings) > 0 {
		err = fmt.Errorf("the response has %d warnings, so its numbers are not used; the first: %s",
			len(r.Warnings), sanitize(r.Warnings[0]))
	}
	if err != nil {
		return tsdbData{}, fmt.Errorf("TSDB status: %w", err)
	}
	return r.Data, nil
}

// detect names the backend from the shape of its TSDB status and the
// version its build info reports: Thanos Query answers in Prometheus' shape
// with a 0.x version of its own. Without a version the two cannot be told
// apart, so the backend stays unnamed.
//
// The 0.x test holds while Thanos stays below 1.0. Nothing but the reported
// name depends on it: both are analysed the same way.
func detect(st *tsdbStatus, version string) (backend string, totalSeries uint64) {
	major, _, _ := strings.Cut(version, ".")
	switch {
	case st.HeadStats != nil && version == "":
		return "", st.HeadStats.NumSeries
	case st.HeadStats != nil && major == "0":
		return BackendThanos, st.HeadStats.NumSeries
	case st.HeadStats != nil:
		return BackendPrometheus, st.HeadStats.NumSeries
	case st.TotalSeries != nil:
		return BackendVictoriaMetrics, *st.TotalSeries
	default:
		return "", 0
	}
}

// selectTargets returns the named metrics, or the backend's metrics ranked by
// series count (desc, then name), at most limit of them even when a server
// returns a longer list than requested. It skips, and counts, names longer
// than the analysis accepts.
func selectTargets(o *Options, counts []nameCount, limit int) (targets []target, tooLong int) {
	if len(o.Metrics) > 0 {
		reported := make(map[string]uint64, len(counts))
		for _, c := range counts {
			if _, seen := reported[c.Name]; !seen {
				reported[c.Name] = c.Value
			}
		}
		out := make([]target, len(o.Metrics))
		for i, m := range o.Metrics {
			out[i] = target{name: m, reported: reported[m]}
		}
		return out, 0
	}
	ranked := slices.Clone(counts)
	slices.SortFunc(ranked, func(a, b nameCount) int {
		if c := cmp.Compare(b.Value, a.Value); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	limit = min(limit, len(ranked))
	out := make([]target, 0, limit)
	seen := make(map[string]bool, limit)
	for _, c := range ranked {
		if len(out) == limit {
			break
		}
		if c.Name == "" || seen[c.Name] {
			continue
		}
		seen[c.Name] = true
		if len(c.Name) > source.MaxNameBytes {
			tooLong++
			continue
		}
		out = append(out, target{name: c.Name, reported: c.Value})
	}
	return out, tooLong
}

// selectionWarnings explains a selection taken from the backend's list:
// how many names were skipped for their length, and a selection that came
// out empty, which would otherwise pass for a clean report.
func selectionWarnings(stats *source.Stats, targets []target, tooLong int) {
	switch {
	case tooLong > 0:
		stats.Warnings = append(stats.Warnings, fmt.Sprintf(
			"%d metric names the backend lists are longer than %d bytes and were skipped", tooLong, source.MaxNameBytes))
	case len(targets) > 0:
	case stats.TotalSeries > 0:
		stats.Warnings = append(stats.Warnings, fmt.Sprintf(
			"the backend lists no metrics, although it reports %d series", stats.TotalSeries))
	default:
		stats.Warnings = append(stats.Warnings, "the backend lists no metrics")
	}
}
