// Package config holds two reusable pieces of command-line configuration:
// flag defaults read from a YAML file, and an HTTP client that sends
// credentials to the configured server only.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"

	"github.com/spf13/pflag"
	"go.yaml.in/yaml/v3"
)

const maxConfigBytes = 1 << 20

// ApplyFile sets, from the YAML file at path, every flag that was not given
// on the command line. Keys are flag names.
//
// One file may serve several commands: a key in elsewhere, a flag another
// command takes, is skipped where flags lacks it. Any other key without a
// flag is an error, so a typo cannot switch a setting off unnoticed.
func ApplyFile(path string, flags *pflag.FlagSet, elsewhere ...string) error {
	if path == "" {
		return nil
	}
	data, err := readFile(path, maxConfigBytes)
	if err != nil {
		return UnreadableError{Err: err}
	}
	root, err := decodeMapping(data)
	if err != nil {
		return fmt.Errorf("config file %s: %w", path, err)
	}
	seen := make(map[string]bool, len(root.Content)/2)
	for i := 0; i+1 < len(root.Content); i += 2 {
		if err := applyKey(flags, root.Content[i], root.Content[i+1], seen, elsewhere); err != nil {
			return fmt.Errorf("config file %s: %w", path, err)
		}
	}
	return nil
}

// decodeMapping returns the single top-level mapping of data; input without
// any document yields an empty mapping. Decoding into a node has no struct to
// check field names against: applyKey rejects unknown keys instead.
func decodeMapping(data []byte) (*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return &yaml.Node{Kind: yaml.MappingNode}, nil
		}
		return nil, err
	}
	var next yaml.Node
	switch err := dec.Decode(&next); {
	case err == nil:
		return nil, errors.New("multiple YAML documents, want one")
	case !errors.Is(err, io.EOF):
		return nil, fmt.Errorf("after the first document: %w", err)
	}
	if len(doc.Content) != 1 {
		return nil, errors.New("malformed YAML document")
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("line %d: top level must be a mapping of flag names to values", root.Line)
	}
	return root, nil
}

func applyKey(flags *pflag.FlagSet, keyNode, valueNode *yaml.Node, seen map[string]bool, elsewhere []string) error {
	if keyNode.Kind != yaml.ScalarNode {
		return fmt.Errorf("line %d: key must be a flag name", keyNode.Line)
	}
	key := keyNode.Value
	switch key {
	case "config", "help", "version":
		return fmt.Errorf("line %d: key %q cannot be set from a config file", keyNode.Line, key)
	}
	if seen[key] {
		return fmt.Errorf("line %d: key %q appears more than once", keyNode.Line, key)
	}
	seen[key] = true
	flag := flags.Lookup(key)
	switch {
	case flag == nil && slices.Contains(elsewhere, key):
		return nil
	case flag == nil:
		return fmt.Errorf("line %d: unknown key %q", keyNode.Line, key)
	}
	values, err := nodeValues(valueNode)
	if err != nil {
		return fmt.Errorf("key %q: %w", key, err)
	}
	if flag.Changed {
		return nil
	}
	for _, v := range values {
		if err := flags.Set(key, v); err != nil {
			return fmt.Errorf("key %q: %w", key, withoutValue(err))
		}
	}
	return nil
}

// withoutValue strips pflag's wrapper, which quotes the rejected value: that
// value may be a credential.
func withoutValue(err error) error {
	var invalid *pflag.InvalidValueError
	if errors.As(err, &invalid) && invalid.Unwrap() != nil {
		return invalid.Unwrap()
	}
	return err
}

// nodeValues returns the text of a scalar, or of each scalar in a list; a
// list sets the flag once per element, which is how array flags accumulate.
func nodeValues(n *yaml.Node) ([]string, error) {
	switch n.Kind {
	case yaml.ScalarNode:
		s, err := scalarText(n)
		if err != nil {
			return nil, err
		}
		return []string{s}, nil
	case yaml.SequenceNode:
		// An empty list would set nothing and leave the flag's default in
		// place, the opposite of what it looks like.
		if len(n.Content) == 0 {
			return nil, fmt.Errorf("line %d: empty list; omit the key or list at least one value", n.Line)
		}
		out := make([]string, 0, len(n.Content))
		for _, item := range n.Content {
			if item.Kind != yaml.ScalarNode {
				return nil, fmt.Errorf("line %d: list items must be scalars", item.Line)
			}
			s, err := scalarText(item)
			if err != nil {
				return nil, err
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("line %d: value must be a scalar or a list of scalars", n.Line)
	}
}

// scalarText keeps numbers exactly as written, so that 1000000 is not
// reformatted as 1e+06, and normalises booleans to true/false.
func scalarText(n *yaml.Node) (string, error) {
	switch tag := n.ShortTag(); tag {
	case "!!str", "!!int", "!!float", "!!timestamp":
		return n.Value, nil
	case "!!bool":
		var b bool
		if err := n.Decode(&b); err != nil {
			return "", fmt.Errorf("line %d: %w", n.Line, err)
		}
		return strconv.FormatBool(b), nil
	case "!!null":
		return "", fmt.Errorf("line %d: value must not be null", n.Line)
	default:
		return "", fmt.Errorf("line %d: values of type %s are not supported", n.Line, tag)
	}
}

// UnreadableError is a config file that could not be read, or is larger
// than it may be, as opposed to one whose contents are wrong.
type UnreadableError struct{ Err error }

func (e UnreadableError) Error() string { return "config file: " + e.Err.Error() }
func (e UnreadableError) Unwrap() error { return e.Err }

// readFile reads at most limit bytes of the named file. Its errors never
// contain the content, which may be a credential.
func readFile(path string, limit int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, limit)
	}
	return data, nil
}
