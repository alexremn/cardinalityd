package promapi

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alexremn/cardinalityd/internal/source"
)

const (
	bigMetric   = "prometheus_http_requests_total"             // 65 series in promTSDB
	smallMetric = "prometheus_http_response_size_bytes_bucket" // 27 series in promTSDB
)

func TestStream_SeriesOutcomesStayVisible(t *testing.T) {
	tests := []struct {
		name         string
		big, small   reply
		lookback     time.Duration
		wantErr      bool
		wantEnds     []source.MetricEnd
		wantWarnings []string
	}{
		{
			name:     "failed listed metric stays in the ranking, empty one is explained",
			big:      reply{http.StatusUnprocessableEntity, vmSeriesTooMany},
			small:    ok(seriesBody()),
			lookback: 90 * time.Minute,
			wantEnds: []source.MetricEnd{{Metric: bigMetric, Truncated: true, Reported: 65}},
			wantWarnings: []string{
				`metric "` + bigMetric + `": POST /api/v1/series: HTTP 422: 422: cannot fetch time series … the number of matching timeseries exceeds 30000; …`,
				`metric "` + smallMetric + `": the backend lists 27 series, but none were active in the last 1h30m`,
			},
		},
		{
			name:    "every metric failing still errors and keeps both in the ranking",
			big:     reply{http.StatusServiceUnavailable, promNotFound},
			small:   reply{http.StatusServiceUnavailable, promNotFound},
			wantErr: true,
			wantEnds: []source.MetricEnd{
				{Metric: bigMetric, Truncated: true, Reported: 65},
				{Metric: smallMetric, Truncated: true, Reported: 27},
			},
			wantWarnings: []string{
				`metric "` + bigMetric + `": POST /api/v1/series: HTTP 503 Service Unavailable`,
				`metric "` + smallMetric + `": POST /api/v1/series: HTTP 503 Service Unavailable`,
			},
		},
		{
			name:  "foreign series and dropped server warnings are counted",
			big:   ok(seriesBody(map[string]string{"__name__": bigMetric, "a": "1"}, map[string]string{"__name__": "x"}, map[string]string{"__name__": "y"})),
			small: ok(`{"status":"success","data":[{"a":"1"}],"warnings":["w01","w02","w03","w04","w05","w06","w07","w08","w09","w10","w11","w12","w13"]}`),
			wantEnds: []source.MetricEnd{
				{Metric: bigMetric, Reported: 65},
				{Metric: smallMetric, Reported: 27},
			},
			wantWarnings: append([]string{
				`metric "` + bigMetric + `": 2 series of other metrics in the response were ignored`,
			}, smallWarnings(10, 3)...),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFake(t, "", replay(map[string]reply{
				"tsdb":                  ok(promTSDB),
				"series " + bigMetric:   tt.big,
				"series " + smallMetric: tt.small,
			}))
			s := newTestSource(t, f.URL, func(o *Options) { o.Concurrency = 1; o.Lookback = tt.lookback })
			sink := newSink()

			// Act
			stats, err := s.Stream(context.Background(), sink)

			// Assert
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v; want error: %v", err, tt.wantErr)
			}
			if !slices.Equal(sink.ends, tt.wantEnds) || len(sink.summaries) != 0 {
				t.Errorf("ends = %+v; want %+v", sink.ends, tt.wantEnds)
			}
			if !slices.Equal(stats.Warnings, tt.wantWarnings) {
				t.Errorf("warnings = %q\nwant       %q", stats.Warnings, tt.wantWarnings)
			}
		})
	}
}

// smallWarnings is what kept server warnings plus the "more" entry look like.
func smallWarnings(kept, more int) []string {
	out := make([]string, 0, kept+1)
	for i := 1; i <= kept; i++ {
		out = append(out, `metric "`+smallMetric+`": w`+leftPad(i))
	}
	return append(out, `metric "`+smallMetric+`": … and `+strconv.Itoa(more)+` more`)
}

func leftPad(i int) string {
	if i < 10 {
		return "0" + strconv.Itoa(i)
	}
	return strconv.Itoa(i)
}

func TestStream_UnlistedEmptyMetricStaysSilent(t *testing.T) {
	f := promFake(t, "", map[string]string{"unknown": seriesBody()})
	sink := newSink()

	stats, err := newTestSource(t, f.URL, func(o *Options) { o.Metrics = []string{"unknown"} }).Stream(context.Background(), sink)

	if err != nil || len(stats.Warnings) != 0 {
		t.Fatalf("Stream = %v, warnings %q; want silence", err, stats.Warnings)
	}
	if !slices.Equal(sink.ends, []source.MetricEnd{{Metric: "unknown"}}) {
		t.Errorf("ends = %+v", sink.ends)
	}
}

func TestFormatLookback(t *testing.T) {
	tests := map[time.Duration]string{
		5 * time.Minute:              "5m",
		time.Hour:                    "1h",
		90 * time.Minute:             "1h30m",
		90 * time.Second:             "1m30s",
		45 * time.Second:             "45s",
		2*time.Hour + 30*time.Second: "2h0m30s",
		1500 * time.Millisecond:      "1.5s",
	}
	for d, want := range tests {
		if got := formatLookback(d); got != want {
			t.Errorf("formatLookback(%v) = %q; want %q", d, got, want)
		}
	}
}

func TestDiscover_WarnsAboutTheMetricCap(t *testing.T) {
	full := manyMetricsTSDB(maxTSDBLimit)
	tests := []struct {
		name  string
		tsdb  string
		limit int
		want  []string
	}{
		{"all metrics, list at the cap", full, 0,
			[]string{"the backend lists at least 10000 metric names; only the 10000 with the most series were analysed"}},
		{"limit above the cap", full, 20000,
			[]string{"the backend lists at least 10000 metric names; only the 10000 with the most series were analysed"}},
		{"explicit limit", full, 50, nil},
		{"list below the cap", manyMetricsTSDB(maxTSDBLimit - 1), 0, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t, "", replay(map[string]reply{"tsdb": ok(tt.tsdb)}))
			s := newTestSource(t, f.URL, func(o *Options) { o.Limit = tt.limit })

			p, err := s.discover(context.Background(), window{})

			if err != nil || !slices.Equal(p.stats.Warnings, tt.want) {
				t.Fatalf("discover = %q, %v; want warnings %q", p.stats.Warnings, err, tt.want)
			}
			if wantN := min(tsdbLimit(&s.opts), strings.Count(tt.tsdb, `"name"`)); len(p.targets) != wantN {
				t.Errorf("selected %d metrics; want %d", len(p.targets), wantN)
			}
		})
	}
}

func TestStream_SummaryOutcomesStayVisible(t *testing.T) {
	// Arrange: a fails, b has no series per metric, c's lists disagree.
	tsdb := `{"status":"success","data":{"totalSeries":9,"seriesCountByMetricName":[{"name":"a","value":5},{"name":"b","value":3},{"name":"c","value":1}]}}`
	f := newFake(t, "", replay(map[string]reply{
		"buildinfo":      ok(vmBuildInfo),
		"tsdb":           ok(tsdb),
		"tsdb a":         {http.StatusServiceUnavailable, promNotFound},
		"tsdb b":         ok(vmMetricTSDB("0", `[]`, `[]`)),
		"tsdb c":         ok(vmMetricTSDB("1", `[{"name":"k","value":1},{"name":"only_series","value":1}]`, `[{"name":"k","value":1},{"name":"only_distinct","value":1}]`)),
		"tsdb c focus=k": ok(vmFocus(`[{"name":"v","value":1}]`)),
	}))
	sink := newSink()

	// Act
	stats, err := newTestSource(t, f.URL, func(o *Options) { o.Concurrency = 1 }).Stream(context.Background(), sink)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if want := []source.MetricEnd{{Metric: "a", Truncated: true, Reported: 5}}; !slices.Equal(sink.ends, want) {
		t.Errorf("ends = %+v; want %+v", sink.ends, want)
	}
	if len(sink.summaries) != 1 || sink.summaries[0].Metric != "c" || len(sink.summaries[0].Labels) != 1 ||
		sink.summaries[0].Labels[0].Name != "k" {
		t.Errorf("summaries = %+v; want c with label k only", sink.summaries)
	}
	want := []string{
		`metric "a": TSDB status: GET /api/v1/status/tsdb: HTTP 503 Service Unavailable`,
		`metric "b": the backend lists 3 series, but its TSDB status for this metric reports none`,
		`metric "c": label "only_distinct" is missing from one of the backend's label lists; it was not analysed`,
		`metric "c": label "only_series" is missing from one of the backend's label lists; it was not analysed`,
	}
	if !slices.Equal(stats.Warnings, want) {
		t.Errorf("warnings = %q\nwant       %q", stats.Warnings, want)
	}
}

func TestWarningsBoundTheMetricName(t *testing.T) {
	// Arrange: a collector as Stream builds it, with a name a hostile
	// backend could have put into its metric list.
	long := strings.Repeat("m", 10_000)
	c := &collector{targets: []target{{name: long}}, stats: &source.Stats{}}

	// Act
	c.warn(long, "boom")
	c.failed, c.firstErr = 1, errors.New("boom")
	err := c.result()

	// Assert
	if got := len(c.stats.Warnings[0]); got > maxServerText+maxErrorText {
		t.Errorf("warning is %d bytes long", got)
	}
	if err == nil || len(err.Error()) > maxServerText+maxErrorText {
		t.Errorf("error is unbounded: %d bytes", len(err.Error()))
	}
}
