package promapi

import (
	"bytes"
	"slices"
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
)

func FuzzSeriesStream(f *testing.F) {
	for _, seed := range []string{
		promSeriesTruncated,
		seriesBody(numbered("m", 5)...),
		`{"warnings":["x"],"data":[{"__name__":"m","a":""},{"b":"c","a":"d"}],"status":"success"}`,
		`{"status":"success","data":[{"__name__":"other"}],"x":{"y":[1,2,{"z":null}]}}`,
		`{"status":"success","data":[{"a":"1","a":"2","__name__":"m","__name__":"x","b":""}]}`,
		`{"status":"error","errorType":"bad_data","error":"boom"}`,
		`{"status":"success","data":[{"a":"1"},`,
		`{"status":"success","data":[{"a":"1"},{"a":"2"}],"warnings":["` + clamp(2) + `"]}`,
		`{"warnings":["` + clamp(9) + `","results truncated due to limit"],"status":"success","data":[{"a":"1"}]}`,
		`[]`,
		``,
	} {
		f.Add([]byte(seed))
	}
	const maxSeries = 3
	f.Fuzz(func(t *testing.T, body []byte) {
		delivered := 0
		r := newBoundedReader(bytes.NewReader(body), seriesBodyLimit(maxSeries), maxValueBytes)
		_, _ = decodeSeries(r, "m", maxSeries, func(s source.Series) error {
			delivered++
			if delivered > maxSeries {
				t.Fatalf("delivered %d series; cap is %d", delivered, maxSeries)
			}
			checkSeries(t, s)
			return nil
		})
	})
}

func FuzzMetadataStream(f *testing.F) {
	for _, seed := range []string{
		promMetadata,
		vmMetadata,
		`{"status":"success","data":{"m":[{"type":"counter"},{"type":"gauge"}],"m":[{"type":"counter"}],"x":[{"help":"h"}]}}`,
		`{"data":{"m_total":null,"m":[]},"status":"success"}`,
		`{"status":"error","errorType":"bad_data","error":"x"}`,
		`{"status":"success","data":{"m":[{"type":"coun`,
		`{"status":"success","data":{}}`,
		``,
	} {
		f.Add([]byte(seed))
	}
	keep := candidateFamilies([]target{{name: "m"}, {name: "m_total"}})
	f.Fuzz(func(t *testing.T, body []byte) {
		r := newBoundedReader(bytes.NewReader(body), metadataBodyLimit, maxValueBytes)
		families, err := decodeMetadata(r, keep)
		if err != nil && families != nil {
			t.Fatalf("decodeMetadata returned families %v with error %v", families, err)
		}
		for family, typ := range families {
			if !keep[family] {
				t.Fatalf("family %q was retained but is not a candidate", family)
			}
			if typ != "" && !slices.Contains(metricTypeNames, typ) {
				t.Fatalf("family %q has type %q, which is none of the seven", family, typ)
			}
		}
	})
}

// checkSeries asserts the invariants source.Series documents.
func checkSeries(t *testing.T, s source.Series) {
	t.Helper()
	if s.Metric != "m" {
		t.Fatalf("metric = %q; want the requested m", s.Metric)
	}
	for i, l := range s.Labels {
		if l.Name == "" || l.Name == "__name__" || l.Value == "" {
			t.Fatalf("invalid label %+v in %+v", l, s)
		}
		if i > 0 && s.Labels[i-1].Name >= l.Name {
			t.Fatalf("labels not strictly sorted: %+v", s.Labels)
		}
	}
}
