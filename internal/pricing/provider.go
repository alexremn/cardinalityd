package pricing

import (
	"fmt"
	"math"
	"regexp"
	"strings"
)

const (
	modelPerUnit  = "per-unit"
	modelResource = "resource"
	bytesPerGiB   = 1 << 30
	secondsPerDay = 86400
	// maxUSDPerUnit keeps units × cost finite for every uint64 unit count.
	maxUSDPerUnit = math.MaxFloat64 / (1 << 64)
)

var providerName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

type providerDoc struct {
	Model                 string  `yaml:"model"`
	Unit                  string  `yaml:"unit"`
	Source                string  `yaml:"source"`
	Note                  string  `yaml:"note"`
	USDPerUnitMonth       float64 `yaml:"usd_per_unit_month"`
	MemoryBytesPerUnit    float64 `yaml:"memory_bytes_per_unit"`
	USDPerGiBMemoryMonth  float64 `yaml:"usd_per_gib_memory_month"`
	DiskBytesPerSample    float64 `yaml:"disk_bytes_per_sample"`
	SampleIntervalSeconds float64 `yaml:"sample_interval_seconds"`
	RetentionDays         float64 `yaml:"retention_days"`
	USDPerGiBDiskMonth    float64 `yaml:"usd_per_gib_disk_month"`
	Replicas              float64 `yaml:"replicas"`
}

// field is one numeric setting and the model it belongs to.
type field struct {
	name  string
	value float64
	model string
}

func (p *providerDoc) fields() []field {
	return []field{
		{"usd_per_unit_month", p.USDPerUnitMonth, modelPerUnit},
		{"memory_bytes_per_unit", p.MemoryBytesPerUnit, modelResource},
		{"usd_per_gib_memory_month", p.USDPerGiBMemoryMonth, modelResource},
		{"disk_bytes_per_sample", p.DiskBytesPerSample, modelResource},
		{"sample_interval_seconds", p.SampleIntervalSeconds, modelResource},
		{"retention_days", p.RetentionDays, modelResource},
		{"usd_per_gib_disk_month", p.USDPerGiBDiskMonth, modelResource},
		{"replicas", p.Replicas, modelResource},
	}
}

func newRate(name string, p *providerDoc) (rate, error) {
	if !providerName.MatchString(name) {
		return rate{}, fmt.Errorf("provider %q: name must match %s", name, providerName)
	}
	if p.Model != modelPerUnit && p.Model != modelResource {
		return rate{}, fmt.Errorf("provider %q: model %q is not %q or %q", name, p.Model, modelPerUnit, modelResource)
	}
	if strings.TrimSpace(p.Unit) == "" {
		return rate{}, fmt.Errorf("provider %q: unit must not be empty", name)
	}
	if err := checkFields(p); err != nil {
		return rate{}, fmt.Errorf("provider %q: %w", name, err)
	}
	usd := p.USDPerUnitMonth
	if p.Model == modelResource {
		usd = resourceUSDPerUnit(p)
	}
	// The negated comparison also rejects NaN, which Inf × 0 produces.
	if !(usd <= maxUSDPerUnit) {
		return rate{}, fmt.Errorf("provider %q: the %s settings give a cost per unit out of range", name, p.Model)
	}
	// A price left out reads as zero and would report every cost as $0.00.
	if usd == 0 {
		return rate{}, fmt.Errorf("provider %q: the %s settings give a cost per unit of zero; set its prices", name, p.Model)
	}
	return rate{name: name, unit: p.Unit, usdPerUnit: usd}, nil
}

func checkFields(p *providerDoc) error {
	for _, f := range p.fields() {
		if math.IsNaN(f.value) || math.IsInf(f.value, 0) || f.value < 0 {
			return fmt.Errorf("%s must be a finite number >= 0", f.name)
		}
		if f.model != p.Model && f.value != 0 {
			return fmt.Errorf("%s does not apply to model %q", f.name, p.Model)
		}
	}
	if p.Model != modelResource {
		return nil
	}
	for _, f := range []field{
		{name: "sample_interval_seconds", value: p.SampleIntervalSeconds},
		{name: "retention_days", value: p.RetentionDays},
		{name: "replicas", value: p.Replicas},
	} {
		if f.value <= 0 {
			return fmt.Errorf("%s must be > 0", f.name)
		}
	}
	return nil
}

// resourceUSDPerUnit prices the memory and the retained samples of one unit,
// for every replica.
func resourceUSDPerUnit(p *providerDoc) float64 {
	samples := p.RetentionDays * secondsPerDay / p.SampleIntervalSeconds
	memory := p.MemoryBytesPerUnit / bytesPerGiB * p.USDPerGiBMemoryMonth
	disk := samples * p.DiskBytesPerSample / bytesPerGiB * p.USDPerGiBDiskMonth
	return p.Replicas * (memory + disk)
}
