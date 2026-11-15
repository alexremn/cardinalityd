package cli

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/fixtures"
	"github.com/alexremn/cardinalityd/internal/report"
	"github.com/alexremn/cardinalityd/internal/source/otlp"
)

// collectorCapture holds two exports of a real Collector that scraped the
// fixture of seed 1, scale 10 (see the otlp package's tests).
const (
	collectorCapture = "../source/otlp/testdata/collector.jsonl"
	captureScale     = 10
)

// resourceLabels are what the Collector's prometheus receiver puts on the
// resource and the scope of every series it scrapes.
var resourceLabels = []string{
	"otel.scope.name", "otel.scope.version", "server.address", "server.port",
	"service.instance.id", "service.name", "url.scheme",
}

func otlpArgs(command string, extra ...string) []string {
	return append([]string{command, "--source", "otlp", "--target", collectorCapture}, extra...)
}

func TestAnalyze_OTLPGolden(t *testing.T) {
	table := mustRun(t, "", otlpArgs("analyze")...)
	doc := mustRun(t, "", otlpArgs("analyze", "--format", "json")...)

	golden(t, "analyze_otlp.golden.txt", table)
	validate(t, doc)
	golden(t, "analyze_otlp.golden.json", doc)
}

func TestTop_OTLPGolden(t *testing.T) {
	table := mustRun(t, "", otlpArgs("top", "--limit", "8")...)

	golden(t, "top_otlp.golden.txt", table)
}

func TestAnalyze_OTLPMatchesTheFixtureTheCollectorScraped(t *testing.T) {
	_, truth := fixture(t, captureScale)

	r := decode(t, mustRun(t, "", otlpArgs("analyze", "--format", "json")...))

	for _, want := range truth.Metrics {
		if strings.HasPrefix(want.Name, "fixture_request_duration_seconds_") {
			continue
		}
		got, ok := metricByName(r, want.Name)
		if !ok {
			t.Errorf("metric %s is missing", want.Name)
			continue
		}
		if got.Series != uint64(want.Series) {
			t.Errorf("%s: series = %d, want %d", want.Name, got.Series, want.Series)
		}
		assertOTLPLabels(t, got, want.Labels)
	}
	// One histogram metric with a series per handler, not _bucket, _sum and
	// _count series.
	if h, ok := metricByName(r, "fixture_request_duration_seconds"); !ok || h.Series != 6 || h.Type != "histogram" {
		t.Errorf("histogram = %+v", h)
	}
	if m, _ := metricByName(r, "fixture_uuid_requests_total"); m.Type != "counter" {
		t.Errorf("type of a monotonic sum = %q, want counter", m.Type)
	}
	assertFindings(t, r, truth)
	for _, f := range r.Findings {
		if len(f.SuggestedFix.Options) != 0 || f.SuggestedFix.Recommendation == "" {
			t.Errorf("%s/%s: fix = %+v, want a recommendation and no relabel rules", f.Metric, f.Label, f.SuggestedFix)
		}
	}
	if r.Source.Type != "otlp" || r.Source.Target != collectorCapture || len(r.Warnings) != 0 {
		t.Errorf("source = %+v, warnings = %q", r.Source, r.Warnings)
	}
}

// assertOTLPLabels checks a metric's own labels against the fixture and
// the resource labels every series carries.
func assertOTLPLabels(t *testing.T, got report.Metric, want []fixtures.LabelTruth) {
	t.Helper()
	distinct := map[string]uint64{}
	for _, l := range got.Labels {
		distinct[l.Name] = l.DistinctValues
	}
	for _, l := range want {
		if distinct[l.Name] != uint64(l.Distinct) {
			t.Errorf("%s{%s}: distinct = %d, want %d", got.Name, l.Name, distinct[l.Name], l.Distinct)
		}
	}
	for _, name := range resourceLabels {
		if distinct[name] != 1 {
			t.Errorf("%s{%s}: distinct = %d, want the one value of the resource", got.Name, name, distinct[name])
		}
	}
	if len(got.Labels) != len(want)+len(resourceLabels) {
		t.Errorf("%s: %d labels, want %d", got.Name, len(got.Labels), len(want)+len(resourceLabels))
	}
}

// instancesInput is an OTLP file of 50 resources, each a process with a
// UUID instance ID, reporting requests by request ID.
func instancesInput() string {
	lines := make([]string, 0, 50)
	for i := range 50 {
		id := fmt.Sprintf("%08x-1f6a-4a52-9d55-%012x", i*7919, i*104729)
		lines = append(lines, fmt.Sprintf(`{"resourceMetrics":[{"resource":{"attributes":[`+
			`{"key":"service.name","value":{"stringValue":"api"}},{"key":"service.instance.id","value":{"stringValue":%q}}]},`+
			`"scopeMetrics":[{"metrics":[{"name":"requests_total","sum":{"isMonotonic":true,"dataPoints":[`+
			`{"attributes":[{"key":"request_id","value":{"stringValue":"%08x-77c1-4d0b-8a3e-%012x"}}],"asInt":"1"}]}}]}]}]}`,
			id, i*31337, i*65537))
	}
	return strings.Join(lines, "\n")
}

func TestAnalyze_OTLPResourceLabelsAreNotFlaggedByDefault(t *testing.T) {
	in := instancesInput()
	findings := func(r report.Report) []string {
		out := make([]string, 0, len(r.Findings))
		for _, f := range r.Findings {
			out = append(out, f.Label+"/"+f.Name)
		}
		slices.Sort(out)
		return out
	}

	byDefault := decode(t, mustRun(t, in, "analyze", "--source", "otlp", "--target", "-", "--format", "json"))
	explicit := decode(t, mustRun(t, in, "analyze", "--source", "otlp", "--target", "-", "--format", "json", "--ignore-label", "le"))

	if got := findings(byDefault); !slices.Equal(got, []string{"request_id/uuid"}) {
		t.Errorf("default findings = %q, want only the data point attribute", got)
	}
	if got := findings(explicit); !slices.Equal(got, []string{"request_id/uuid", "service.instance.id/uuid"}) {
		t.Errorf("findings with --ignore-label = %q, want the resource attribute too", got)
	}
	m, _ := metricByName(byDefault, "requests_total")
	if m.Series != 50 || len(m.Labels) != 3 {
		t.Errorf("metric = %+v: resource labels are counted like any label", m)
	}
}

// cappedInput holds one series of "wanted" and n distinct series of "other".
func cappedInput(n int) string {
	points := make([]string, 0, n)
	for i := range n {
		points = append(points, fmt.Sprintf(`{"attributes":[{"key":"id","value":{"stringValue":"%d"}}]}`, i))
	}
	return `{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"name":"wanted","gauge":{"dataPoints":[{}]}},` +
		`{"name":"other","gauge":{"dataPoints":[` + strings.Join(points, ",") + `]}}]}]}]}`
}

func TestOTLP_MemoryLimitCapsTheDistinctSeries(t *testing.T) {
	// --metric keeps the analysis itself tiny, so only the source's cap on
	// distinct series can stop the run: half of --memory-limit 1.
	capped := int((1 << 20) / 2 / otlp.BytesPerSeries)
	limited := func(limit string) []string {
		return []string{"analyze", "--source", "otlp", "--target", "-", "--metric", "wanted", "--memory-limit", limit, "--format", "json"}
	}

	atCap := run(t, cappedInput(capped-1), nil, limited("1")...)
	over := run(t, cappedInput(capped), nil, limited("1")...)
	unlimited := run(t, cappedInput(capped), nil, limited("0")...)

	if atCap.code != ExitOK || unlimited.code != ExitOK {
		t.Errorf("exit %d at the cap and %d without a limit; want 0 (stderr %q, %q)", atCap.code, unlimited.code, atCap.stderr, unlimited.stderr)
	}
	if over.code != ExitError || over.stdout != "" {
		t.Errorf("exit %d, stdout %q; want a failure one series past the cap", over.code, over.stdout)
	}
	for _, want := range []string{fmt.Sprintf("more than %d distinct series", capped), "raise --memory-limit", "narrow the input"} {
		if !strings.Contains(over.stderr, want) {
			t.Errorf("stderr %q lacks %q", over.stderr, want)
		}
	}
}

func TestOTLPMaxSeries_FollowsTheMemoryLimit(t *testing.T) {
	tests := []struct {
		mib  int
		want uint64
	}{
		{512, 256 << 20 / otlp.BytesPerSeries},
		{1, 1 << 19 / otlp.BytesPerSeries},
		{0, 0},
	}
	for _, tt := range tests {
		if got := (&options{source: sourceOTLP, memoryLimitMiB: tt.mib}).otlpMaxSeries(); got != tt.want {
			t.Errorf("--memory-limit %d: cap = %d, want %d", tt.mib, got, tt.want)
		}
	}
}

// TestMemoryLimit_IsSplitForOTLP pins that --memory-limit is the worst case
// in all: with OTLP the analysis and the source's duplicate-series set
// share it, half each.
func TestMemoryLimit_IsSplitForOTLP(t *testing.T) {
	tests := []struct {
		source string
		mib    int
		want   uint64
	}{
		{sourceOTLP, 512, 256 << 20},
		{sourceOTLP, 0, 0},
		{sourceScrape, 512, 512 << 20},
		{sourcePromAPI, 512, 512 << 20},
	}
	for _, tt := range tests {
		o := &options{source: tt.source, memoryLimitMiB: tt.mib}
		got := o.analysisMemory()
		if got != tt.want {
			t.Errorf("--source %s --memory-limit %d: analysis bound = %d, want %d", tt.source, tt.mib, got, tt.want)
		}
		if tt.source == sourceOTLP && got+o.otlpMaxSeries()*otlp.BytesPerSeries > uint64(tt.mib)<<20 {
			t.Errorf("--memory-limit %d: analysis and series set together exceed it", tt.mib)
		}
	}
}

func TestFix_OTLPIsAUsageError(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "cardinalityd.yaml")
	writeFile(t, cfg, "source: otlp\ntarget: \"-\"\n")
	for name, args := range map[string][]string{
		"flags":       {"fix", "m", "--source", "otlp", "--target", "-"},
		"config file": {"fix", "m", "--config", cfg},
	} {
		t.Run(name, func(t *testing.T) {
			got := run(t, "not read", nil, args...)

			if got.code != ExitUsage || got.stdout != "" {
				t.Errorf("exit %d, stdout %q; want a usage error", got.code, got.stdout)
			}
			for _, want := range []string{"relabel", "do not apply to OTLP", "analyze", "suggested_fix.recommendation"} {
				if !strings.Contains(got.stderr, want) {
					t.Errorf("stderr %q lacks %q", got.stderr, want)
				}
			}
		})
	}
}

func TestFix_ListsOnlyTheSourcesItTakes(t *testing.T) {
	got := run(t, "", nil, "fix", "m", "--target", "-")

	if got.code != ExitUsage || !strings.Contains(got.stderr, "--source is required: scrape or prom-api\n") {
		t.Errorf("exit %d, stderr %q", got.code, got.stderr)
	}
}

func TestOTLP_FlagsWithoutEffectAreReported(t *testing.T) {
	got := runOK(t, "", otlpArgs("analyze", "--format", "json",
		"--concurrency", "2", "--lookback", "1h", "--max-series-per-metric", "5", "--header", "X-A: b", "--timeout", "5s")...)
	r := decode(t, got.stdout)

	want := []string{
		"--concurrency has no effect with --source otlp",
		"--max-series-per-metric has no effect with --source otlp",
		"--lookback has no effect with --source otlp",
		"--timeout has no effect on a file or stdin target",
		"--header has no effect on a file or stdin target",
	}
	if !slices.Equal(r.Warnings, want) {
		t.Errorf("warnings = %q, want %q", r.Warnings, want)
	}
}

func TestOTLP_TargetMustBeAFileOrStdin(t *testing.T) {
	for _, target := range []string{
		"http://collector:4318/v1/metrics",
		"https://user:SECRET@collector:4318/v1/metrics?token=SECRET",
		"user:SECRET@collector:4318",
	} {
		got := run(t, "", nil, "analyze", "--source", "otlp", "--target", target)

		if got.code != ExitUsage || !strings.Contains(got.stderr, "--target") {
			t.Errorf("%s: exit %d, stderr %q", target, got.code, got.stderr)
		}
		if strings.Contains(got.stderr, "SECRET") {
			t.Errorf("%s: the credential is printed: %q", target, got.stderr)
		}
	}
	if got := run(t, "", nil, "analyze", "--source", "otlp", "--target", "http://collector:4318/v1/metrics"); !strings.Contains(got.stderr, "not a URL") {
		t.Errorf("stderr %q does not say a URL is not supported", got.stderr)
	}
}

func TestAnalyze_OTLPSelection(t *testing.T) {
	_, truth := fixture(t, captureScale)
	all := decode(t, mustRun(t, "", otlpArgs("analyze", "--format", "json")...))

	t.Run("metric selects by name", func(t *testing.T) {
		r := decode(t, mustRun(t, "", otlpArgs("analyze", "--format", "json", "--metric", "fixture_uuid_requests_total", "--metric", "up")...))

		if len(r.Metrics) != 2 || r.Summary.AnalyzedSeries != captureScale+1 {
			t.Errorf("metrics = %d, analyzed = %d", len(r.Metrics), r.Summary.AnalyzedSeries)
		}
		if r.Summary.TotalSeries != all.Summary.TotalSeries {
			t.Errorf("total = %d, want the whole file (%d)", r.Summary.TotalSeries, all.Summary.TotalSeries)
		}
	})
	t.Run("limit shortens the view, not the analysis", func(t *testing.T) {
		r := decode(t, mustRun(t, "", otlpArgs("analyze", "--format", "json", "--limit", "3")...))
		table := mustRun(t, "", otlpArgs("analyze", "--limit", "3")...)

		if len(r.Metrics) != len(all.Metrics) || len(r.Findings) != len(expectedFindings(truth)) {
			t.Errorf("JSON has %d metrics and %d findings, want all", len(r.Metrics), len(r.Findings))
		}
		if !strings.Contains(table, "\n#3 ") || strings.Contains(table, "\n#4 ") {
			t.Errorf("the table must detail exactly three metrics:\n%s", table)
		}
	})
	t.Run("nothing that was requested exists", func(t *testing.T) {
		// The receiver has no _bucket series: a histogram is one metric.
		got := run(t, "", nil, otlpArgs("analyze", "--metric", "fixture_request_duration_seconds_bucket")...)

		if got.code != ExitError || !strings.Contains(got.stderr, "was not found") || got.stdout != "" {
			t.Errorf("exit %d, stderr %q", got.code, got.stderr)
		}
	})
}

func TestStrict_OTLP(t *testing.T) {
	args := otlpArgs("top", "--lookback", "1h")

	lenient := run(t, "", nil, args...)
	strict := run(t, "", nil, append(args, "--strict")...)

	if lenient.code != ExitOK || strict.code != ExitIncomplete || strict.stdout != lenient.stdout {
		t.Errorf("exit %d and %d; --strict must change the exit code only", lenient.code, strict.code)
	}
	if !strings.HasSuffix(strict.stderr, "error: --strict: the report has 1 warning\n") {
		t.Errorf("stderr = %q", strict.stderr)
	}
}

func TestAnalyze_OTLPEmptyAndMalformedInput(t *testing.T) {
	empty := runOK(t, "", "analyze", "--source", "otlp", "--target", "-", "--format", "json")
	r := decode(t, empty.stdout)
	if len(r.Metrics) != 0 || !slices.Equal(r.Warnings, []string{"the input contains no metric data points"}) {
		t.Errorf("metrics = %d, warnings = %q", len(r.Metrics), r.Warnings)
	}

	malformed := run(t, "\x00\x00\x01\x0aSECRET protobuf", nil, "analyze", "--source", "otlp", "--target", "-")
	if malformed.code != ExitError || !strings.Contains(malformed.stderr, "not OTLP JSON") || strings.Contains(malformed.stderr, "SECRET") {
		t.Errorf("exit %d, stderr %q", malformed.code, malformed.stderr)
	}
}

func TestHelp_MentionsOTLP(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"analyze", "--help"}, {"top", "--help"}} {
		help := run(t, "", nil, args...).stdout

		if !strings.Contains(help, "otlp") && !strings.Contains(help, "OTLP") {
			t.Errorf("%v does not mention OTLP:\n%s", args, help)
		}
	}
	help := run(t, "", nil, "analyze", "--help").stdout
	for _, want := range []string{"--source otlp", "resource attributes"} {
		if !strings.Contains(help, want) {
			t.Errorf("analyze --help lacks %q", want)
		}
	}
}
