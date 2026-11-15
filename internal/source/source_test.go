package source

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTypeOf(t *testing.T) {
	families := map[string]string{
		"http_requests":       TypeCounter,
		"text_requests_total": TypeCounter, // text format names the counter with its suffix
		"latency_seconds":     TypeHistogram,
		"rpc_seconds":         TypeSummary,
		"queue_size":          TypeGaugeHistogram,
		"build":               TypeInfo,
		"feature":             TypeStateSet,
		"temperature":         TypeGauge,
		"temperature_total":   TypeGauge, // declared on its own: the exact name wins
		"jobs_count":          TypeGauge,
		"jobs":                TypeHistogram,
		"legacy":              "unknown",
		"legacy_total":        "untyped",
		"shouty":              "COUNTER",
		"spaced":              "gauge histogram",
		"spaced_total":        "",
	}
	tests := []struct {
		metric string
		want   string
	}{
		{"temperature", TypeGauge},
		{"text_requests_total", TypeCounter},
		{"http_requests_total", TypeCounter},
		{"http_requests_created", TypeCounter},
		{"latency_seconds_bucket", TypeHistogram},
		{"latency_seconds_count", TypeHistogram},
		{"latency_seconds_sum", TypeHistogram},
		{"latency_seconds_created", TypeHistogram},
		{"rpc_seconds", TypeSummary},
		{"rpc_seconds_count", TypeSummary},
		{"rpc_seconds_sum", TypeSummary},
		{"rpc_seconds_created", TypeSummary},
		{"queue_size_bucket", TypeGaugeHistogram},
		{"queue_size_gcount", TypeGaugeHistogram},
		{"queue_size_gsum", TypeGaugeHistogram},
		{"build_info", TypeInfo},
		{"feature", TypeStateSet},
		{"temperature_total", TypeGauge},
		{"jobs_count", TypeGauge},
		{"jobs_sum", TypeHistogram},
		// A suffix counts only when the family's type produces it.
		{"temperature_bucket", ""},
		{"http_requests_bucket", ""},
		{"http_requests_info", ""},
		{"rpc_seconds_bucket", ""},
		{"rpc_seconds_total", ""},
		{"latency_seconds_gcount", ""},
		{"queue_size_count", ""},
		{"queue_size_sum", ""},
		{"queue_size_created", ""},
		{"feature_total", ""},
		// The exact name wins whatever samples the type would produce.
		{"build", TypeInfo},
		{"http_requests", TypeCounter},
		// Unknown and invalid declarations tell nothing.
		{"legacy", ""},
		{"legacy_total", ""},
		{"shouty", ""},
		{"shouty_total", ""},
		{"spaced_bucket", ""},
		{"spaced_total", ""},
		{"undeclared", ""},
		{"undeclared_total", ""},
		{"", ""},
		{"_total", ""},
	}
	for _, tt := range tests {
		t.Run(tt.metric, func(t *testing.T) {
			if got := TypeOf(families, tt.metric); got != tt.want {
				t.Errorf("TypeOf(%q) = %q, want %q", tt.metric, got, tt.want)
			}
		})
	}
}

func TestTypeOf_NilFamilies(t *testing.T) {
	if got := TypeOf(nil, "http_requests_total"); got != "" {
		t.Errorf("TypeOf(nil) = %q, want unknown", got)
	}
}

func TestTypeFamilies(t *testing.T) {
	tests := []struct {
		metric string
		want   []string
	}{
		{"x_bucket", []string{"x_bucket", "x"}},
		{"x_gcount", []string{"x_gcount", "x"}},
		{"x_count", []string{"x_count", "x"}},
		{"a_b_total", []string{"a_b_total", "a_b"}},
		{"z_created", []string{"z_created", "z"}},
		{"w_info", []string{"w_info", "w"}},
		{"_total", []string{"_total", ""}},
		{"plain", []string{"plain"}},
		{"q_seconds", []string{"q_seconds"}},
		{"", []string{""}},
	}
	for _, tt := range tests {
		if got := TypeFamilies(tt.metric); !slices.Equal(got, tt.want) {
			t.Errorf("TypeFamilies(%q) = %q, want %q", tt.metric, got, tt.want)
		}
	}
}

// TestTypeFamilies_AreWhatTypeOfReads checks the two against each other: a
// declaration on any other family never changes TypeOf's answer.
func TestTypeFamilies_AreWhatTypeOfReads(t *testing.T) {
	for _, metric := range []string{"x_bucket", "x_gsum", "a_b_total", "x_created", "plain", "_total", "a__total"} {
		for _, typ := range []string{TypeCounter, TypeGauge, TypeHistogram, TypeGaugeHistogram, TypeSummary, TypeInfo, TypeStateSet} {
			for i := range len(metric) + 1 {
				family := metric[:i]
				got := TypeOf(map[string]string{family: typ}, metric)
				if got != "" && !slices.Contains(TypeFamilies(metric), family) {
					t.Errorf("TypeOf(%s=%s, %q) = %q, but TypeFamilies does not list %q", family, typ, metric, got, family)
				}
			}
		}
	}
}

func TestTypeFamilies_IsLinear(t *testing.T) {
	// A hostile name of a megabyte of underscores.
	name := strings.Repeat("_", 1<<20)
	done := make(chan []string, 1)

	go func() { done <- TypeFamilies(name) }()

	select {
	case got := <-done:
		if len(got) != 1 {
			t.Errorf("TypeFamilies = %d families, want only the name itself", len(got))
		}
	case <-time.After(time.Second):
		t.Fatal("TypeFamilies did not return within a second")
	}
}
