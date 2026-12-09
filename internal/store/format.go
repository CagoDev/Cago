package store

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/parser"
)

// formatVersion is the format version of the configuration files
// (config.yaml, vm.yaml and hooks.yaml) that this build reads and writes.
// Every configuration file carries it in its version field (architecture
// §4.8.2). state.json has a version of its own, stateVersion.
const formatVersion = 1

// ErrUnsupportedVersion is returned (wrapped) when a file has a format
// version newer than this build of Cago supports.
var ErrUnsupportedVersion = errors.New("unsupported file format version")

// readVersion checks that data is a plain YAML document (see checkPlainYAML)
// and returns its version field.
//
// Decoding a file is done in two steps: readVersion first, then decodeStrict
// into the structure of that version. A future format version decodes older
// files with their own structure and converts the result.
func readVersion(data []byte) (int, error) {
	if err := checkPlainYAML(data); err != nil {
		return 0, err
	}
	var header struct {
		Version *int `yaml:"version"`
	}
	if err := yaml.UnmarshalWithOptions(data, &header, decimalInts()); err != nil {
		return 0, err
	}
	return checkVersion(header.Version, formatVersion)
}

// checkPlainYAML rejects YAML features that configuration files have no use
// for and that would make a file mean something other than it appears to:
// more than one document, anchors and aliases, merge keys (<<) and explicit
// tags.
func checkPlainYAML(data []byte) error {
	f, err := parser.ParseBytes(data, 0)
	if err != nil {
		return err
	}
	if len(f.Docs) > 1 {
		return errors.New("more than one YAML document")
	}
	var found error
	for _, doc := range f.Docs {
		ast.Walk(visitorFunc(func(n ast.Node) bool {
			switch n.(type) {
			case *ast.AnchorNode, *ast.AliasNode:
				found = fmt.Errorf("line %d: YAML anchors and aliases are not supported", n.GetToken().Position.Line)
			case *ast.MergeKeyNode:
				found = fmt.Errorf("line %d: YAML merge keys are not supported", n.GetToken().Position.Line)
			case *ast.TagNode:
				found = fmt.Errorf("line %d: YAML tags are not supported", n.GetToken().Position.Line)
			}
			return found == nil
		}), doc)
	}
	return found
}

// visitorFunc adapts a function to ast.Visitor. The function reports whether
// to continue the walk.
type visitorFunc func(ast.Node) bool

// Visit implements ast.Visitor.
func (f visitorFunc) Visit(n ast.Node) ast.Visitor {
	if n == nil || !f(n) {
		return nil
	}
	return f
}

// decimalInts makes integer fields accept only a plain decimal integer
// ("2"), not the other forms YAML allows for an integer or converts to one
// ("2.0", "0x2", "0o2", the string "2").
func decimalInts() yaml.DecodeOption {
	return yaml.CustomUnmarshaler(func(v *int, b []byte) error {
		s := strings.TrimSpace(string(b))
		digits := strings.TrimPrefix(s, "-")
		if digits == "" || strings.Trim(digits, "0123456789") != "" || len(digits) > 1 && digits[0] == '0' {
			return fmt.Errorf("invalid integer %q: want a decimal number", s)
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			return fmt.Errorf("invalid integer %q: %w", s, err)
		}
		*v = n
		return nil
	})
}

// checkVersion checks a decoded version field, nil if it was absent, of a
// file whose newest format version is current, and returns its value.
func checkVersion(version *int, current int) (int, error) {
	if version == nil {
		return 0, errors.New("missing version field")
	}
	v := *version
	if v > current {
		return 0, fmt.Errorf("%w %d: this version of Cago supports version %d; upgrade Cago",
			ErrUnsupportedVersion, v, current)
	}
	if v < 1 {
		return 0, fmt.Errorf("invalid version %d", v)
	}
	return v, nil
}

// decodeStrict decodes the YAML document data, already checked by
// readVersion, into v. Unknown keys are an error so that misspelt settings
// are not silently ignored.
func decodeStrict(data []byte, v any) error {
	return yaml.UnmarshalWithOptions(data, v, yaml.Strict(), decimalInts())
}
