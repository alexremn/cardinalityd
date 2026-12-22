package cli

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/analyze"
	"github.com/alexremn/cardinalityd/internal/config"
	"github.com/alexremn/cardinalityd/internal/report"
	"github.com/alexremn/cardinalityd/internal/source"
	"github.com/alexremn/cardinalityd/internal/source/promapi"
)

func TestCredentials(t *testing.T) {
	text, _ := fixture(t, 2)
	var seen []http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Clone())
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		fmt.Fprint(w, text)
	}))
	defer server.Close()
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	writeFile(t, tokenFile, "file-token\n")
	passwordFile := filepath.Join(dir, "password")
	writeFile(t, passwordFile, "s3cret\n")
	withUser := strings.Replace(server.URL, "http://", "http://alice:url-s3cret@", 1)
	base := []string{"analyze", "--source", "scrape", "--format", "json", "--target"}

	tests := []struct {
		name string
		args []string
		env  map[string]string
		want string
	}{
		{"bearer token from the environment", append(base[:len(base):len(base)], server.URL),
			map[string]string{envBearerToken: "env-token"}, "Bearer env-token"},
		{"bearer token file wins over the environment", append(base[:len(base):len(base)], server.URL, "--bearer-token-file", tokenFile),
			map[string]string{envBearerToken: "env-token"}, "Bearer file-token"},
		{"basic auth with a password file", append(base[:len(base):len(base)], server.URL, "--basic-auth-user", "alice", "--basic-auth-password-file", passwordFile),
			nil, "Basic YWxpY2U6czNjcmV0"},
		{"basic auth with a password from the environment", append(base[:len(base):len(base)], server.URL, "--basic-auth-user", "alice"),
			map[string]string{envBasicPassword: "s3cret"}, "Basic YWxpY2U6czNjcmV0"},
		{"credentials in the URL", append(base[:len(base):len(base)], withUser),
			nil, "Basic YWxpY2U6dXJsLXMzY3JldA=="},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			seen = nil

			got := run(t, "", tt.env, tt.args...)

			if got.code != ExitOK {
				t.Fatalf("exit %d: %s", got.code, got.stderr)
			}
			if len(seen) != 1 || seen[0].Get("Authorization") != tt.want {
				t.Errorf("Authorization = %q, want %q", seen[0].Get("Authorization"), tt.want)
			}
			for _, secret := range []string{"env-token", "file-token", "s3cret", "alice"} {
				if strings.Contains(got.stdout, secret) || strings.Contains(got.stderr, secret) {
					t.Errorf("output leaks %q", secret)
				}
			}
			if ua := seen[0].Get("User-Agent"); !strings.HasPrefix(ua, "cardinalityd/") {
				t.Errorf("User-Agent = %q", ua)
			}
		})
	}

	t.Run("extra headers", func(t *testing.T) {
		seen = nil

		mustRun(t, "", append(base[:len(base):len(base)], server.URL, "--header", "X-Scope-OrgID: tenant-1", "--header", "X-Other: a:b")...)

		if seen[0].Get("X-Scope-OrgID") != "tenant-1" || seen[0].Get("X-Other") != "a:b" {
			t.Errorf("headers = %v", seen[0])
		}
	})
	t.Run("URL credentials conflict with the flag", func(t *testing.T) {
		got := run(t, "", nil, append(base[:len(base):len(base)], withUser, "--basic-auth-user", "bob")...)

		if got.code != ExitUsage || strings.Contains(got.stderr, "url-s3cret") {
			t.Errorf("exit %d, stderr %q", got.code, got.stderr)
		}
	})
	t.Run("a failing request does not print the URL credentials", func(t *testing.T) {
		got := run(t, "", nil, "analyze", "--source", "prom-api", "--target", "http://alice:url-s3cret@127.0.0.1:1")

		if got.code != ExitError || strings.Contains(got.stderr, "url-s3cret") || strings.Contains(got.stderr, "alice") {
			t.Errorf("exit %d, stderr %q", got.code, got.stderr)
		}
	})
}

func TestConfigFile(t *testing.T) {
	text, _ := fixture(t, 30)
	dir := t.TempDir()
	cfg := filepath.Join(dir, "cardinalityd.yaml")
	writeFile(t, cfg, "source: scrape\ntarget: \"-\"\nformat: json\ntop-k: 2\npricing: datadog\nignore-label: [request_id, trace_id]\nconcurrency: 2\n")
	maxTop := func(r report.Report) int {
		longest := 0
		for _, m := range r.Metrics {
			for _, l := range m.Labels {
				longest = max(longest, len(l.TopValues))
			}
		}
		return longest
	}

	t.Run("provides defaults", func(t *testing.T) {
		// mustRun also proves that settings from a file are not reported as
		// flags without effect: one file may serve scrape and API runs.
		r := decode(t, mustRun(t, text, "analyze", "--config", cfg))

		if maxTop(r) != 2 || r.Pricing.Provider != "datadog" {
			t.Errorf("top values = %d, pricing = %q", maxTop(r), r.Pricing.Provider)
		}
		for i := range r.Findings {
			if label := r.Findings[i].Label; label == "request_id" || label == "trace_id" {
				t.Errorf("finding on %s although the file ignores it", label)
			}
		}
		if len(r.Findings) != 5 {
			t.Errorf("findings = %d, want the 5 not ignored", len(r.Findings))
		}
	})
	t.Run("the command line wins", func(t *testing.T) {
		r := decode(t, mustRun(t, text, "analyze", "--config", cfg, "--top-k", "5", "--pricing", "grafana-cloud"))

		if maxTop(r) != 5 || r.Pricing.Provider != "grafana-cloud" {
			t.Errorf("top values = %d, pricing = %q", maxTop(r), r.Pricing.Provider)
		}
	})
	t.Run("unknown key", func(t *testing.T) {
		bad := filepath.Join(dir, "bad.yaml")
		writeFile(t, bad, "sauce: scrape\n")

		got := run(t, text, nil, "analyze", "--config", bad)

		if got.code != ExitUsage || !strings.Contains(got.stderr, "sauce") {
			t.Errorf("exit %d, stderr %q", got.code, got.stderr)
		}
	})
}

func TestFlagsWithoutEffectAreReported(t *testing.T) {
	text, _ := fixture(t, 5)
	path := filepath.Join(t.TempDir(), "metrics.prom")
	writeFile(t, path, text)
	backend := newFakeBackend(t, parseExposition(t, text))
	vm := backend.victoriaMetrics()

	tests := []struct {
		name string
		args []string
		want []string
	}{
		{"API flags on a scrape", []string{"analyze", "--source", "scrape", "--target", path, "--concurrency", "2", "--lookback", "1h"},
			[]string{"--concurrency has no effect with --source scrape", "--lookback has no effect with --source scrape"}},
		{"HTTP flags on a file", []string{"analyze", "--source", "scrape", "--target", path, "--header", "X-A: b", "--timeout", "5s"},
			[]string{"--header has no effect on a file or stdin target", "--timeout has no effect on a file or stdin target"}},
		{"series flags on VictoriaMetrics", []string{"analyze", "--source", "prom-api", "--target", vm.URL, "--lookback", "1h", "--max-series-per-metric", "5"},
			[]string{"--max-series-per-metric has no effect on VictoriaMetrics",
				"--lookback sets only the window of the label value samples on VictoriaMetrics"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := runOK(t, "", append(tt.args, "--format", "json")...)
			r := decode(t, got.stdout)

			if len(r.Warnings) != len(tt.want) {
				t.Errorf("warnings = %q, want %d", r.Warnings, len(tt.want))
			}
			for _, want := range tt.want {
				if !strings.Contains(strings.Join(r.Warnings, "\n"), want) {
					t.Errorf("warnings %q lack %q", r.Warnings, want)
				}
			}
		})
	}
}

func TestFlagsWithoutEffectOnServerSideSummaries(t *testing.T) {
	summarised := analyze.Snapshot{Metrics: []analyze.MetricStats{{Name: "a", Summarized: true}, {Name: "b"}}}
	streamed := analyze.Snapshot{Metrics: []analyze.MetricStats{{Name: "a"}}}
	explicit := map[string]bool{"lookback": true, "max-series-per-metric": true}
	tests := []struct {
		name     string
		backend  string
		snapshot analyze.Snapshot
		want     []string
	}{
		{"Mimir's cardinality API", promapi.BackendMimir, summarised, []string{
			"--max-series-per-metric has no effect on metrics the backend summarised server-side " +
				"(Grafana Mimir's cardinality API counts the series active in its ingesters, without a time window)",
			"--lookback sets only the window of the label value samples on metrics the backend summarised server-side " +
				"(Grafana Mimir's cardinality API counts the series active in its ingesters, without a time window)",
		}},
		{"Mimir without it streams series", promapi.BackendMimir, streamed, nil},
		{"Prometheus", promapi.BackendPrometheus, streamed, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := &options{source: sourcePromAPI}

			got := o.ineffectiveFlags(runFacts{explicit: explicit, stats: source.Stats{Backend: tt.backend}, snapshot: tt.snapshot})

			if !slices.Equal(got, tt.want) {
				t.Errorf("warnings = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestMistypedTargetsNeverPrintCredentials(t *testing.T) {
	tests := []struct {
		name   string
		source string
		target string
	}{
		{"unescaped percent in the password", "scrape", "http://user:SECRET%ss@host/metrics"},
		{"bad port", "scrape", "http://user:SECRET@host:badport/metrics"},
		{"unclosed IPv6 bracket", "prom-api", "http://user:SECRET@[::1/m"},
		{"token as user name", "prom-api", "https://SECRET%zz@host"},
		{"hash in the password", "prom-api", "http://user:SEC#RET-SECRET@host:9090/"},
		{"slash in the password", "scrape", "http://user:SEC/RET-SECRET@host:9090/metrics"},
		{"question mark in the password", "prom-api", "http://user:SEC?RET-SECRET@host:9090"},
		{"digits then slash in the password", "scrape", "http://user:1234/SECRET@host/metrics"},
		{"token in the query of an unparseable URL", "scrape", "http://host:badport/metrics?token=SECRET"},
		{"no scheme, slash in the password", "prom-api", "user:SEC/SECRET@host:9090"},
		{"no scheme, API", "prom-api", "user:SECRET@host:9090"},
		{"no scheme, scrape", "scrape", "user:SECRET@host:9090/metrics"},
		{"unsupported scheme", "scrape", "ftp://user:SECRET@host/metrics"},
		{"unreachable host", "prom-api", "http://user:SECRET@127.0.0.1:1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := run(t, "", nil, "analyze", "--source", tt.source, "--target", tt.target, "--metric", "m")

			if got.code == ExitOK {
				t.Fatalf("exit 0 for %q", tt.target)
			}
			if strings.Contains(got.stderr, "SECRET") || strings.Contains(got.stdout, "SECRET") ||
				strings.Contains(got.stderr, "SEC") || strings.Contains(got.stderr, "1234") {
				t.Errorf("the credential, or part of it, is printed: %q", got.stderr)
			}
			if !strings.Contains(got.stderr, "--target") && !strings.Contains(got.stderr, "127.0.0.1") {
				t.Errorf("stderr %q does not say what was wrong with the target", got.stderr)
			}
		})
	}
}

func TestRedact(t *testing.T) {
	tests := []struct{ in, want string }{
		{"http://user:pw@host/metrics", "http://REDACTED@host/metrics"},
		{"http://user:p%ss@host:9090/a", "http://REDACTED@host:9090/a"},
		{"https://token@host", "https://REDACTED@host"},
		{"http://a@b@host/x", "http://REDACTED@host/x"},
		// A password with an unescaped separator: everything up to the last
		// "@" is taken for user information, whatever the parser would say.
		{"http://user:pa/ss@host/x", "http://REDACTED@host/x"},
		{"http://user:pa#ss@host:9090/", "http://REDACTED@host:9090/"},
		{"http://user:pa?ss@host", "http://REDACTED@host"},
		{"http://host/path", "http://host/path"},
		{"user:pw@host:9090", "REDACTED@host:9090"},
		{"user:pa/ss@host/metrics", "REDACTED@host/metrics"},
		{"dump@2026.prom", "dump@2026.prom"},
		{"metrics.prom", "metrics.prom"},
		{"-", "-"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := redact(tt.in); got != tt.want {
			t.Errorf("redact(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestAtSignOutsideUserInformationIsRefused(t *testing.T) {
	// It is what a password with an unescaped "/" leaves behind, and the
	// request would go to the wrong host with the rest of the password in
	// its path. A literal "@" that is meant can be written %40.
	for _, target := range []string{"http://127.0.0.1:1/metrics@v2", "http://127.0.0.1:1/metrics?user=a@b"} {
		got := run(t, "", nil, "analyze", "--source", "scrape", "--target", target)

		if got.code != ExitUsage || !strings.Contains(got.stderr, "%40") {
			t.Errorf("%s: exit %d, stderr %q", target, got.code, got.stderr)
		}
	}
}

func TestPricingProviders(t *testing.T) {
	text, truth := fixture(t, 1000)
	want := map[string]float64{
		"datadog":       float64(truth.Series) * 0.05,
		"grafana-cloud": float64(truth.Series) * 0.0065,
	}
	for provider, cost := range want {
		r := decode(t, mustRun(t, text, "analyze", "--source", "scrape", "--target", "-", "--format", "json", "--pricing", provider))

		if diff := r.Summary.EstimatedMonthlyCostUSD - cost; diff < -0.0001 || diff > 0.0001 {
			t.Errorf("%s: cost = %v, want %v", provider, r.Summary.EstimatedMonthlyCostUSD, cost)
		}
		if r.Pricing.DataVersion != 1 || r.Pricing.Currency != "USD" || r.Pricing.DataUpdated == "" {
			t.Errorf("%s: pricing = %+v", provider, r.Pricing)
		}
	}

	custom := filepath.Join(t.TempDir(), "prices.yaml")
	writeFile(t, custom, `version: 1
updated: "2030-01-02"
currency: USD
providers:
  acme:
    model: per-unit
    unit: series
    usd_per_unit_month: 2
`)
	r := decode(t, mustRun(t, text, "analyze", "--source", "scrape", "--target", "-", "--format", "json", "--prices", custom, "--pricing", "acme"))
	if r.Summary.EstimatedMonthlyCostUSD != float64(truth.Series)*2 || r.Pricing.DataUpdated != "2030-01-02" {
		t.Errorf("custom prices: summary = %+v, pricing = %+v", r.Summary, r.Pricing)
	}
}

func TestHeuristicFlags(t *testing.T) {
	text, _ := fixture(t, 30)
	base := []string{"analyze", "--source", "scrape", "--target", "-", "--format", "json"}

	strict := decode(t, mustRun(t, text, append(base[:len(base):len(base)], "--min-confidence", "0.99")...))
	if len(strict.Findings) != 0 {
		t.Errorf("findings at 0.99 = %+v, want none", strict.Findings)
	}
	ignored := decode(t, mustRun(t, text, append(base[:len(base):len(base)], "--ignore-label", "pod", "--ignore-label", "path")...))
	if len(ignored.Findings) != 5 {
		t.Errorf("findings = %d, want 5 after ignoring two labels", len(ignored.Findings))
	}
}

func TestDisplayTarget(t *testing.T) {
	tests := []struct{ in, want string }{
		{"-", "stdin"},
		{"metrics.prom", "metrics.prom"},
		{"/var/tmp/metrics.prom", "/var/tmp/metrics.prom"},
		{"C:\\metrics\\app.prom", "C:\\metrics\\app.prom"},
		{"http://host:9090", "http://host:9090"},
		{"http://host/select/0/prometheus/", "http://host/select/0/prometheus/"},
		{"https://host/metrics?token=abc#frag", "https://host/metrics"},
		{"http://host:badport/metrics?token=abc", "http://host:badport/metrics"},
		{"https://user:pass@host/metrics?token=abc#frag", "https://REDACTED@host/metrics"},
		{"ftp://user:pass@host/x", "ftp://REDACTED@host/x"},
		{"http://user:p%ss@host/metrics", "http://REDACTED@host/metrics"},
		{"http://user:pa#ss@host/metrics?x=1", "http://REDACTED@host/metrics"},
		{"user:pass@host:9090", "REDACTED@host:9090"},
	}
	for _, tt := range tests {
		if got := displayTarget(tt.in); got != tt.want {
			t.Errorf("displayTarget(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// headers is HTTP settings carrying one extra header.
func headers(name, value string) config.HTTP {
	return config.HTTP{Headers: []config.Header{{Name: name, Value: value}}}
}

func insecure(h config.HTTP) config.HTTP {
	h.InsecureSkipVerify = true
	return h
}

func TestCredentialWarning(t *testing.T) {
	token := config.HTTP{BearerToken: "t"}
	basic := config.HTTP{BasicUser: "u", BasicPassword: "p"}
	tests := []struct {
		name   string
		target string
		http   config.HTTP
		warn   bool
	}{
		{"token over http", "http://prometheus.example:9090", token, true},
		{"basic auth over http", "http://10.0.0.5:9090/metrics", basic, true},
		{"token over https", "https://prometheus.example", token, false},
		{"no credentials", "http://prometheus.example:9090", config.HTTP{}, false},
		{"localhost", "http://localhost:9090", token, false},
		{"IPv4 loopback", "http://127.0.0.1:9090", token, false},
		{"IPv6 loopback", "http://[::1]:9090", basic, false},
		{"file", "metrics.prom", token, false},
		{"stdin", "-", token, false},
		{"Authorization header over http", "http://prometheus.example", headers("Authorization", "Bearer x"), true},
		{"Proxy-Authorization header over http", "http://prometheus.example", headers("proxy-authorization", "Basic x"), true},
		{"Cookie header over http", "http://prometheus.example", headers("COOKIE", "s=1"), true},
		{"Authorization header over https", "https://prometheus.example", headers("Authorization", "Bearer x"), false},
		{"a tenant header is no credential", "http://mimir.example/prometheus", headers("X-Scope-OrgID", "team-a"), false},
		{"an API key header over http", "http://prometheus.example", headers("X-API-Key", "k"), true},
		{"a token header over http", "http://prometheus.example", headers("x-auth-token", "t"), true},
		{"token over https without verification", "https://prometheus.example", insecure(token), true},
		{"key header over https without verification", "https://prometheus.example", insecure(headers("Api-Key", "k")), true},
		{"no credentials over https without verification", "https://prometheus.example", insecure(config.HTTP{}), false},
		{"token to loopback without verification", "https://127.0.0.1:9090", insecure(token), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := credentialWarning(tt.target, tt.http)

			if (got != "") != tt.warn {
				t.Errorf("warning = %q, want one: %v", got, tt.warn)
			}
		})
	}
}

// TestFix_TakesOnlyFlagsThatChangeItsOutput pins that fix does not offer
// the cost and ownership flags, which change nothing it prints, and that a
// config file shared with analyze and top may still carry them.
func TestFix_TakesOnlyFlagsThatChangeItsOutput(t *testing.T) {
	text, _ := fixture(t, 30)
	_, flags, _ := strings.Cut(run(t, "", nil, "fix", "--help").stdout, "Flags:")
	for _, flag := range []string{"--pricing", "--prices", "--teams", "--format", "--limit", "--metric"} {
		if strings.Contains(flags, flag) {
			t.Errorf("fix --help offers %s", flag)
		}
	}
	args := []string{"fix", "fixture_path_requests_total", "--source", "scrape", "--target", "-"}

	if got := run(t, text, nil, append(args, "--pricing", "datadog")...); got.code != ExitUsage || !strings.Contains(got.stderr, "unknown flag: --pricing") {
		t.Errorf("fix --pricing: exit %d, stderr %q; want a usage error", got.code, got.stderr)
	}

	dir := t.TempDir()
	shared := filepath.Join(dir, "shared.yaml")
	writeFile(t, shared, "pricing: datadog\nprices: none.yaml\nteams: none.yaml\nlimit: 3\nformat: json\nmetric: [a]\nmin-confidence: 0.6\n")
	if got := run(t, text, nil, append(args, "--config", shared)...); got.code != ExitOK || !strings.Contains(got.stdout, "metric_relabel_configs:") {
		t.Errorf("fix with a shared config file: exit %d, stderr %q", got.code, got.stderr)
	}
	typo := filepath.Join(dir, "typo.yaml")
	writeFile(t, typo, "pricng: datadog\n")
	if got := run(t, text, nil, append(args, "--config", typo)...); got.code != ExitUsage || !strings.Contains(got.stderr, `unknown key "pricng"`) {
		t.Errorf("fix with a misspelt key: exit %d, stderr %q; want a usage error", got.code, got.stderr)
	}
}

func TestConfigFileThatCannotBeReadIsAFailureNotAUsageError(t *testing.T) {
	// Arrange: as for --teams and --prices, a file that cannot be read exits
	// 1; only its contents can be a usage error.
	missing := filepath.Join(t.TempDir(), "missing.yaml")

	// Act
	got := run(t, "", nil, "analyze", "--source", "scrape", "--target", "-", "--config", missing)

	// Assert
	if got.code != ExitError || !strings.Contains(got.stderr, "missing.yaml") {
		t.Errorf("exit %d, stderr %q; want exit %d naming the file", got.code, got.stderr, ExitError)
	}
}
