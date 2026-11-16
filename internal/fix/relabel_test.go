package fix

import (
	"strings"
	"testing"

	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/relabel"
	"go.yaml.in/yaml/v3"
)

// promRules loads YAML the way a scrape config would and validates every rule.
func promRules(t testing.TB, doc string) []*relabel.Config {
	t.Helper()
	var parsed struct {
		Rules []*relabel.Config `yaml:"metric_relabel_configs"`
	}
	if err := yaml.Unmarshal([]byte(doc), &parsed); err != nil {
		t.Fatalf("Prometheus relabel config does not parse: %v\n%s", err, doc)
	}
	for _, c := range parsed.Rules {
		if err := c.Validate(model.UTF8Validation); err != nil {
			t.Fatalf("invalid rule %+v: %v\n%s", c, err, doc)
		}
	}
	return parsed.Rules
}

// promAlternative loads the commented-out alternative after uncommenting it.
func promAlternative(t testing.TB, out string) []*relabel.Config {
	t.Helper()
	return promRules(t, uncommentedText(t, out))
}

// apply relabels one series given as name/value pairs.
func apply(cfgs []*relabel.Config, pairs ...string) (labels.Labels, bool) {
	b := labels.NewBuilder(labels.FromStrings(pairs...))
	keep := relabel.ProcessBuilder(b, cfgs...)
	return b.Labels(), keep
}

func assertRelabel(t testing.TB, cfgs []*relabel.Config, in, want []string) {
	t.Helper()
	got, keep := apply(cfgs, in...)
	if !keep || !labels.Equal(got, labels.FromStrings(want...)) {
		t.Errorf("relabel %q = %s (keep=%v), want %s", in, got, keep, labels.FromStrings(want...))
	}
}

// lookalikes are metric names that contain, extend or regex-match m.
func lookalikes(m string) []string {
	return []string{m + "_bucket", "x" + m, m + "x", m[:len(m)-1], strings.ToUpper(m), "other"}
}

func TestRelabel_DropLabelRemovesExactlyThatLabelFromExactlyThatMetric(t *testing.T) {
	const m = "http_requests_total"
	cfgs := promRules(t, writeYAML(t, m, Suggest(m, "request_id", uuidFinding())))

	assertRelabel(t, cfgs,
		[]string{"__name__", m, "request_id", "abc", "method", "GET", "request_id_kind", "a"},
		[]string{"__name__", m, "method", "GET", "request_id_kind", "a"})
	assertRelabel(t, cfgs, []string{"__name__", m, "method", "GET"}, []string{"__name__", m, "method", "GET"})
	for _, other := range lookalikes(m) {
		series := []string{"__name__", other, "request_id", "abc"}
		assertRelabel(t, cfgs, series, series)
	}
}

func TestRelabel_DropMetricDropsOnlyThatMetric(t *testing.T) {
	const m = "http_requests_total"
	cfgs := promAlternative(t, writeYAML(t, m, Suggest(m, "request_id", uuidFinding())))

	if _, keep := apply(cfgs, "__name__", m, "request_id", "abc"); keep {
		t.Errorf("series of %s kept, want dropped", m)
	}
	for _, other := range lookalikes(m) {
		series := []string{"__name__", other, "request_id", "abc"}
		assertRelabel(t, cfgs, series, series)
	}
}

func TestRelabel_NormalizeLabel(t *testing.T) {
	const m = "http_requests_total"
	once := promRules(t, writeYAML(t, m, Suggest(m, "path", pathFinding())))
	twice := append(append([]*relabel.Config{}, once...), once...)
	cases := []struct {
		name  string
		cfgs  []*relabel.Config
		in    string
		want  string
		other string // metric name; "" means m
	}{
		{"trailing id", once, "/api/users/123", "/api/users/:id", ""},
		{"id in the middle", once, "/api/users/123/orders", "/api/users/:id/orders", ""},
		{"query after an id is dropped", once, "/api/users/123?x=1", "/api/users/:id", ""},
		{"fragment after an id is dropped", once, "/api/users/123/orders#frag", "/api/users/:id/orders", ""},
		{"8 hex segment", once, "/commits/a1b2c3d4", "/commits/:id", ""},
		{"40 hex segment", once, "/c/d3ecfd5e8c1a9f2b7c4e6a0b1d2f3e4c5a6b7c8d", "/c/:id", ""},
		{"uuid segment", once, "/o/550e8400-e29b-41d4-a716-446655440000/items", "/o/:id/items", ""},
		{"url with uuid and query", once, "https://x.example/o/550e8400-e29b-41d4-a716-446655440000?x=1", "https://x.example/o/:id", ""},
		{"single digit is not an id", once, "/api/1/users", "/api/1/users", ""},
		{"query without an id is kept", once, "/api/users?page=2", "/api/users?page=2", ""},
		{"id only inside the query is kept", once, "/search?id=12345678", "/search?id=12345678", ""},
		{"digits followed by letters are not an id", once, "/users/123abc", "/users/123abc", ""},
		{"7 hex is not an id", once, "/blobs/a1b2c3d", "/blobs/a1b2c3d", ""},
		{"no id", once, "/api/v2/users", "/api/v2/users", ""},
		{"one rule rewrites the last id", once, "/api/users/123/orders/456", "/api/users/123/orders/:id", ""},
		{"two rules rewrite two ids", twice, "/api/users/123/orders/456", "/api/users/:id/orders/:id", ""},
		{"two rules rewrite two ids and drop the query", twice, "/a/12/b/34?x=1", "/a/:id/b/:id", ""},
		{"rule is idempotent without ids", twice, "/api/users/:id", "/api/users/:id", ""},
		{"other metric untouched", once, "/api/users/123", "/api/users/123", m + "_bucket"},
		{"prefix metric untouched", once, "/api/users/123", "/api/users/123", "x" + m},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			name := m
			if c.other != "" {
				name = c.other
			}
			assertRelabel(t, c.cfgs,
				[]string{"__name__", name, "path", c.in, "code", "200"},
				[]string{"__name__", name, "path", c.want, "code", "200"})
		})
	}
	assertRelabel(t, once, []string{"__name__", m, "code", "200"}, []string{"__name__", m, "code", "200"})
}

func TestRelabel_HostileNames(t *testing.T) {
	cases := []struct {
		name, metric, label string
		others              []string
	}{
		{"quote and newline in metric", "a.b\"c\n- action: drop", "request_id", []string{"axb\"c\n- action: drop", "a.b\"c"}},
		{"dollar in label", "m", "x$1", []string{"mm"}},
		{"braced dollar in label", "m", "${1}", []string{"mm"}},
		{"newline in label", "m", "a\nb", []string{"mm"}},
		{"leading newline in label", "m", "\n#", []string{"mm"}},
		{"leading newline in metric", "\n0", "l", []string{"0", "\n0x"}},
		{"regex metacharacters and semicolon in metric", `m.*;(x)|y[0-9]+$^\;`, "l", []string{"mfoo;x", "m", "y5", `m.*;(x)|y[0-9]+$^\`}},
		{"unicode line separators", "m\u2028- action: drop", "l\u2029", []string{"m"}},
		{"workflow commands", "::error::pwned", "##[add-mask]secret", []string{"mm", ":error::pwned"}},
		{"workflow commands after long text", longCommand, longCommand, []string{"mm"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			drop := writeYAML(t, c.metric, Suggest(c.metric, c.label, uuidFinding()))
			norm := writeYAML(t, c.metric, Suggest(c.metric, c.label, pathFinding()))
			dropCfgs, normCfgs := promRules(t, drop), promRules(t, norm)
			metricCfgs := promAlternative(t, drop)

			assertRelabel(t, dropCfgs,
				[]string{"__name__", c.metric, c.label, "v", "x", "keep", "x1", "keep"},
				[]string{"__name__", c.metric, "x", "keep", "x1", "keep"})
			assertRelabel(t, normCfgs,
				[]string{"__name__", c.metric, c.label, "/api/users/123"},
				[]string{"__name__", c.metric, c.label, "/api/users/:id"})
			if _, keep := apply(metricCfgs, "__name__", c.metric, c.label, "v"); keep {
				t.Errorf("drop-metric kept %q", c.metric)
			}
			for _, other := range c.others {
				series := []string{"__name__", other, c.label, "/api/users/123"}
				assertRelabel(t, dropCfgs, series, series)
				assertRelabel(t, normCfgs, series, series)
				assertRelabel(t, metricCfgs, series, series)
			}
		})
	}
}
