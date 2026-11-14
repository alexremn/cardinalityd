package promapi

import (
	"context"
	"net/url"
	"strconv"

	"github.com/alexremn/cardinalityd/internal/source"
)

// maxMetadataFamilies is the number of metric families asked for in the
// metadata call.
const maxMetadataFamilies = 10000

// metadataEntry is the part of a metadata entry the tool reads; help and
// unit are skipped by the decoder.
type metadataEntry struct {
	Type string `json:"type"`
}

// metricTypes looks up the declared type of the targets' families in one
// call and resolves the targets' names against them. It returns nil when
// nothing is known.
//
// A failure is ignored, as for the build info: the types are informational,
// and a warning would fail every --strict run against a backend without the
// endpoint.
//
// ponytail: a backend with more than 10,000 metric families answers with a
// subset (Prometheus an arbitrary one, VictoriaMetrics the first by name),
// which leaves some types unknown; a per-metric lookup with metric=<family>
// would cover them at one request per metric.
func (s *Source) metricTypes(ctx context.Context, targets []target) map[string]string {
	query := url.Values{"limit": {strconv.Itoa(maxMetadataFamilies)}, "limit_per_metric": {"1"}}
	meta, err := getJSON[map[string][]metadataEntry](ctx, s.client, s.client.endpoint(query, "api", "v1", "metadata"))
	if err != nil {
		return nil
	}
	// TypeOf ignores values that are not one of the source.Type constants,
	// such as "unknown" or VictoriaMetrics' "gauge histogram".
	families := make(map[string]string, len(meta))
	for family, entries := range meta {
		if len(entries) > 0 {
			families[family] = entries[0].Type
		}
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
