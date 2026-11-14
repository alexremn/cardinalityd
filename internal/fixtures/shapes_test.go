package fixtures

import (
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// shapes are the exact value shapes per heuristic.
var shapes = map[string]*regexp.Regexp{
	"uuid":         regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`),
	"hex-id":       regexp.MustCompile(`^[0-9a-f]{32}$`),
	"numeric-id":   regexp.MustCompile(`^[1-9]\d{4,8}$`),
	"timestamp":    regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$`),
	"ip-address":   regexp.MustCompile(`^\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}$`),
	"pod-suffix":   regexp.MustCompile(`^[a-z]+-[bcdfghjklmnpqrstvwxz2456789]{9}-[bcdfghjklmnpqrstvwxz2456789]{5}$`),
	"path-with-id": regexp.MustCompile(`^/api/users/[1-9]\d{4,7}/orders$`),
}

// shapeExtra checks what a regexp cannot express.
func shapeExtra(heuristic, v string) bool {
	switch heuristic {
	case "hex-id":
		return strings.ContainsAny(v, "0123456789") && strings.ContainsAny(v, "abcdef")
	case "timestamp":
		ts, err := time.Parse(time.RFC3339, v)
		return err == nil && ts.UTC().Format(time.RFC3339) == v
	case "ip-address":
		addr, err := netip.ParseAddr(v)
		return err == nil && addr.Is4()
	}
	return true
}

func TestGenerate_ExplodingValuesHaveTheirShapeAndAreUnique(t *testing.T) {
	// Arrange
	const scale = 3000
	out, truth := generate(t, Spec{Seed: 11, Scale: scale})
	series, _ := parseExposition(t, out)

	for _, m := range truth.Metrics {
		if m.Heuristic == "" {
			continue
		}
		t.Run(m.Heuristic, func(t *testing.T) {
			// Act
			seen := map[string]bool{}
			for _, s := range series {
				if s.metric != m.Name {
					continue
				}
				v := s.labels[m.ExplodingLabel]
				seen[v] = true
				// Assert
				if !shapes[m.Heuristic].MatchString(v) || !shapeExtra(m.Heuristic, v) {
					t.Errorf("%s=%q does not have the %s shape", m.ExplodingLabel, v, m.Heuristic)
				}
				if env := s.labels["env"]; env != "prod" && env != "staging" && env != "dev" {
					t.Errorf("env=%q", env)
				}
			}
			if len(seen) != scale {
				t.Errorf("%d distinct %s values, want %d", len(seen), m.ExplodingLabel, scale)
			}
		})
	}
}

func TestGenerate_NumericIDsCoverFiveToNineDigits(t *testing.T) {
	// Arrange
	out, _ := generate(t, Spec{Seed: 5, Scale: 1000})
	series, _ := parseExposition(t, out)

	// Act
	lengths := map[int]bool{}
	for _, s := range series {
		if s.metric == "fixture_numeric_orders_total" {
			lengths[len(s.labels["order_id"])] = true
		}
	}

	// Assert
	for d := 5; d <= 9; d++ {
		if !lengths[d] {
			t.Errorf("no %d-digit order_id among 1000", d)
		}
	}
}

// lookalikes catch any value resembling an exploding shape, more loosely
// than the shapes themselves.
var lookalikes = []*regexp.Regexp{
	regexp.MustCompile(`[0-9a-fA-F]{8}`),                          // uuid, hex-id
	regexp.MustCompile(`^\d{5,}$`),                                // numeric-id, epoch
	regexp.MustCompile(`\d{4}-\d{2}-\d{2}`),                       // timestamp
	regexp.MustCompile(`-[bcdfghjklmnpqrstvwxz2456789]{5}$`),      // pod-suffix (weak)
	regexp.MustCompile(`(^|/)(\d{2,}|[0-9a-fA-F]{8,})(/|$|\?)`),   // path-with-id segment
	regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-.*`), // uuid prefix
}

func TestGenerate_ControlValuesLookLikeNoExplodingShape(t *testing.T) {
	// Arrange
	out, truth := generate(t, Spec{Seed: 13, Scale: 5})
	series, _ := parseExposition(t, out)
	controls := map[string]bool{}
	for _, m := range truth.Metrics {
		if m.Heuristic == "" {
			controls[m.Name] = true
		}
	}

	// Act + Assert
	for _, s := range series {
		if !controls[s.metric] && s.labels["env"] == "" {
			t.Fatalf("series %+v is neither a control nor exploding", s)
		}
		labelValues := s.labels
		if !controls[s.metric] {
			labelValues = map[string]string{"env": s.labels["env"]}
		}
		for name, v := range labelValues {
			if name == "le" || name == "cpu" || name == "code" {
				// Bounded numeric dimensions by design; checked below.
				continue
			}
			for _, re := range lookalikes {
				if re.MatchString(v) {
					t.Errorf("%s{%s=%q} resembles an exploding shape (%s)", s.metric, name, v, re)
				}
			}
			_, addrErr := netip.ParseAddr(v)
			_, portErr := netip.ParseAddrPort(v)
			if addrErr == nil || portErr == nil {
				t.Errorf("%s{%s=%q} parses as an IP address", s.metric, name, v)
			}
		}
		if n, err := strconv.Atoi(s.labels["cpu"]); s.labels["cpu"] != "" && (err != nil || n > 15) {
			t.Errorf("cpu=%q out of 0..15", s.labels["cpu"])
		}
		if c := s.labels["code"]; c != "" && len(c) != 3 {
			t.Errorf("code=%q is not a 3-digit status", c)
		}
	}
}

func TestGenerate_QueueNamesArePlainWords(t *testing.T) {
	plain := regexp.MustCompile(`^[a-z]+$`)
	for _, q := range queues {
		if !plain.MatchString(q) {
			t.Errorf("queue %q is not a plain lowercase word", q)
		}
	}
	if len(queues) != 8 {
		t.Errorf("%d queues, want 8", len(queues))
	}
}
