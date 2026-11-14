// Package pricing estimates the monthly cost of a number of billable units
// from a versioned price data file. Prices live in data files, never in code.
package pricing

import (
	"bytes"
	_ "embed" // the default price data ships inside the binary
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// SupportedVersion is the data file version this build understands.
const SupportedVersion = 1

const (
	maxFileBytes = 1 << 20
	currencyUSD  = "USD"
)

//go:embed data/prices.yaml
var defaultData string

// Provider estimates cost for one vendor or deployment model.
type Provider interface {
	// Name is the provider's key in the data file.
	Name() string
	// Unit names what is billed, e.g. "host".
	Unit() string
	// MonthlyUSD estimates the monthly cost of the given number of units.
	MonthlyUSD(units uint64) float64
}

// Catalog is the validated content of one price data file.
type Catalog struct {
	version   int
	updated   string
	currency  string
	names     []string
	providers map[string]rate
}

// rate implements Provider for both models: each model's formula is linear
// in the unit count, so Load reduces it to a cost per unit.
type rate struct {
	name       string
	unit       string
	usdPerUnit float64
}

func (r rate) Name() string { return r.name }

func (r rate) Unit() string { return r.unit }

func (r rate) MonthlyUSD(units uint64) float64 { return float64(units) * r.usdPerUnit }

type fileDoc struct {
	Version   int                    `yaml:"version"`
	Updated   string                 `yaml:"updated"`
	Currency  string                 `yaml:"currency"`
	Providers map[string]providerDoc `yaml:"providers"`
}

// Default returns the catalog embedded in the binary.
func Default() (*Catalog, error) {
	return Load(strings.NewReader(defaultData))
}

// Load reads and validates a price data file of at most 1 MiB.
func Load(r io.Reader) (*Catalog, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read price data: %w", err)
	}
	if len(data) > maxFileBytes {
		return nil, fmt.Errorf("price data exceeds %d bytes", maxFileBytes)
	}
	if err := checkVersion(data); err != nil {
		return nil, err
	}
	var doc fileDoc
	if err := decodeStrict(data, &doc); err != nil {
		return nil, fmt.Errorf("price data: %w", err)
	}
	return newCatalog(&doc)
}

// checkVersion runs before the strict decode so that a file written for a
// newer build reports its version instead of the fields this build lacks.
func checkVersion(data []byte) error {
	var head struct {
		Version int `yaml:"version"`
	}
	if err := yaml.Unmarshal(data, &head); err != nil {
		return fmt.Errorf("price data: %w", err)
	}
	if head.Version != SupportedVersion {
		return fmt.Errorf("price data version %d is not supported: this build supports version %d", head.Version, SupportedVersion)
	}
	return nil
}

func decodeStrict(data []byte, v any) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(v); err != nil {
		return err
	}
	var next yaml.Node
	switch err := dec.Decode(&next); {
	case err == nil:
		return errors.New("multiple YAML documents, want one")
	case !errors.Is(err, io.EOF):
		return fmt.Errorf("after the first document: %w", err)
	}
	return nil
}

func newCatalog(doc *fileDoc) (*Catalog, error) {
	if doc.Currency != currencyUSD {
		return nil, fmt.Errorf("price data: currency %q is not supported, want %q", doc.Currency, currencyUSD)
	}
	if _, err := time.Parse(time.DateOnly, doc.Updated); err != nil {
		return nil, fmt.Errorf("price data: updated %q is not a YYYY-MM-DD date: %w", doc.Updated, err)
	}
	if len(doc.Providers) == 0 {
		return nil, errors.New("price data defines no providers")
	}
	names := slices.Sorted(maps.Keys(doc.Providers))
	providers := make(map[string]rate, len(names))
	for _, name := range names {
		p := doc.Providers[name]
		r, err := newRate(name, &p)
		if err != nil {
			return nil, fmt.Errorf("price data: %w", err)
		}
		providers[name] = r
	}
	return &Catalog{
		version:   doc.Version,
		updated:   doc.Updated,
		currency:  doc.Currency,
		names:     names,
		providers: providers,
	}, nil
}

// Provider returns the named provider.
func (c *Catalog) Provider(name string) (Provider, error) {
	p, ok := c.providers[name]
	if !ok {
		return nil, fmt.Errorf("unknown pricing provider %q (available: %s)", name, strings.Join(c.names, ", "))
	}
	return p, nil
}

// Names returns the provider names in ascending order.
func (c *Catalog) Names() []string { return slices.Clone(c.names) }

// Version returns the data file version.
func (c *Catalog) Version() int { return c.version }

// Updated returns the date the prices were last checked, as YYYY-MM-DD.
func (c *Catalog) Updated() string { return c.updated }

// Currency returns the currency all prices are in.
func (c *Catalog) Currency() string { return c.currency }
