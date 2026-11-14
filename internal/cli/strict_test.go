package cli

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestStrict_ExitCodeFollowsTheReport(t *testing.T) {
	text, _ := fixture(t, 30)
	api := newFakeBackend(t, parseExposition(t, text)).prometheus()
	scrape := []string{"--source", "scrape", "--target", "-"}
	commands := []struct {
		name string
		args []string
	}{
		{"analyze table", []string{"analyze"}},
		{"analyze json", []string{"analyze", "--format", "json"}},
		{"top table", []string{"top"}},
		{"top json", []string{"top", "--format", "json"}},
		{"fix", []string{"fix", "fixture_uuid_requests_total"}},
	}
	reports := []struct {
		name    string
		args    []string
		want    string // the --strict line on stderr; "" for a clean report
		wantFix string // the same for fix, which warns about an incomplete metric itself
	}{
		{"clean", scrape, "", ""},
		{"warning only", append(scrape[:len(scrape):len(scrape)], "--lookback", "1h"),
			"the report has 1 warning", "the report has 1 warning"},
		{"incomplete metric only", []string{"--source", "prom-api", "--target", api.URL,
			"--metric", "fixture_uuid_requests_total", "--max-series-per-metric", "10"},
			"the report has 1 incomplete metric", "the report has 1 warning and 1 incomplete metric"},
	}
	for _, c := range commands {
		for _, rep := range reports {
			t.Run(c.name+"/"+rep.name, func(t *testing.T) {
				// fix names its metric itself.
				args := slices.Concat(c.args, rep.args)
				if c.name == "fix" {
					args = removeMetricFlag(args)
				}
				want := rep.want
				if c.name == "fix" {
					want = rep.wantFix
				}

				lenient := run(t, text, nil, args...)
				strict := run(t, text, nil, append(args, "--strict")...)

				if lenient.code != ExitOK {
					t.Fatalf("without --strict: exit %d, stderr %q", lenient.code, lenient.stderr)
				}
				if strict.stdout != lenient.stdout {
					t.Errorf("--strict changed stdout:\n%s\n---\n%s", strict.stdout, lenient.stdout)
				}
				if want == "" {
					if strict.code != ExitOK || strict.stderr != lenient.stderr {
						t.Errorf("clean report: exit %d, stderr %q", strict.code, strict.stderr)
					}
					return
				}
				if strict.code != ExitIncomplete {
					t.Errorf("exit %d, want %d", strict.code, ExitIncomplete)
				}
				if line := "error: --strict: " + want + "\n"; strict.stderr != lenient.stderr+line {
					t.Errorf("stderr = %q, want %q followed by %q", strict.stderr, lenient.stderr, line)
				}
			})
		}
	}
}

// removeMetricFlag drops a --metric NAME pair, which fix does not take.
func removeMetricFlag(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == "--metric" {
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out
}

func TestStrict_ErrorsKeepTheirExitCodes(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want int
	}{
		{"analyze failure", []string{"analyze", "--source", "prom-api", "--target", "http://127.0.0.1:1"}, ExitError},
		{"top failure", []string{"top", "--source", "prom-api", "--target", "http://127.0.0.1:1"}, ExitError},
		{"fix failure", []string{"fix", "m", "--source", "prom-api", "--target", "http://127.0.0.1:1"}, ExitError},
		{"analyze usage", []string{"analyze", "--source", "scrape", "--target", "-", "--format", "xml"}, ExitUsage},
		{"top usage", []string{"top", "--source", "scrape"}, ExitUsage},
		{"fix usage", []string{"fix", "--source", "scrape", "--target", "-"}, ExitUsage},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := run(t, "", nil, append(tt.args, "--strict")...)

			if got.code != tt.want || strings.Contains(got.stderr, "--strict:") {
				t.Errorf("exit %d, stderr %q; want %d", got.code, got.stderr, tt.want)
			}
		})
	}
}

func TestStrict_FromTheConfigFile(t *testing.T) {
	text, _ := fixture(t, 5)
	cfg := filepath.Join(t.TempDir(), "cardinalityd.yaml")
	writeFile(t, cfg, "strict: true\n")
	warning := []string{"analyze", "--source", "scrape", "--target", "-", "--lookback", "1h", "--config", cfg}

	fromFile := run(t, text, nil, warning...)
	overridden := run(t, text, nil, slices.Concat(warning, []string{"--strict=false"})...)

	if fromFile.code != ExitIncomplete || !strings.HasSuffix(fromFile.stderr, "error: --strict: the report has 1 warning\n") {
		t.Errorf("strict: true in the file: exit %d, stderr %q", fromFile.code, fromFile.stderr)
	}
	if overridden.code != ExitOK || overridden.stderr != "" {
		t.Errorf("--strict=false on the command line: exit %d, stderr %q", overridden.code, overridden.stderr)
	}
}

func TestStrict_CountsEveryWarning(t *testing.T) {
	text, _ := fixture(t, 5)

	got := run(t, text, nil, "top", "--source", "scrape", "--target", "-", "--lookback", "1h", "--concurrency", "2", "--strict")

	if got.code != ExitIncomplete || got.stderr != "error: --strict: the report has 2 warnings\n" {
		t.Errorf("exit %d, stderr %q", got.code, got.stderr)
	}
	if strings.Contains(got.stderr, "--help") {
		t.Errorf("stderr %q: a report that is incomplete is not a usage error", got.stderr)
	}
}
