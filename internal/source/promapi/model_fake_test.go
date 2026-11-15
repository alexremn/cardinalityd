package promapi

import (
	"cmp"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
)

// Grafana Mimir 3.2.5's build info, as captured.
const mimirBuildInfo = `{"status":"success","data":{"application":"Grafana Mimir","version":"3.2.5","revision":"46f5839c",` +
	`"branch":"HEAD","goVersion":"go1.26.10","features":{"query_sharding":"true","ingest_storage":"false"}}}`

// modelBackend serves Grafana Mimir or Cortex from a set of metrics, the
// way they were seen to answer: build info (Mimir only, also outside the
// prefix), no TSDB status, the cardinality API with its limits (Mimir
// only), names, label values and series with limit and its warning, and a
// plain-text 401 without the tenant.
type modelBackend struct {
	t       *testing.T
	prefix  string
	metrics map[string][]map[string]string // metric → label sets, without __name__
	// mimir makes it Grafana Mimir; otherwise it answers build info with 404,
	// as Cortex does by default.
	mimir bool
	// cardinality enables Mimir's cardinality API for the tenant.
	cardinality bool
	// tenant, when set, is the X-Scope-OrgID every query needs.
	tenant string
	// omit is a label the cardinality API silently leaves out.
	omit string
	// clamp is a per-tenant cap on label values, announced the way Mimir
	// announces its clamp; 0 for none.
	clamp int
	// ignoreLimit makes the names list ignore limit.
	ignoreLimit bool
	// note is a warning the names list and label values answers carry.
	note string
}

func (b *modelBackend) handle(w http.ResponseWriter, _ *http.Request, req *request) {
	if req.Route == "/api/v1/status/buildinfo" && b.mimir {
		_, _ = io.WriteString(w, mimirBuildInfo)
		return
	}
	if !strings.HasPrefix(req.EscapedPath, b.prefix+"/") {
		writeText(w, http.StatusNotFound, promNotFound)
		return
	}
	queries := strings.HasPrefix(req.Route, "/api/v1/cardinality/") || strings.HasPrefix(req.Route, "/api/v1/label/") ||
		req.Route == "/api/v1/series" || req.Route == "/api/v1/metadata"
	if queries && b.tenant != "" && req.Header.Get("X-Scope-OrgID") != b.tenant {
		writeText(w, http.StatusUnauthorized, "no org id\n")
		return
	}
	switch {
	case strings.HasPrefix(req.Route, "/api/v1/cardinality/") && b.mimir:
		b.cardinalityAPI(w, req)
	case req.Route == "/api/v1/label/__name__/values":
		b.names(w, req)
	case strings.HasPrefix(req.Route, "/api/v1/label/"):
		b.labelValues(w, req)
	case req.Route == "/api/v1/series":
		b.series(w, req)
	case req.Route == "/api/v1/metadata":
		_, _ = io.WriteString(w, `{"status":"success","data":{}}`)
	default:
		writeText(w, http.StatusNotFound, promNotFound)
	}
}

func writeText(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, text)
}

func writeAny(t *testing.T, w http.ResponseWriter, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		t.Error(err)
	}
	_, _ = w.Write(b)
}

// sets returns the label sets, with __name__, of every series sel selects;
// an empty sel selects all.
func (b *modelBackend) sets(sel string) []map[string]string {
	var out []map[string]string
	for _, m := range slices.Sorted(maps.Keys(b.metrics)) {
		if sel != "" && metricOf(sel) != m {
			continue
		}
		for _, s := range b.metrics[m] {
			set := maps.Clone(s)
			set["__name__"] = m
			out = append(out, set)
		}
	}
	return out
}

func (b *modelBackend) cardinalityAPI(w http.ResponseWriter, req *request) {
	if got := req.Query.Get("count_method"); got != "active" {
		b.t.Errorf("%s: count_method = %q; want active", req.Route, got)
	}
	limit, err := strconv.Atoi(req.Query.Get("limit"))
	switch {
	case !b.cardinality:
		writeText(w, http.StatusBadRequest, "cardinality analysis is disabled for the tenant: other\n")
		return
	case err != nil || limit < 0:
		limit = 20
	case limit > maxMimirLimit:
		writeText(w, http.StatusBadRequest, "'limit' param cannot be greater than '500'\n")
		return
	}
	sets := b.sets(req.Query.Get("selector"))
	if req.Route == "/api/v1/cardinality/label_names" {
		b.cardinalityNames(w, sets, limit)
		return
	}
	names := req.Query["label_names[]"]
	if len(names) > maxLabelNamesPerRequest {
		writeText(w, http.StatusBadRequest, "label values cardinality request label names limit (limit: 100 actual: 101) exceeded\n")
		return
	}
	labels := []map[string]any{}
	for _, name := range names {
		counts := valueCounts(sets, name)
		if len(counts) == 0 || name == b.omit {
			continue
		}
		var series uint64
		top := []map[string]any{}
		for i, vc := range counts {
			series += vc.Series
			if i < limit {
				top = append(top, map[string]any{"label_value": vc.Value, "series_count": vc.Series})
			}
		}
		labels = append(labels, map[string]any{"label_name": name, "label_values_count": len(counts), "series_count": series, "cardinality": top})
	}
	writeAny(b.t, w, map[string]any{"series_count_total": len(b.sets("")), "labels": labels})
}

func (b *modelBackend) cardinalityNames(w http.ResponseWriter, sets []map[string]string, limit int) {
	type entry struct {
		Name  string `json:"label_name"`
		Count int    `json:"label_values_count"`
	}
	names := slices.Sorted(maps.Keys(labelNames(sets)))
	all := make([]entry, 0, len(names))
	for _, name := range names {
		all = append(all, entry{name, len(valueCounts(sets, name))})
	}
	slices.SortStableFunc(all, func(a, b entry) int { return cmp.Compare(b.Count, a.Count) })
	writeAny(b.t, w, map[string]any{"label_names_count": len(all), "cardinality": append([]entry{}, all[:min(len(all), limit)]...)})
}

func labelNames(sets []map[string]string) map[string]bool {
	out := map[string]bool{}
	for _, s := range sets {
		for k := range s {
			out[k] = true
		}
	}
	return out
}

// valueCounts counts the series per value of a label, by series desc, then
// value.
func valueCounts(sets []map[string]string, name string) []source.ValueCount {
	counts := map[string]uint64{}
	for _, s := range sets {
		if v, found := s[name]; found && v != "" {
			counts[v]++
		}
	}
	out := make([]source.ValueCount, 0, len(counts))
	for v, n := range counts {
		out = append(out, source.ValueCount{Value: v, Series: n})
	}
	sortTop(out)
	return out
}

// limited applies a request's limit, and the clamp, to a sorted list.
func (b *modelBackend) limited(list []string, req *request) (out, warnings []string) {
	limit, _ := strconv.Atoi(req.Query.Get("limit"))
	if b.clamp > 0 && (limit == 0 || limit > b.clamp) {
		// Sent whether or not anything is cut, in place of the usual warning.
		return list[:min(len(list), b.clamp)], []string{"results may be truncated due to querier.max-label-values-limit " +
			"(requested limit: " + strconv.Itoa(limit+1) + ", enforced: " + strconv.Itoa(b.clamp) + ")"}
	}
	if limit > 0 && len(list) > limit && !b.ignoreLimit {
		return list[:limit], []string{"results truncated due to limit"}
	}
	return list, nil
}

func (b *modelBackend) names(w http.ResponseWriter, req *request) {
	for _, p := range []string{"start", "end", "limit"} {
		if req.Query.Get(p) == "" {
			b.t.Errorf("names list without %s", p)
		}
	}
	names, warnings := b.limited(slices.Sorted(maps.Keys(b.metrics)), req)
	if b.note != "" {
		warnings = append(warnings, b.note)
	}
	writeAny(b.t, w, map[string]any{"status": "success", "data": names, "warnings": warnings})
}

func (b *modelBackend) labelValues(w http.ResponseWriter, req *request) {
	name := strings.TrimSuffix(strings.TrimPrefix(req.Route, "/api/v1/label/"), "/values")
	counts := valueCounts(b.sets(req.Query.Get("match[]")), name)
	values := make([]string, 0, len(counts))
	for _, vc := range counts {
		values = append(values, vc.Value)
	}
	slices.Sort(values)
	values, warnings := b.limited(values, req)
	if b.note != "" {
		warnings = append(warnings, b.note)
	}
	writeAny(b.t, w, map[string]any{"status": "success", "data": values, "warnings": warnings})
}

func (b *modelBackend) series(w http.ResponseWriter, req *request) {
	sets := b.sets(req.Form.Get("match[]"))
	limit, _ := strconv.Atoi(req.Form.Get("limit"))
	resp := map[string]any{"status": "success"}
	if limit > 0 && len(sets) > limit {
		sets = sets[:limit]
		resp["warnings"] = []string{"results truncated due to limit"}
	}
	resp["data"] = append([]map[string]string{}, sets...)
	writeAny(b.t, w, resp)
}

// fixtureMetrics is a small tenant: a metric with one exploding label, one
// with two low-cardinality labels, and a single series.
func fixtureMetrics() map[string][]map[string]string {
	big := make([]map[string]string, 300)
	for i := range big {
		big[i] = map[string]string{"id": "u" + strconv.Itoa(1000+i), "env": []string{"prod", "dev", "staging"}[i%3]}
	}
	return map[string][]map[string]string{
		"big_total": big,
		"http_requests_total": {
			{"code": "200", "method": "GET"}, {"code": "200", "method": "POST"},
			{"code": "500", "method": "GET"}, {"code": "404", "method": "GET"},
		},
		"up": {{"job": "a"}},
	}
}

// withTenant sends X-Scope-OrgID on every request, as --header does.
func withTenant(tenant string) func(*Options) {
	return func(o *Options) {
		base := o.HTTPClient.Transport
		o.HTTPClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			r = r.Clone(r.Context())
			r.Header.Set("X-Scope-OrgID", tenant)
			return base.RoundTrip(r)
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// both applies option modifiers in order.
func both(mods ...func(*Options)) func(*Options) {
	return func(o *Options) {
		for _, m := range mods {
			m(o)
		}
	}
}
