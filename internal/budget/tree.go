package budget

import (
	"errors"
	"fmt"
	"regexp"

	"go.yaml.in/yaml/v3"

	"github.com/alexremn/cardinalityd/internal/output"
)

const (
	// The library's duplicate-key check compares every key of a mapping
	// with every other, and the budget file is editable in a pull request,
	// so the size of a mapping is bounded before the file is decoded. A
	// mapping of labels (max_values) is checked by labelCaps instead; every
	// other mapping has at most maxFieldKeys known keys, so more is a mistake.
	maxMappingKeys   = 1_000
	maxFieldKeys     = 8
	maxSequenceItems = 20_000

	supportedVersion = "1"
)

// identifier is a key written as .key in a path; any other is written ["key"].
var identifier = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

// checkTree checks the parsed file before it is decoded: one mapping at the
// top, a supported version, and then nowhere a null, an alias, a merge key,
// an explicit tag, or a mapping or sequence too large to decode quickly.
func checkTree(data []byte) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return err
	}
	if len(doc.Content) == 0 {
		return errors.New("the budget file is empty: it needs at least version: 1")
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: the budget file must be a mapping of keys such as version and metrics, not %s", root.Line, describe(root))
	}
	if err := checkVersion(root); err != nil {
		return err
	}
	return checkNode(root, "", false)
}

// checkVersion runs before every other check so that a file written for a
// later version reports its version rather than what this version lacks. A
// null version is left to checkNode, which names it.
func checkVersion(root *yaml.Node) error {
	for i := 0; i < len(root.Content); i += 2 {
		if root.Content[i].Value != "version" {
			continue
		}
		v := root.Content[i+1]
		if v.Kind == yaml.ScalarNode && v.ShortTag() != "!!null" && v.Value != supportedVersion {
			return fmt.Errorf("version %s is not supported: this cardinalityd reads version %s", output.Short(v.Value), supportedVersion)
		}
		return nil
	}
	return fmt.Errorf("version is required: this cardinalityd reads version %s", supportedVersion)
}

// checkNode recurses at most as deep as the YAML parser's own depth limit.
// labelKeys marks a mapping keyed by label names (max_values), whose keys
// are written as ["key"] in a path.
func checkNode(n *yaml.Node, path string, labelKeys bool) error {
	switch {
	case n.Kind == yaml.AliasNode:
		return nodeError(n, path, "YAML aliases are not supported")
	case n.Style&yaml.TaggedStyle != 0:
		return nodeError(n, path, "explicit YAML tags are not supported")
	case n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null":
		return nodeError(n, path, "a value is missing: an empty value, ~ and null are not allowed; write [] or {} for an empty list or mapping")
	case n.Kind == yaml.MappingNode && len(n.Content)/2 > maxMappingKeys:
		return limitErr{nodeError(n, path, fmt.Sprintf("%s keys exceed the limit of %s",
			output.Count(uint64(len(n.Content)/2)), output.Count(maxMappingKeys))).Error()}
	case n.Kind == yaml.MappingNode && !labelKeys && len(n.Content)/2 > maxFieldKeys:
		return nodeError(n, path, fmt.Sprintf("%d keys exceed the limit of %d that any part of the budget file has: "+
			"look for unknown or repeated keys", len(n.Content)/2, maxFieldKeys))
	case n.Kind == yaml.SequenceNode && len(n.Content) > maxSequenceItems:
		return limitErr{nodeError(n, path, fmt.Sprintf("%s items exceed the limit of %s",
			output.Count(uint64(len(n.Content))), output.Count(maxSequenceItems))).Error()}
	case n.Kind == yaml.SequenceNode:
		for i, item := range n.Content {
			if err := checkNode(item, fmt.Sprintf("%s[%d]", path, i), false); err != nil {
				return err
			}
		}
	case n.Kind == yaml.MappingNode:
		return checkMapping(n, path, labelKeys)
	}
	return nil
}

func checkMapping(n *yaml.Node, path string, labelKeys bool) error {
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		switch {
		case key.Kind == yaml.ScalarNode && key.ShortTag() == "!!merge":
			return nodeError(key, path, "merge keys (<<) are not supported")
		case key.Kind != yaml.ScalarNode || key.ShortTag() == "!!null":
			return nodeError(key, path, "a key must be a name, not "+describe(key)+", an empty key, ~ or null")
		}
		if err := checkNode(key, path, false); err != nil {
			return err
		}
		if err := checkNode(value, child(path, key.Value, labelKeys), key.Value == "max_values"); err != nil {
			return err
		}
	}
	return nil
}

func child(path, key string, bracket bool) string {
	switch {
	case bracket || !identifier.MatchString(key):
		return path + "[" + output.Quote(key) + "]"
	case path == "":
		return key
	}
	return path + "." + key
}

func nodeError(n *yaml.Node, path, msg string) error {
	if path == "" {
		return fmt.Errorf("line %d: %s", n.Line, msg)
	}
	return fmt.Errorf("%s (line %d): %s", path, n.Line, msg)
}
