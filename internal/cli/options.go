package cli

import (
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/spf13/pflag"

	"github.com/alexremn/cardinalityd/internal/analyze"
	"github.com/alexremn/cardinalityd/internal/config"
	"github.com/alexremn/cardinalityd/internal/heuristics"
	"github.com/alexremn/cardinalityd/internal/source"
	"github.com/alexremn/cardinalityd/internal/source/otlp"
	"github.com/alexremn/cardinalityd/internal/source/promapi"
)

const (
	sourceScrape  = "scrape"
	sourcePromAPI = "prom-api"
	sourceOTLP    = "otlp"

	formatTable = "table"
	formatJSON  = "json"

	defaultLimit       = 20
	defaultPricing     = "selfhosted"
	defaultTimeout     = 2 * time.Minute
	defaultMaxDuration = time.Hour
	// defaultMemoryLimitMiB leaves room under a 1 GiB process for what the
	// analyzer's own estimate does not see: a scraped body, the report, and
	// garbage the collector has not reclaimed yet.
	defaultMemoryLimitMiB = 512
	// maxMemoryLimitMiB, 16 TiB, keeps the limit in bytes, and the runtime
	// limit derived from it, far from overflowing.
	maxMemoryLimitMiB = 1 << 24
	maxTopK           = 1000  // bounds the per-metric lists and their read limits
	maxAPILimit       = 10000 // Prometheus lists at most this many metrics
	maxConcurrency    = 64
	flagLimit         = "limit"
	flagConfig        = "config"
	userAgentPrefix   = "cardinalityd/"

	// Credentials come from files or the environment, never from flags:
	// command lines are visible to every process on the machine.
	envBearerToken   = "CARDINALITYD_BEARER_TOKEN"
	envBasicPassword = "CARDINALITYD_BASIC_AUTH_PASSWORD"
)

// options holds the flags shared by the commands.
type options struct {
	source string
	target string
	format string

	limit    int
	limitSet bool
	metrics  []string

	topK          int
	exactLimit    int
	pricing       string
	pricesFile    string
	teamsFile     string
	ignoreLabels  []string
	minConfidence float64

	concurrency        int
	maxSeriesPerMetric int
	lookback           time.Duration

	timeout           time.Duration
	maxDuration       time.Duration
	memoryLimitMiB    int
	bearerTokenFile   string
	basicUser         string
	basicPasswordFile string
	headers           []string
	caFile            string
	insecure          bool

	strict     bool
	configFile string

	// printsRelabel marks a command whose output is Prometheus relabel
	// rules, which need a source Prometheus scrapes.
	printsRelabel bool
}

// register declares the flags. Commands that analyse a set of metrics
// (analyze, top) also get the selection, format, cost and ownership flags
// and read OTLP; fix does none of that, so it does not offer them.
func (o *options) register(f *pflag.FlagSet, selection bool) {
	sources, targets := "scrape or prom-api", "scrape: URL, file or - for stdin; prom-api: base URL of the API"
	ignoreOTLP, memoryOTLP := "", ""
	if selection {
		sources, targets = "scrape, prom-api or otlp", targets+"; otlp: OTLP JSON file or - for stdin"
		ignoreOTLP = ", and with --source otlp every label from resource attributes or the scope, which are counted but not flagged"
		memoryOTLP = fmt.Sprintf(". With --source otlp half of it bounds the analysis and the other half the distinct series "+
			"of the input, at %d bytes each", otlp.BytesPerSeries)
	}
	f.StringVar(&o.source, "source", "", "where to read series from: "+sources+" (required)")
	f.StringVarP(&o.target, "target", "t", "", targets+" (required)")
	if selection {
		f.StringVar(&o.format, "format", formatTable, "output format: table or json")
		f.IntVar(&o.limit, flagLimit, defaultLimit,
			"prom-api: analyse the N metrics with the most series, 0 for all the backend lists (at most 10000; "+
				"Grafana Mimir ranks at most 500); a backend that cannot rank metrics by size (Cortex, Mimir without "+
				"its cardinality API) needs 0, at one request per metric, or --metric. "+
				"scrape and otlp: everything is analysed, and top shows the N largest (analyze shows all unless set). "+
				"With --metric every named metric is analysed and shown, or the N largest of them when --limit is given")
		f.StringArrayVar(&o.metrics, "metric", nil, "analyse only this metric (repeatable)")
	}
	f.IntVar(&o.topK, "top-k", analyze.DefaultTopK, "top values reported per label")
	f.IntVar(&o.exactLimit, "exact-limit", analyze.DefaultExactLimit,
		"distinct values per label counted exactly before switching to estimates")

	if selection {
		// fix prints neither costs nor owners.
		f.StringVar(&o.pricing, "pricing", defaultPricing, "pricing provider for the cost estimates")
		f.StringVar(&o.pricesFile, "prices", "", "price data file replacing the built-in one")
		f.StringVar(&o.teamsFile, "teams", "", "ownership rules file attributing series to teams")
	}
	f.StringArrayVar(&o.ignoreLabels, "ignore-label", nil,
		"label the heuristics never flag (repeatable). It replaces the whole default list: le, quantile, instance, job"+ignoreOTLP)
	f.Float64Var(&o.minConfidence, "min-confidence", heuristics.DefaultMinConfidence,
		"findings below this confidence are not reported")

	f.IntVar(&o.concurrency, "concurrency", promapi.DefaultConcurrency, "prom-api: maximum concurrent requests")
	f.IntVar(&o.maxSeriesPerMetric, "max-series-per-metric", promapi.DefaultMaxSeriesPerMetric,
		"prom-api with the series API (Prometheus, Thanos, Cortex, Mimir without its cardinality API): "+
			"series fetched per metric; larger metrics are reported as incomplete")
	f.DurationVar(&o.lookback, "lookback", promapi.DefaultLookback,
		"prom-api with the series API (Prometheus, Thanos, Cortex, Mimir without its cardinality API): "+
			"analyse series active within this window; on VictoriaMetrics and Mimir's cardinality API it only "+
			"sets the window of the label value samples")

	f.DurationVar(&o.timeout, "timeout", defaultTimeout,
		"longest wait for response headers, or for more of a response body; 0 for none")
	f.DurationVar(&o.maxDuration, "max-duration", defaultMaxDuration, "stop the whole run after this long; 0 for no limit")
	f.IntVar(&o.memoryLimitMiB, "memory-limit", defaultMemoryLimitMiB,
		"stop when the analysis needs more than this many MiB; 0 for no limit"+memoryOTLP)
	f.StringVar(&o.bearerTokenFile, "bearer-token-file", "",
		"file holding a bearer token (or set "+envBearerToken+")")
	f.StringVar(&o.basicUser, "basic-auth-user", "", "user for HTTP basic authentication")
	f.StringVar(&o.basicPasswordFile, "basic-auth-password-file", "",
		"file holding the basic authentication password (or set "+envBasicPassword+")")
	f.StringArrayVar(&o.headers, "header", nil,
		`extra request header as "Name: value" (repeatable), such as "X-Scope-OrgID: <tenant>" for Grafana Mimir or Cortex`)
	f.StringVar(&o.caFile, "tls-ca-file", "", "PEM bundle of additional trusted certificate authorities")
	f.BoolVar(&o.insecure, "tls-insecure-skip-verify", false, "do not verify the server's TLS certificate")

	f.BoolVar(&o.strict, "strict", false,
		"after the output, exit with code 3 if the report has warnings or incomplete metrics")
	f.StringVar(&o.configFile, flagConfig, "", "YAML file with defaults for these flags, keyed by flag name")
}

// validate checks the flag values that do not need I/O.
func (o *options) validate() error {
	if err := o.validateSource(); err != nil {
		return err
	}
	if o.target == "" {
		return usagef("--target is required")
	}
	if o.format != formatTable && o.format != formatJSON {
		return usagef("unknown --format %q: use %s or %s", o.format, formatTable, formatJSON)
	}
	if o.limit < 0 {
		return usagef("--limit must not be negative")
	}
	if o.source == sourcePromAPI && o.limit > maxAPILimit {
		return usagef("--limit must be at most %d with --source %s: a backend lists no more metrics than that", maxAPILimit, sourcePromAPI)
	}
	for _, m := range o.metrics {
		switch {
		case m == "":
			return usagef("--metric must not be empty")
		case len(m) > source.MaxNameBytes:
			return usagef("--metric is %d bytes long, more than the %d a metric name may have", len(m), source.MaxNameBytes)
		}
	}
	if o.topK < 1 || o.topK > maxTopK {
		return usagef("--top-k must be between 1 and %d", maxTopK)
	}
	if o.exactLimit < 1 {
		return usagef("--exact-limit must be at least 1")
	}
	// Written so that NaN, which compares false to everything, is refused.
	if !(o.minConfidence > 0 && o.minConfidence <= 1) {
		return usagef("--min-confidence must be above 0 and at most 1")
	}
	if o.concurrency < 1 || o.concurrency > maxConcurrency {
		return usagef("--concurrency must be between 1 and %d", maxConcurrency)
	}
	if o.maxSeriesPerMetric < 1 {
		return usagef("--max-series-per-metric must be at least 1")
	}
	if o.lookback <= 0 {
		return usagef("--lookback must be positive")
	}
	if o.timeout < 0 {
		return usagef("--timeout must not be negative")
	}
	if o.maxDuration < 0 {
		return usagef("--max-duration must not be negative")
	}
	if o.memoryLimitMiB < 0 {
		return usagef("--memory-limit must not be negative")
	}
	if o.memoryLimitMiB > maxMemoryLimitMiB {
		return usagef("--memory-limit must be at most %d", maxMemoryLimitMiB)
	}
	if o.basicPasswordFile != "" && o.basicUser == "" {
		return usagef("--basic-auth-password-file needs --basic-auth-user")
	}
	return nil
}

func (o *options) validateSource() error {
	sources := sourceScrape + ", " + sourcePromAPI + " or " + sourceOTLP
	if o.printsRelabel {
		sources = sourceScrape + " or " + sourcePromAPI
	}
	switch o.source {
	case sourceScrape, sourcePromAPI, sourceOTLP:
	case "":
		return usagef("--source is required: %s", sources)
	default:
		return usagef("unknown --source %q: use %s", o.source, sources)
	}
	if o.printsRelabel && o.source == sourceOTLP {
		return usagef("fix prints Prometheus relabel rules, which do not apply to OTLP data; the recommendation " +
			"for each finding is in `cardinalityd analyze --source otlp --format json`, under suggested_fix.recommendation")
	}
	return nil
}

// rows is how many metrics a table shows, the largest first; zero shows
// all. A --limit given applies; without one, every metric named with
// --metric is shown, and analyze (detailed) shows a scrape or a file of
// OTLP in full.
func (o *options) rows(detailed bool) int {
	switch {
	case o.limitSet:
		return o.limit
	case len(o.metrics) > 0, detailed && o.source != sourcePromAPI:
		return 0
	}
	return o.limit
}

// analysisMemory is the part of --memory-limit, in bytes, that bounds the
// analysis: all of it, but with --source otlp half, since the source's set
// of distinct series takes the other half. Zero means no limit.
func (o *options) analysisMemory() uint64 {
	limit := uint64(o.memoryLimitMiB) << 20 //nolint:gosec // G115: validated as non-negative
	if o.source == sourceOTLP {
		return limit / 2
	}
	return limit
}

// otlpMaxSeries is how many distinct series an OTLP input may have: as many
// as half of --memory-limit holds at what each costs the source; zero for
// no cap.
func (o *options) otlpMaxSeries() uint64 {
	return uint64(o.memoryLimitMiB) << 20 / 2 / otlp.BytesPerSeries //nolint:gosec // G115: validated as non-negative
}

// heuristicIgnore is the list of labels the heuristics skip: the user's,
// or the built-in one plus the labels the source says describe the producer
// of a series rather than what it measures.
func (o *options) heuristicIgnore(resourceLabels []string) []string {
	if o.ignoreLabels != nil || resourceLabels == nil {
		return o.ignoreLabels
	}
	return append(heuristics.DefaultIgnoreLabels(), resourceLabels...)
}

// httpSettings resolves credentials and returns the target without them.
func (o *options) httpSettings(getenv func(string) string) (string, config.HTTP, error) {
	h := config.HTTP{
		Timeout:            o.timeout,
		BasicUser:          o.basicUser,
		CAFile:             o.caFile,
		InsecureSkipVerify: o.insecure,
	}
	target, err := o.resolveTarget(&h)
	if err != nil {
		return "", config.HTTP{}, err
	}
	token, err := config.Secret(o.bearerTokenFile, envBearerToken, getenv)
	if err != nil {
		return "", config.HTTP{}, err
	}
	h.BearerToken = token
	if h.BasicUser != "" && h.BasicPassword == "" {
		password, err := config.Secret(o.basicPasswordFile, envBasicPassword, getenv)
		if err != nil {
			return "", config.HTTP{}, err
		}
		h.BasicPassword = password
	}
	for _, raw := range o.headers {
		header, err := config.ParseHeader(raw)
		if err != nil {
			return "", config.HTTP{}, usageError{err: err}
		}
		h.Headers = append(h.Headers, header)
	}
	// Conflicting or malformed settings are a mistake in the invocation;
	// a CA file that cannot be read is found later, as a file error.
	if err := h.Validate(); err != nil {
		return "", config.HTTP{}, usageError{err: err}
	}
	return target, h, nil
}

// credentialWarning returns a warning when credentials would cross the
// network unencrypted, or encrypted to a server whose certificate is not
// verified, and "" otherwise. Loopback targets are exempt: nothing leaves
// the machine.
func credentialWarning(target string, h config.HTTP) string {
	if h.BearerToken == "" && h.BasicUser == "" && !slices.ContainsFunc(h.Headers, isCredentialHeader) {
		return ""
	}
	u, err := url.Parse(target)
	if err != nil || (u.Scheme != "http" && (u.Scheme != "https" || !h.InsecureSkipVerify)) {
		return ""
	}
	host := u.Hostname()
	if host == "localhost" {
		return ""
	}
	if addr, err := netip.ParseAddr(host); err == nil && addr.IsLoopback() {
		return ""
	}
	if u.Scheme == "https" {
		return fmt.Sprintf("credentials are sent to %s without verifying its certificate: --tls-insecure-skip-verify is set", u.Host)
	}
	return fmt.Sprintf("credentials are sent unencrypted to %s: the target uses http, not https", u.Host)
}

// credentialWords mark an extra header that carries credentials, such as
// Authorization, Cookie, X-API-Key or X-Auth-Token.
// ponytail: a name heuristic; a header named otherwise goes unwarned.
var credentialWords = []string{"auth", "cookie", "key", "token", "secret", "password", "session", "credential"}

// isCredentialHeader reports an extra header whose name, in any case,
// contains one of credentialWords.
func isCredentialHeader(h config.Header) bool {
	name := strings.ToLower(h.Name)
	return slices.ContainsFunc(credentialWords, func(w string) bool { return strings.Contains(name, w) })
}
