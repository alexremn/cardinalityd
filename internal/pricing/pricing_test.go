package pricing

import (
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
)

const tolerance = 1e-9

// validFile has one provider per model; validation tests mutate it.
const validFile = `version: 1
updated: "2026-01-02"
currency: USD
providers:
  flat:
    model: per-unit
    unit: widget
    usd_per_unit_month: 0.5
  sized:
    model: resource
    unit: widget
    memory_bytes_per_unit: 1024
    usd_per_gib_memory_month: 2
    disk_bytes_per_sample: 2
    sample_interval_seconds: 60
    retention_days: 30
    usd_per_gib_disk_month: 0.1
    replicas: 3
`

func mustProvider(t *testing.T, c *Catalog, name string) Provider {
	t.Helper()
	p, err := c.Provider(name)
	if err != nil {
		t.Fatalf("Provider(%q) error = %v", name, err)
	}
	return p
}

func TestDefault_LoadsEmbeddedFile(t *testing.T) {
	// Act
	c, err := Default()

	// Assert
	if err != nil {
		t.Fatalf("Default() error = %v", err)
	}
	if got, want := c.Names(), []string{"datadog", "grafana-cloud", "selfhosted"}; !slices.Equal(got, want) {
		t.Errorf("Names() = %v, want %v", got, want)
	}
	if c.Version() != SupportedVersion {
		t.Errorf("Version() = %d, want %d", c.Version(), SupportedVersion)
	}
	if c.Updated() != "2026-11-14" {
		t.Errorf("Updated() = %q, want 2026-11-14", c.Updated())
	}
	if c.Currency() != "USD" {
		t.Errorf("Currency() = %q, want USD", c.Currency())
	}
	for _, name := range c.Names() {
		p := mustProvider(t, c, name)
		if p.Name() != name || p.Unit() == "" {
			t.Errorf("provider %q: Name() = %q, Unit() = %q", name, p.Name(), p.Unit())
		}
	}
}

func TestDefault_MonthlyUSDMatchesHandComputedValues(t *testing.T) {
	// Arrange: the selfhosted value straight from the formula and the data
	// file's constants, and the same value worked out by hand.
	const units = 1_000_000
	const gib = 1 << 30
	samples := 15.0 * 86400 / 30
	fromFormula := 2 * (4096.0/gib*7.50 + samples*1.5/gib*0.08) * units
	c, err := Default()
	if err != nil {
		t.Fatalf("Default() error = %v", err)
	}
	tests := []struct {
		name     string
		provider string
		want     float64
	}{
		{"datadog list price", "datadog", 50_000.00},
		{"grafana-cloud list price", "grafana-cloud", 6_500.00},
		{"selfhosted from formula", "selfhosted", fromFormula},
		{"selfhosted pinned literal", "selfhosted", 66.87641143798828125},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := mustProvider(t, c, tt.provider).MonthlyUSD(units)

			// Assert
			if math.Abs(got-tt.want) > tolerance {
				t.Errorf("MonthlyUSD(%d) = %.12f, want %.12f", units, got, tt.want)
			}
		})
	}
}

func TestMonthlyUSD_ZeroUnitsCostNothingAndHugeCountsStayFinite(t *testing.T) {
	c, err := Default()
	if err != nil {
		t.Fatalf("Default() error = %v", err)
	}
	for _, name := range c.Names() {
		p := mustProvider(t, c, name)
		if got := p.MonthlyUSD(0); got != 0 {
			t.Errorf("%s: MonthlyUSD(0) = %v, want 0", name, got)
		}
		if got := p.MonthlyUSD(math.MaxUint64); math.IsInf(got, 0) || math.IsNaN(got) || got < 0 {
			t.Errorf("%s: MonthlyUSD(MaxUint64) = %v, want finite and >= 0", name, got)
		}
	}
}

func TestLoad_CustomFileUsesBothModels(t *testing.T) {
	// Arrange
	const gib = 1 << 30
	samples := 30.0 * 86400 / 60
	sizedPerUnit := 3 * (1024.0/gib*2 + samples*2/gib*0.1)

	// Act
	c, err := Load(strings.NewReader(validFile))

	// Assert
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	flat := mustProvider(t, c, "flat")
	if got := flat.MonthlyUSD(10); math.Abs(got-5) > tolerance {
		t.Errorf("flat.MonthlyUSD(10) = %v, want 5", got)
	}
	if flat.Unit() != "widget" || flat.Name() != "flat" {
		t.Errorf("flat: Name() = %q, Unit() = %q", flat.Name(), flat.Unit())
	}
	if got := mustProvider(t, c, "sized").MonthlyUSD(1000); math.Abs(got-1000*sizedPerUnit) > tolerance {
		t.Errorf("sized.MonthlyUSD(1000) = %v, want %v", got, 1000*sizedPerUnit)
	}
	if c.Updated() != "2026-01-02" {
		t.Errorf("Updated() = %q", c.Updated())
	}
}

func TestLoad_AcceptsUnquotedDate(t *testing.T) {
	src := strings.Replace(validFile, `updated: "2026-01-02"`, "updated: 2026-01-02", 1)

	c, err := Load(strings.NewReader(src))

	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if c.Updated() != "2026-01-02" {
		t.Errorf("Updated() = %q, want 2026-01-02", c.Updated())
	}
}

func TestLoad_RejectsInvalidFiles(t *testing.T) {
	type edit struct{ old, new string }
	tests := []struct {
		name  string
		src   string
		edits []edit
		want  []string
	}{
		{name: "future version", edits: []edit{{"version: 1", "version: 2\nextra_field: 1"}}, want: []string{"version 2", "supports version 1"}},
		{name: "missing version", edits: []edit{{"version: 1\n", ""}}, want: []string{"version 0", "supports version 1"}},
		{name: "version not a number", edits: []edit{{"version: 1", "version: one"}}, want: []string{"line 1", "`one`"}},
		{name: "fractional version", edits: []edit{{"version: 1", "version: 1.9"}}, want: []string{"`1.9` is not an integer"}},
		{name: "other currency", edits: []edit{{"currency: USD", "currency: EUR"}}, want: []string{"currency", `"EUR"`}},
		{name: "missing currency", edits: []edit{{"currency: USD\n", ""}}, want: []string{"currency"}},
		{name: "bad date", edits: []edit{{`"2026-01-02"`, `"02.01.2026"`}}, want: []string{"updated", `"02.01.2026"`}},
		{name: "impossible date", edits: []edit{{`"2026-01-02"`, `"2026-02-30"`}}, want: []string{"updated"}},
		{name: "missing date", edits: []edit{{"updated: \"2026-01-02\"\n", ""}}, want: []string{"updated"}},
		{name: "no providers", src: "version: 1\nupdated: \"2026-01-02\"\ncurrency: USD\nproviders: {}\n", want: []string{"no providers"}},
		{name: "upper-case name", edits: []edit{{"  flat:", "  Flat:"}}, want: []string{`"Flat"`, "name"}},
		{name: "name starting with dash", edits: []edit{{"  flat:", "  -flat:"}}, want: []string{`"-flat"`, "name"}},
		{name: "unknown model", edits: []edit{{"model: per-unit", "model: tiered"}}, want: []string{`"flat"`, "model", `"tiered"`}},
		{name: "empty unit", edits: []edit{{"unit: widget", `unit: ""`}}, want: []string{`"flat"`, "unit"}},
		{name: "zero price", edits: []edit{{"usd_per_unit_month: 0.5", "usd_per_unit_month: 0"}}, want: []string{`"flat"`, "zero"}},
		{name: "price left out", edits: []edit{{"usd_per_unit_month: 0.5", "# usd_per_unit_month: 0.5"}}, want: []string{`"flat"`, "zero"}},
		{name: "resource prices left out", edits: []edit{{"usd_per_gib_memory_month", "# usd_per_gib_memory_month"}, {"usd_per_gib_disk_month", "# usd_per_gib_disk_month"}}, want: []string{`"sized"`, "zero"}},
		{name: "negative price", edits: []edit{{"usd_per_unit_month: 0.5", "usd_per_unit_month: -0.5"}}, want: []string{`"flat"`, "usd_per_unit_month"}},
		{name: "NaN price", edits: []edit{{"usd_per_unit_month: 0.5", "usd_per_unit_month: .nan"}}, want: []string{`"flat"`, "usd_per_unit_month", "finite"}},
		{name: "infinite price", edits: []edit{{"usd_per_unit_month: 0.5", "usd_per_unit_month: .inf"}}, want: []string{`"flat"`, "usd_per_unit_month", "finite"}},
		{name: "negative memory", edits: []edit{{"memory_bytes_per_unit: 1024", "memory_bytes_per_unit: -1"}}, want: []string{`"sized"`, "memory_bytes_per_unit"}},
		{name: "zero interval", edits: []edit{{"sample_interval_seconds: 60", "sample_interval_seconds: 0"}}, want: []string{`"sized"`, "sample_interval_seconds", "> 0"}},
		{name: "zero retention", edits: []edit{{"retention_days: 30", "retention_days: 0"}}, want: []string{`"sized"`, "retention_days", "> 0"}},
		{name: "missing replicas", edits: []edit{{"    replicas: 3\n", ""}}, want: []string{`"sized"`, "replicas", "> 0"}},
		{name: "resource field on per-unit", edits: []edit{{"usd_per_unit_month: 0.5", "usd_per_unit_month: 0.5\n    replicas: 2"}}, want: []string{`"flat"`, "replicas", `"per-unit"`}},
		{name: "per-unit field on resource", edits: []edit{{"replicas: 3", "replicas: 3\n    usd_per_unit_month: 1"}}, want: []string{`"sized"`, "usd_per_unit_month", `"resource"`}},
		{name: "unknown provider key", edits: []edit{{"replicas: 3", "replicas: 3\n    discount: 0.1"}}, want: []string{"discount"}},
		{name: "unknown top-level key", edits: []edit{{"currency: USD", "currency: USD\nowner: me"}}, want: []string{"owner"}},
		{name: "multiple documents", src: validFile + "---\n" + validFile, want: []string{"multiple"}},
		{name: "malformed second document", src: validFile + "---\nversion: [\n", want: []string{"after the first document"}},
		{name: "per-unit cost out of range", edits: []edit{{"usd_per_unit_month: 0.5", "usd_per_unit_month: 1e300"}}, want: []string{`"flat"`, "range"}},
		{name: "resource cost overflows", edits: []edit{{"retention_days: 30", "retention_days: 1e308"}, {"sample_interval_seconds: 60", "sample_interval_seconds: 1e-308"}}, want: []string{`"sized"`, "range"}},
		{name: "resource cost NaN", edits: []edit{{"retention_days: 30", "retention_days: 1e308"}, {"sample_interval_seconds: 60", "sample_interval_seconds: 1e-308"}, {"disk_bytes_per_sample: 2", "disk_bytes_per_sample: 0"}}, want: []string{`"sized"`, "range"}},
		{name: "top level is a list", src: "- a\n- b\n", want: []string{"price data"}},
		{name: "empty input", src: "", want: []string{"version 0"}},
		{name: "syntax error", src: "version: [\n", want: []string{"price data"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			src := tt.src
			if src == "" && tt.edits != nil {
				src = validFile
			}
			for _, e := range tt.edits {
				if !strings.Contains(src, e.old) {
					t.Fatalf("test edit %q does not apply", e.old)
				}
				src = strings.Replace(src, e.old, e.new, 1)
			}

			// Act
			c, err := Load(strings.NewReader(src))

			// Assert
			if err == nil {
				t.Fatalf("Load() = %v, want error containing %q", c, tt.want)
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not contain %q", err, w)
				}
			}
		})
	}
}

func TestLoad_SizeLimit(t *testing.T) {
	pad := func(total int) string {
		return validFile + "#" + strings.Repeat("x", total-len(validFile)-2) + "\n"
	}
	t.Run("exactly 1 MiB loads", func(t *testing.T) {
		src := pad(maxFileBytes)
		if len(src) != maxFileBytes {
			t.Fatalf("test input has %d bytes", len(src))
		}
		if _, err := Load(strings.NewReader(src)); err != nil {
			t.Errorf("Load() error = %v", err)
		}
	})
	t.Run("one byte more is rejected", func(t *testing.T) {
		_, err := Load(strings.NewReader(pad(maxFileBytes + 1)))
		if err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Errorf("Load() error = %v, want size error", err)
		}
	})
}

type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

func TestLoad_WrapsReadError(t *testing.T) {
	boom := errors.New("boom")

	_, err := Load(failingReader{boom})

	if !errors.Is(err, boom) {
		t.Errorf("Load() error = %v, want it to wrap %v", err, boom)
	}
}

func TestProvider_UnknownNameListsAvailable(t *testing.T) {
	c, err := Default()
	if err != nil {
		t.Fatalf("Default() error = %v", err)
	}

	p, err := c.Provider("acme")

	if err == nil {
		t.Fatalf("Provider() = %v, want error", p)
	}
	for _, w := range []string{`"acme"`, "datadog, grafana-cloud, selfhosted"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error %q does not contain %q", err, w)
		}
	}
}

func TestNames_ReturnsCopy(t *testing.T) {
	c, err := Default()
	if err != nil {
		t.Fatalf("Default() error = %v", err)
	}

	c.Names()[0] = "mutated"

	if got := c.Names()[0]; got != "datadog" {
		t.Errorf("Names()[0] = %q after mutating a returned slice", got)
	}
}

func FuzzLoad(f *testing.F) {
	f.Add(defaultData)
	f.Add(validFile)
	f.Add("")
	f.Add("version: 1\nupdated: \"2026-01-02\"\ncurrency: USD\nproviders: {a: {model: resource, unit: u, replicas: 1e300, retention_days: 1, sample_interval_seconds: 1e-300, memory_bytes_per_unit: 1, usd_per_gib_memory_month: 1}}\n")
	f.Fuzz(func(t *testing.T, src string) {
		c, err := Load(strings.NewReader(src))
		if err != nil {
			return
		}
		for _, name := range c.Names() {
			p := mustProvider(t, c, name)
			if got := p.MonthlyUSD(0); got != 0 {
				t.Errorf("%s: MonthlyUSD(0) = %v", name, got)
			}
			for _, units := range []uint64{1, 1e12, math.MaxUint64} {
				if got := p.MonthlyUSD(units); math.IsNaN(got) || math.IsInf(got, 0) || got < 0 {
					t.Errorf("%s: MonthlyUSD(%d) = %v, want finite and >= 0", name, units, got)
				}
			}
		}
	})
}
