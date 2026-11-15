package cli

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/source"
)

// rowPattern matches a metric's row in top's table and its heading in
// analyze's.
var rowPattern = regexp.MustCompile(`(?m)^(\s+\d+\s+|#\d+ )m\d\d\b`)

// TestNamedMetrics_AreAllShown pins what --limit does next to --metric:
// without it every named metric is shown, with it the view is cut to the
// N largest, and neither case warns.
func TestNamedMetrics_AreAllShown(t *testing.T) {
	// Arrange: one more metric than the default --limit, all of them named.
	var text strings.Builder
	var series []source.Series
	named := make([]string, 0, 2*(defaultLimit+1))
	for i := range defaultLimit + 1 {
		name := fmt.Sprintf("m%02d", i)
		named = append(named, "--metric", name)
		for j := range i + 1 {
			fmt.Fprintf(&text, "%s{id=\"%d\"} 1\n", name, j)
			series = append(series, source.Series{Metric: name, Labels: []source.Label{{Name: "id", Value: fmt.Sprint(j)}}})
		}
	}
	backend := newFakeBackend(t, series)
	api := backend.prometheus()
	sources := map[string][]string{
		"scrape":   {"--source", "scrape", "--target", "-"},
		"prom-api": {"--source", "prom-api", "--target", api.URL},
	}
	for name, src := range sources {
		for _, command := range []string{"top", "analyze"} {
			for _, tt := range []struct {
				limit []string
				want  int
			}{
				{nil, defaultLimit + 1},
				{[]string{"--limit", "2"}, 2},
			} {
				t.Run(fmt.Sprintf("%s %s %v", name, command, tt.limit), func(t *testing.T) {
					// Act
					args := append(append(append([]string{command}, src...), named...), tt.limit...)
					got := run(t, text.String(), nil, args...)

					// Assert
					if got.code != ExitOK || strings.Contains(got.stdout+got.stderr, "--limit has no effect") {
						t.Fatalf("exit %d, stderr %q", got.code, got.stderr)
					}
					if rows := len(rowPattern.FindAllString(got.stdout, -1)); rows != tt.want {
						t.Errorf("%d metrics shown, want %d:\n%s", rows, tt.want, got.stdout)
					}
				})
			}
		}
	}
}
