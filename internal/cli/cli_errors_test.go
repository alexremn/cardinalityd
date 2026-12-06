package cli

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFix_Errors(t *testing.T) {
	text, _ := fixture(t, 5)

	t.Run("unknown metric", func(t *testing.T) {
		got := run(t, text, nil, "fix", "no_such_metric", "--source", "scrape", "--target", "-")

		if got.code != ExitError || !strings.Contains(got.stderr, `metric "no_such_metric" was not found`) {
			t.Errorf("exit %d, stderr %q", got.code, got.stderr)
		}
		if got.stdout != "" {
			t.Errorf("stdout = %q, want nothing on failure", got.stdout)
		}
	})
	t.Run("missing argument", func(t *testing.T) {
		got := run(t, text, nil, "fix", "--source", "scrape", "--target", "-")

		if got.code != ExitUsage {
			t.Errorf("exit %d, want %d", got.code, ExitUsage)
		}
	})
	t.Run("empty metric", func(t *testing.T) {
		got := run(t, text, nil, "fix", "", "--source", "scrape", "--target", "-")

		if got.code != ExitUsage {
			t.Errorf("exit %d, want %d", got.code, ExitUsage)
		}
	})
}

func TestUsageError_TokenAndBasicAuth(t *testing.T) {
	// Arrange: the token comes from the environment, the user from a flag.
	env := map[string]string{envBearerToken: "token"}

	// Act
	got := run(t, "", env, "analyze", "--source", "scrape", "--target", "-", "--basic-auth-user", "u")

	// Assert
	if got.code != ExitUsage || !strings.Contains(got.stderr, "mutually exclusive") {
		t.Errorf("exit %d, stderr %q; want %d and the conflict named", got.code, got.stderr, ExitUsage)
	}
}

func TestUsageErrors(t *testing.T) {
	ok := []string{"analyze", "--source", "scrape", "--target", "-"}
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"no source", []string{"analyze", "--target", "-"}, "--source is required"},
		{"unknown source", []string{"analyze", "--source", "tsdb", "--target", "-"}, `unknown --source "tsdb"`},
		{"no target", []string{"analyze", "--source", "scrape"}, "--target is required"},
		{"unknown format", append(ok[:len(ok):len(ok)], "--format", "xml"), `unknown --format "xml"`},
		{"negative limit", append(ok[:len(ok):len(ok)], "--limit", "-1"), "--limit must not be negative"},
		{"limit beyond what a backend lists", []string{"analyze", "--source", "prom-api", "--target", "http://127.0.0.1:1", "--limit", "10001"}, "--limit must be at most 10000"},
		{"confidence that is not a number", append(ok[:len(ok):len(ok)], "--min-confidence", "NaN"), "--min-confidence must be above 0"},
		{"negative max duration", append(ok[:len(ok):len(ok)], "--max-duration", "-1s"), "--max-duration must not be negative"},
		{"negative memory limit", append(ok[:len(ok):len(ok)], "--memory-limit", "-1"), "--memory-limit must not be negative"},
		{"memory limit beyond what a shift into bytes holds", append(ok[:len(ok):len(ok)], "--memory-limit", "17592186044417"),
			"--memory-limit must be at most 16777216"},
		{"empty metric", append(ok[:len(ok):len(ok)], "--metric", ""), "--metric must not be empty"},
		{"metric name longer than the analysis accepts", append(ok[:len(ok):len(ok)], "--metric", strings.Repeat("m", 1025)),
			"--metric is 1025 bytes long, more than the 1024 a metric name may have"},
		{"top-k zero", append(ok[:len(ok):len(ok)], "--top-k", "0"), "--top-k must be between"},
		{"top-k huge", append(ok[:len(ok):len(ok)], "--top-k", "1001"), "--top-k must be between"},
		{"exact-limit zero", append(ok[:len(ok):len(ok)], "--exact-limit", "0"), "--exact-limit must be at least 1"},
		{"confidence zero", append(ok[:len(ok):len(ok)], "--min-confidence", "0"), "--min-confidence must be above 0"},
		{"confidence above one", append(ok[:len(ok):len(ok)], "--min-confidence", "1.5"), "--min-confidence must be above 0"},
		{"concurrency zero", append(ok[:len(ok):len(ok)], "--concurrency", "0"), "--concurrency must be between"},
		{"concurrency huge", append(ok[:len(ok):len(ok)], "--concurrency", "65"), "--concurrency must be between"},
		{"series cap zero", append(ok[:len(ok):len(ok)], "--max-series-per-metric", "0"), "--max-series-per-metric must be at least 1"},
		{"lookback zero", append(ok[:len(ok):len(ok)], "--lookback", "0s"), "--lookback must be positive"},
		{"negative timeout", append(ok[:len(ok):len(ok)], "--timeout", "-1s"), "--timeout must not be negative"},
		{"password without user", append(ok[:len(ok):len(ok)], "--basic-auth-password-file", "x"), "needs --basic-auth-user"},
		{"unknown pricing", append(ok[:len(ok):len(ok)], "--pricing", "aws"), "aws"},
		{"bad header", append(ok[:len(ok):len(ok)], "--header", "no-colon"), "header"},
		{"basic auth user with a colon", append(ok[:len(ok):len(ok)], "--basic-auth-user", "a:b"), "must not contain ':'"},
		{"unknown flag", append(ok[:len(ok):len(ok)], "--frobnicate"), "unknown flag"},
		{"flag value of the wrong type", append(ok[:len(ok):len(ok)], "--limit", "many"), "invalid argument"},
		{"unexpected argument", append(ok[:len(ok):len(ok)], "extra"), "unknown command"},
		{"unknown command", []string{"explode"}, "unknown command"},
		{"scrape target with a bad scheme", []string{"analyze", "--source", "scrape", "--target", "ftp://x/metrics"}, "ftp"},
		{"api target that is not a URL", []string{"analyze", "--source", "prom-api", "--target", "prometheus"}, "prometheus"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := run(t, "", nil, tt.args...)

			if got.code != ExitUsage {
				t.Errorf("exit %d, want %d (stderr: %s)", got.code, ExitUsage, got.stderr)
			}
			if !strings.Contains(got.stderr, tt.want) {
				t.Errorf("stderr %q lacks %q", got.stderr, tt.want)
			}
			if !strings.Contains(got.stderr, "--help") {
				t.Errorf("stderr %q does not point to --help", got.stderr)
			}
			if got.stdout != "" {
				t.Errorf("stdout = %q, want nothing", got.stdout)
			}
		})
	}
}

func TestRuntimeErrors(t *testing.T) {
	text, _ := fixture(t, 5)
	dir := t.TempDir()
	badPrices := filepath.Join(dir, "prices.yaml")
	writeFile(t, badPrices, "version: 99\n")
	badTeams := filepath.Join(dir, "teams.yaml")
	writeFile(t, badTeams, "version: 1\nrules: [{owner: \"\"}]\n")
	hostile := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		fmt.Fprint(w, "nope\x1b[2J\r\nerror: forged line")
	}))
	defer hostile.Close()
	ok := []string{"analyze", "--source", "scrape", "--target", "-"}

	tests := []struct {
		name string
		args []string
		want string
	}{
		{"missing file", []string{"analyze", "--source", "scrape", "--target", filepath.Join(dir, "absent.prom")}, "absent.prom"},
		{"malformed exposition", ok, ""},
		{"missing prices file", append(ok[:len(ok):len(ok)], "--prices", filepath.Join(dir, "absent.yaml")), "--prices"},
		{"unsupported prices version", append(ok[:len(ok):len(ok)], "--prices", badPrices), "version"},
		{"invalid teams file", append(ok[:len(ok):len(ok)], "--teams", badTeams), "--teams"},
		{"missing token file", append(ok[:len(ok):len(ok)], "--bearer-token-file", filepath.Join(dir, "absent.token")), "absent.token"},
		{"server error", []string{"analyze", "--source", "scrape", "--target", hostile.URL}, "418"},
		{"unreachable api", []string{"analyze", "--source", "prom-api", "--target", "http://127.0.0.1:1"}, "127.0.0.1:1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stdin := text
			if tt.name == "malformed exposition" {
				stdin = "this is {not an exposition\n"
			}

			got := run(t, stdin, nil, tt.args...)

			if got.code != ExitError {
				t.Errorf("exit %d, want %d (stderr: %s)", got.code, ExitError, got.stderr)
			}
			if !strings.HasPrefix(got.stderr, "error: ") || !strings.Contains(got.stderr, tt.want) {
				t.Errorf("stderr %q lacks %q", got.stderr, tt.want)
			}
			if strings.ContainsAny(got.stderr, "\x1b\r") {
				t.Errorf("stderr carries raw control characters: %q", got.stderr)
			}
			if strings.Contains(got.stderr, "\nerror: forged line") {
				t.Errorf("server text forged a line of its own: %q", got.stderr)
			}
			if got.stdout != "" {
				t.Errorf("stdout = %q, want nothing on failure", got.stdout)
			}
		})
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, os.ErrClosed }

func TestOutputWriteFailureIsAnError(t *testing.T) {
	text, _ := fixture(t, 2)
	for _, args := range [][]string{
		{"analyze", "--source", "scrape", "--target", "-"},
		{"analyze", "--source", "scrape", "--target", "-", "--format", "json"},
		{"top", "--source", "scrape", "--target", "-"},
		{"fix", "fixture_uuid_requests_total", "--source", "scrape", "--target", "-"},
	} {
		var stderr bytes.Buffer
		code := Execute(context.Background(), args, IO{
			Stdin: strings.NewReader(text), Stdout: brokenWriter{}, Stderr: &stderr,
			Getenv: func(string) string { return "" }, Now: func() time.Time { return fixedNow },
		})

		if code != ExitError {
			t.Errorf("%v: exit %d with a closed stdout, want %d", args, code, ExitError)
		}
	}
}

func TestVersionAndHelp(t *testing.T) {
	version := run(t, "", nil, "--version")
	if version.code != ExitOK || !strings.HasPrefix(version.stdout, "cardinalityd dev (commit none") {
		t.Errorf("--version: exit %d, stdout %q", version.code, version.stdout)
	}
	for _, args := range [][]string{nil, {"--help"}, {"analyze", "--help"}, {"top", "--help"}, {"fix", "--help"}} {
		got := run(t, "", nil, args...)
		if got.code != ExitOK || !strings.Contains(got.stdout, "cardinalityd") || got.stderr != "" {
			t.Errorf("%v: exit %d, stderr %q", args, got.code, got.stderr)
		}
	}
	help := run(t, "", nil, "analyze", "--help").stdout
	for _, flag := range []string{"--source", "--target", "--format", "--limit", "--pricing", "--teams", "--concurrency", "--strict", envBearerToken} {
		if !strings.Contains(help, flag) {
			t.Errorf("analyze --help does not mention %s", flag)
		}
	}
	for _, command := range []string{"top", "fix"} {
		if help := run(t, "", nil, command, "--help").stdout; !strings.Contains(help, "--strict") {
			t.Errorf("%s --help does not mention --strict", command)
		}
	}
}

func TestFixHelp_OffersOnlyItsSources(t *testing.T) {
	help := run(t, "", nil, "fix", "--help").stdout

	// The long text explains why otlp is refused; the flags must not offer it.
	_, flags, found := strings.Cut(help, "Flags:")
	if !found || strings.Contains(strings.ToLower(flags), "otlp") {
		t.Errorf("fix --help flags offer OTLP:\n%s", flags)
	}
	if !strings.Contains(flags, "where to read series from: scrape or prom-api") {
		t.Errorf("fix --help does not name its sources:\n%s", flags)
	}
}

func TestCancelledContextStopsTheRun(t *testing.T) {
	text, _ := fixture(t, 5)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var stdout, stderr bytes.Buffer

	code := Execute(ctx, []string{"analyze", "--source", "scrape", "--target", "-"}, IO{
		Stdin: strings.NewReader(text), Stdout: &stdout, Stderr: &stderr,
		Getenv: func(string) string { return "" }, Now: func() time.Time { return fixedNow },
	})

	if code != ExitError || !strings.Contains(stderr.String(), "context canceled") {
		t.Errorf("exit %d, stderr %q", code, stderr.String())
	}
}
