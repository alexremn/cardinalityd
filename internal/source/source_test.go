package source

import "testing"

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
