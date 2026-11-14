package fix

import (
	"bytes"
	"reflect"
	"testing"
	"unicode/utf8"
)

func FuzzWriteYAML(f *testing.F) {
	seeds := [][2]string{
		{"http_requests_total", "request_id"},
		{"a.b\"c\n- action: drop", "x$1"},
		{`m.*;(x)|y[0-9]+$^\;`, "a\nb"},
		{"m\u2028x", "l\u2029\u0085\r"},
		{"\xff", "\xfe"},
		{"", ""},
		{"x\n\n", "\n"},
		{"yes", "~"},
	}
	for _, s := range seeds {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, metric, label string) {
		drop := Suggest(metric, label, uuidFinding())
		norm := Suggest(metric, label, pathFinding())
		var buf bytes.Buffer
		if err := WriteYAML(&buf, metric, []Suggestion{drop, norm}); err != nil {
			t.Fatalf("WriteYAML: %v", err)
		}
		out := buf.String()

		want := []RelabelConfig{drop.Options[0].Relabel[0], norm.Options[0].Relabel[0]}
		if rules := decodeStrict(t, out); !reflect.DeepEqual(rules, want) {
			t.Fatalf("active rules = %+v, want %+v\n%s", rules, want, out)
		}
		if alt := uncommentAlternative(t, out); !reflect.DeepEqual(alt, drop.Options[1].Relabel) {
			t.Fatalf("commented alternative = %+v, want %+v\n%s", alt, drop.Options[1].Relabel, out)
		}
		if out[len(out)-1] != '\n' {
			t.Fatalf("output does not end with a newline")
		}

		// Names Prometheus itself accepts must also relabel correctly.
		if metric == "" || !utf8.ValidString(metric) || label == "" || label == "__name__" || !utf8.ValidString(label) {
			return
		}
		assertRelabel(t, promRules(t, writeYAML(t, metric, drop)),
			[]string{"__name__", metric, label, "v"}, []string{"__name__", metric})
		assertRelabel(t, promRules(t, writeYAML(t, metric, norm)),
			[]string{"__name__", metric, label, "/u/42"}, []string{"__name__", metric, label, "/u/:id"})
		if _, keep := apply(promAlternative(t, out), "__name__", metric); keep {
			t.Fatalf("drop-metric kept %q", metric)
		}
	})
}
