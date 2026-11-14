package cli

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/config"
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
	text, truth := fixture(t, 30)
	dir := t.TempDir()
	cfg := filepath.Join(dir, "cardinalityd.yaml")
	writeFile(t, cfg, "source: scrape\ntarget: \"-\"\nformat: json\nlimit: 2\npricing: datadog\nignore-label: [request_id, trace_id]\n")

	t.Run("provides defaults", func(t *testing.T) {
		r := decode(t, mustRun(t, text, "analyze", "--config", cfg))

		if len(r.Metrics) != 2 || r.Pricing.Provider != "datadog" {
			t.Errorf("metrics = %d, pricing = %q", len(r.Metrics), r.Pricing.Provider)
		}
	})
	t.Run("the command line wins", func(t *testing.T) {
		r := decode(t, mustRun(t, text, "analyze", "--config", cfg, "--limit", "0", "--pricing", "grafana-cloud"))

		if len(r.Metrics) != len(truth.Metrics) || r.Pricing.Provider != "grafana-cloud" {
			t.Errorf("metrics = %d, pricing = %q", len(r.Metrics), r.Pricing.Provider)
		}
		for _, f := range r.Findings {
			if f.Label == "request_id" || f.Label == "trace_id" {
				t.Errorf("finding on %s although the file ignores it", f.Label)
			}
		}
		if len(r.Findings) != 5 {
			t.Errorf("findings = %d, want the 5 not ignored", len(r.Findings))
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
		{"http://host:9090", "http://host:9090"},
		{"https://user:pass@host/metrics?token=abc#frag", "https://host/metrics"},
		{"http://host/select/0/prometheus/", "http://host/select/0/prometheus/"},
		{"ftp://user:pass@host/x", "ftp://host/x"},
		{"C:\\metrics\\app.prom", "C:\\metrics\\app.prom"},
	}
	for _, tt := range tests {
		if got := displayTarget(tt.in); got != tt.want {
			t.Errorf("displayTarget(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestPlaintextCredentialWarning(t *testing.T) {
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
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := plaintextCredentialWarning(tt.target, tt.http)

			if (got != "") != tt.warn {
				t.Errorf("warning = %q, want one: %v", got, tt.warn)
			}
		})
	}
}
