package promapi

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
)

func decodeBody(body string, maxSeries int) ([]source.Series, seriesResult, error) {
	var got []source.Series
	r := newBoundedReader(strings.NewReader(body), 1<<20, maxValueBytes)
	res, err := decodeSeries(r, "m", maxSeries, func(s source.Series) error {
		got = append(got, s)
		return nil
	})
	return got, res, err
}

func lbl(pairs ...string) []source.Label {
	out := make([]source.Label, 0, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, source.Label{Name: pairs[i], Value: pairs[i+1]})
	}
	return out
}

func TestDecodeSeries(t *testing.T) {
	m := func(pairs ...string) source.Series { return source.Series{Metric: "m", Labels: lbl(pairs...)} }
	tests := []struct {
		name      string
		body      string
		max       int
		want      []source.Series
		truncated bool
		warnings  []string
		wantErr   string
	}{
		{name: "labels sorted, empty values and names dropped",
			body: `{"status":"success","data":[{"z":"1","__name__":"m","a":"2","e":"","":"x"}]}`,
			want: []source.Series{m("a", "2", "z", "1")}},
		{name: "missing name means the requested metric",
			body: `{"status":"success","data":[{"a":"1"},{"__name__":"","b":"2"}]}`,
			want: []source.Series{m("a", "1"), m("b", "2")}},
		{name: "repeated label name keeps its first value",
			body: `{"status":"success","data":[{"b":"1","a":"x","b":"2","a":"y"}]}`,
			want: []source.Series{m("a", "x", "b", "1")}},
		{name: "repeated label name with an empty first value is absent",
			body: `{"status":"success","data":[{"a":"","a":"2","c":"3"}]}`,
			want: []source.Series{m("c", "3")}},
		{name: "repeated __name__ keeps the first",
			body: `{"status":"success","data":[{"__name__":"m","__name__":"other","a":"1"},{"__name__":"other","__name__":"m"}]}`,
			want: []source.Series{m("a", "1")}, warnings: []string{"1 series of other metrics in the response were ignored"}},
		{name: "null label value is absent",
			body: `{"status":"success","data":[{"a":null,"b":"1"}]}`,
			want: []source.Series{m("b", "1")}},
		{name: "nested label value", body: `{"status":"success","data":[{"a":{"b":"c"}}]}`, wantErr: "series 0"},
		{name: "other metric skipped",
			body: `{"status":"success","data":[{"__name__":"other","a":"1"},{"__name__":"m","a":"2"}]}`,
			want: []source.Series{m("a", "2")}, warnings: []string{"1 series of other metrics in the response were ignored"}},
		{name: "truncated by warning",
			body: `{"status":"success","data":[{"__name__":"m"}],"warnings":["results truncated due to limit"]}`,
			want: []source.Series{m()}, truncated: true},
		{name: "warnings before data, keys in any order",
			body: `{"warnings":["results truncated due to limit","slow query"],"data":[{"a":"1"}],"status":"success"}`,
			want: []source.Series{m("a", "1")}, truncated: true, warnings: []string{"slow query"}},
		{name: "truncated by count",
			body: seriesBody(numbered("m", 3)...), max: 2,
			want: []source.Series{m("id", "0"), m("id", "1")}, truncated: true},
		{name: "stops reading once over the cap",
			body: `{"status":"success","data":[{"a":"1"},{"a":"2"},{"a":"3"},!!! not json`, max: 2,
			want: []source.Series{m("a", "1"), m("a", "2")}, truncated: true},
		{name: "exactly the cap is complete",
			body: seriesBody(numbered("m", 2)...), max: 2,
			want: []source.Series{m("id", "0"), m("id", "1")}},
		{name: "unknown keys with nested values",
			body: `{"stats":{"a":[1,{"b":null}],"c":"d"},"status":"success","data":[{"a":"1"}],"infos":["x"],"n":1.5}`,
			want: []source.Series{m("a", "1")}},
		{name: "data null", body: `{"status":"success","data":null,"warnings":null}`},
		{name: "data missing", body: `{"status":"success"}`},
		{name: "hostile warning sanitised",
			body:     `{"status":"success","data":[],"warnings":["bad\u0007\nwarning"]}`,
			warnings: []string{"bad  warning"}},
		{name: "status error in a 200",
			body:    `{"status":"error","errorType":"execution","error":"query timed out"}`,
			wantErr: "execution: query timed out"},
		{name: "status error seen before the cap",
			body: `{"status":"error","errorType":"x","error":"y","data":[{"a":"1"},{"a":"2"},{"a":"3"}]}`, max: 2,
			want: []source.Series{m("a", "1"), m("a", "2")}, truncated: true, wantErr: "x: y"},
		{name: "status missing", body: `{"data":[]}`, wantErr: "status"},
		{name: "top level not an object", body: `[]`, wantErr: "expected {"},
		{name: "empty body", body: ``, wantErr: "EOF"},
		{name: "data not an array", body: `{"status":"success","data":{}}`, wantErr: "expected array"},
		{name: "element not an object", body: `{"status":"success","data":["x"]}`, wantErr: "series 0"},
		{name: "element null", body: `{"status":"success","data":[{"a":"1"},null]}`, wantErr: "series 1",
			want: []source.Series{m("a", "1")}},
		{name: "label value not a string", body: `{"status":"success","data":[{"a":1}]}`, wantErr: "series 0"},
		{name: "status not a string", body: `{"status":1}`, wantErr: "status"},
		{name: "warning not a string", body: `{"status":"success","warnings":[1]}`, wantErr: "warning"},
		{name: "warnings not an array", body: `{"status":"success","warnings":"x"}`, wantErr: "expected array"},
		{name: "cut mid stream", body: `{"status":"success","data":[{"a":"1"},{"a":`, wantErr: "unexpected",
			want: []source.Series{m("a", "1")}},
		{name: "unclosed data", body: `{"status":"success","data":[{"a":"1"}`, wantErr: "unexpected",
			want: []source.Series{m("a", "1")}},
		{name: "unclosed object", body: `{"status":"success","data":[]`, wantErr: "unexpected"},
		{name: "broken unknown value", body: `{"x":[1,}`, wantErr: "invalid character"},
		{name: "a clamp with fewer series than enforced cut nothing",
			body: `{"status":"success","data":[{"a":"1"},{"a":"2"}],"warnings":["` + clamp(3) + `"]}`,
			want: []source.Series{m("a", "1"), m("a", "2")}},
		{name: "a clamp with as many series as enforced may have cut",
			body: `{"status":"success","data":[{"a":"1"},{"a":"2"}],"warnings":["` + clamp(2) + `"]}`,
			want: []source.Series{m("a", "1"), m("a", "2")}, truncated: true, warnings: []string{clamp(2)}},
		{name: "a clamp before the data",
			body: `{"warnings":["` + clamp(2) + `","x"],"status":"success","data":[{"a":"1"},{"a":"2"}]}`,
			want: []source.Series{m("a", "1"), m("a", "2")}, truncated: true, warnings: []string{"x", clamp(2)}},
		{name: "series of other metrics count toward the clamp",
			body: `{"status":"success","data":[{"a":"1"},{"__name__":"o"}],"warnings":["` + clamp(2) + `"]}`,
			want: []source.Series{m("a", "1")}, truncated: true,
			warnings: []string{clamp(2), "1 series of other metrics in the response were ignored"}},
		{name: "the lowest clamp counts",
			body: `{"status":"success","data":[{"a":"1"},{"a":"2"}],"warnings":["` + clamp(5) + `","` + clamp(2) + `","` + clamp(9) + `"]}`,
			want: []source.Series{m("a", "1"), m("a", "2")}, truncated: true, warnings: []string{clamp(2)}},
		{name: "a plain truncation wins over a clamp",
			body: `{"status":"success","data":[{"a":"1"}],"warnings":["` + clamp(5) + `","results truncated due to limit"]}`,
			want: []source.Series{m("a", "1")}, truncated: true},
		{name: "an unreadable enforced limit counts as a cut",
			body: `{"status":"success","data":[{"a":"1"}],"warnings":["results may be truncated due to x (requested limit: 0, enforced: 99999999999999999999)"]}`,
			want: []source.Series{m("a", "1")}, truncated: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			if tt.max == 0 {
				tt.max = 100
			}

			// Act
			got, res, err := decodeBody(tt.body, tt.max)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v; want it to contain %q", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !slices.EqualFunc(got, tt.want, seriesEqual) {
				t.Errorf("series = %+v; want %+v", got, tt.want)
			}
			if res.truncated != tt.truncated || !slices.Equal(res.warnings, tt.warnings) {
				t.Errorf("result = %+v; want truncated %v warnings %q", res, tt.truncated, tt.warnings)
			}
		})
	}
}

// clamp is Grafana Mimir's warning for a per-tenant series cap of n.
func clamp(n int) string {
	return "results may be truncated due to querier.max-series-query-limit (requested limit: 1000002, enforced: " + strconv.Itoa(n) + ")"
}

func TestCutBy(t *testing.T) {
	tests := []struct {
		warnings []string
		n        int
		want     bool
	}{
		{nil, 100, false},
		{[]string{"slow query"}, 100, false},
		{[]string{"results truncated due to limit"}, 0, true},
		{[]string{clamp(100)}, 99, false},
		{[]string{clamp(100)}, 100, true},
		{[]string{"x", clamp(100), "y"}, 101, true},
		{[]string{"results may be truncated due to querier.max-label-values-limit (requested limit: 501, enforced: 100)"}, 20, false},
	}
	for _, tt := range tests {
		if got := cutBy(tt.warnings, tt.n); got != tt.want {
			t.Errorf("cutBy(%q, %d) = %v; want %v", tt.warnings, tt.n, got, tt.want)
		}
	}
}

func TestDecodeSeries_KeepsAtMostTenWarnings(t *testing.T) {
	body := `{"status":"success","warnings":["w","w","w","w","w","w","w","w","w","w","w","w"]}`

	_, res, err := decodeBody(body, 10)

	if err != nil || len(res.warnings) != maxKeptWarnings+1 || res.warnings[maxKeptWarnings] != "… and 2 more" {
		t.Fatalf("warnings = %q, err %v; want %d plus a final count", res.warnings, err, maxKeptWarnings)
	}
}

func TestDecodeSeries_EmitErrorStopsTheStream(t *testing.T) {
	// Arrange
	errStop := errors.New("stop")
	calls := 0
	r := newBoundedReader(strings.NewReader(seriesBody(numbered("m", 5)...)), 1<<20, maxValueBytes)

	// Act
	_, err := decodeSeries(r, "m", 10, func(source.Series) error { calls++; return errStop })

	// Assert
	if !errors.Is(err, errStop) || calls != 1 {
		t.Fatalf("err = %v after %d calls; want errStop after 1", err, calls)
	}
}

func TestDecodeSeries_SizeGuards(t *testing.T) {
	big := strings.Repeat("x", 2<<20)
	var flood strings.Builder
	flood.WriteString(`{"status":"success","data":[`)
	for i := range 5000 {
		if i > 0 {
			flood.WriteByte(',')
		}
		flood.WriteString(`{"__name__":"other","pad":"` + strings.Repeat("y", 500) + `"}`)
	}
	flood.WriteString(`]}`)
	tests := []struct {
		name string
		body string
	}{
		{"one huge label value", `{"status":"success","data":[{"a":"` + big + `"}]}`},
		{"one huge unknown member", `{"status":"success","junk":"` + big + `"}`},
		{"many skipped elements", flood.String()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a cap of one series allows (1+1)*8192 + 1 MiB bytes.
			r := newBoundedReader(strings.NewReader(tt.body), seriesBodyLimit(1), maxValueBytes)

			// Act
			_, err := decodeSeries(r, "m", 1, func(source.Series) error { return nil })

			// Assert
			if !errors.Is(err, errTooLarge) {
				t.Fatalf("err = %v; want errTooLarge", err)
			}
		})
	}
}

func TestSeriesBodyLimit(t *testing.T) {
	if got := seriesBodyLimit(1_000_000); got != 1_000_001*8192+1<<20 {
		t.Errorf("seriesBodyLimit(1e6) = %d", got)
	}
	if got := seriesBodyLimit(int(^uint(0) >> 1)); got <= 0 {
		t.Errorf("seriesBodyLimit(MaxInt) = %d; want a saturated positive limit", got)
	}
}
