package budget

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/alexremn/cardinalityd/internal/output"
)

// Levels of a rule: deny fails the check, warn reports and passes, allow
// switches the rule off.
const (
	Deny  = "deny"
	Warn  = "warn"
	Allow = "allow"
)

// The scalar types below accept a value only in the one way it is written
// in the documentation. The YAML library alone is lenient in ways that would
// switch rules off: it truncates 1.5 into an integer, reads 010 as octal,
// turns -1 into a huge or zero unsigned value depending on the CPU, and
// decodes a null as if the key were absent.
var (
	countText  = regexp.MustCompile(`^(0|[1-9]\d*)$`)
	amountText = regexp.MustCompile(`^\d+(\.\d+)?$`)
	dateText   = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

const (
	tagInt       = "!!int"
	tagFloat     = "!!float"
	tagStr       = "!!str"
	tagBool      = "!!bool"
	tagTimestamp = "!!timestamp"
)

// count is a whole number written with base-10 digits only.
type count struct {
	value uint64
	set   bool
}

func (c *count) UnmarshalYAML(n *yaml.Node) error {
	// The library resolves a number beyond the uint64 range as a float.
	v, err := strconv.ParseUint(n.Value, 10, 64)
	if !plain(n, tagInt) || !countText.MatchString(n.Value) || err != nil {
		return scalarError(n, "a whole number written with digits only, such as 10000")
	}
	*c = count{value: v, set: true}
	return nil
}

// amount is a finite non-negative number written with digits and at most
// one decimal point.
type amount struct {
	value float64
	set   bool
}

func (a *amount) UnmarshalYAML(n *yaml.Node) error {
	// The library resolves a number too large for a float as text.
	v, err := strconv.ParseFloat(n.Value, 64)
	if !plain(n, tagInt, tagFloat) || !amountText.MatchString(n.Value) || err != nil || math.IsInf(v, 0) {
		return scalarError(n, "a number written as digits, or as digits, a point and more digits, such as 500 or 0.5")
	}
	*a = amount{value: v, set: true}
	return nil
}

// mode is the level of a configurable rule; empty when the key is absent.
type mode string

func (m *mode) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.ScalarNode || n.ShortTag() != tagStr || !slices.Contains([]string{Deny, Warn, Allow}, n.Value) {
		return scalarError(n, "deny, warn or allow")
	}
	*m = mode(n.Value)
	return nil
}

// date is a calendar day, decoded as text so that the YAML library cannot
// read a time of day into it.
type date struct {
	text string
	// end is the first instant after the day, in UTC.
	end time.Time
	set bool
}

func (d *date) UnmarshalYAML(n *yaml.Node) error {
	const want = "a date written as YYYY-MM-DD"
	if n.Kind != yaml.ScalarNode || !slices.Contains([]string{tagStr, tagTimestamp}, n.ShortTag()) || !dateText.MatchString(n.Value) {
		return scalarError(n, want)
	}
	day, err := time.Parse(time.DateOnly, n.Value)
	if err != nil {
		return scalarError(n, want+" of a day that exists")
	}
	*d = date{text: n.Value, end: day.AddDate(0, 0, 1), set: true}
	return nil
}

// flag is true or false, written plainly.
type flag struct {
	value bool
	set   bool
}

func (f *flag) UnmarshalYAML(n *yaml.Node) error {
	v, err := strconv.ParseBool(n.Value)
	if !plain(n, tagBool) || err != nil {
		return scalarError(n, "true or false")
	}
	*f = flag{value: v, set: true}
	return nil
}

// labelCaps is the max_values of a rule. It checks for repeated labels
// itself: the library's own check compares every key with every other.
type labelCaps map[string]count

func (c *labelCaps) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return scalarError(n, "a mapping of label names to caps")
	}
	caps := make(labelCaps, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		key := n.Content[i]
		if _, dup := caps[key.Value]; dup {
			return fmt.Errorf("line %d: label %s is listed twice", key.Line, output.Quote(key.Value))
		}
		var limit count
		if err := limit.UnmarshalYAML(n.Content[i+1]); err != nil {
			return err
		}
		caps[key.Value] = limit
	}
	*c = caps
	return nil
}

// plain reports a scalar written without quotes or tag that the YAML library
// resolves to one of tags.
func plain(n *yaml.Node, tags ...string) bool {
	return n.Kind == yaml.ScalarNode && n.Style == 0 && slices.Contains(tags, n.ShortTag())
}

func scalarError(n *yaml.Node, want string) error {
	return fmt.Errorf("line %d: %s is not %s", n.Line, describe(n), want)
}

// describe names a node for an error message.
func describe(n *yaml.Node) string {
	switch {
	case n.Kind == yaml.MappingNode:
		return "a mapping"
	case n.Kind == yaml.SequenceNode:
		return "a sequence"
	case n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) != 0:
		return "the quoted text " + output.Quote(n.Value)
	}
	return output.Quote(n.Value)
}
