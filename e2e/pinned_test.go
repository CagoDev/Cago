//go:build e2e && windows

package e2e

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/CagoDev/cago/internal/image"
)

// The pinned values below duplicate those of cmd/cago/pinned.go, which
// cannot be imported (package main). checkPinned, run by
// TestPinnedValuesMatchCmdCago and before the environment is prepared,
// checks that both stay identical.

// baseImage is the pinned base image (cmd/cago/pinned.go, baseImage).
var baseImage = image.Source{
	URL:    "https://cloud.debian.org/images/cloud/trixie/20261130-2678/debian-13-genericcloud-amd64-20261130-2678.qcow2",
	SHA512: "f5bb8e84eb2b99de53f38b2cfaad68364bdcebace3007235c367678f03b628d18b09fc20ee214c25c85a6f3e6eb4cdb68fce9978337e8939ca1f35d76ecf8407",
	Size:   343998464,
}

// qemuVersion names the directory of the bundled QEMU under
// runtime/qemu (cmd/cago/pinned.go, qemuVersion).
const qemuVersion = "11.1.93"

// pinnedSource is cmd/cago/pinned.go relative to this package's directory,
// which is the working directory of the test binary.
var pinnedSource = filepath.Join("..", "cmd", "cago", "pinned.go")

func TestPinnedValuesMatchCmdCago(t *testing.T) {
	if err := checkPinned(); err != nil {
		t.Error(err)
	}
}

// checkPinned reports an error if baseImage or qemuVersion differ from the
// values in cmd/cago/pinned.go.
func checkPinned() error {
	got, gotVersion, err := readPinned(pinnedSource)
	if err != nil {
		return err
	}
	var errs []error
	if got != baseImage {
		errs = append(errs, fmt.Errorf("baseImage in %s = %+v, e2e pins %+v", pinnedSource, got, baseImage))
	}
	if gotVersion != qemuVersion {
		errs = append(errs, fmt.Errorf("qemuVersion in %s = %q, e2e pins %q", pinnedSource, gotVersion, qemuVersion))
	}
	return errors.Join(errs...)
}

// readPinned parses the Go file path and returns the literal values of its
// baseImage composite literal and its qemuVersion constant.
func readPinned(path string) (image.Source, string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return image.Source{}, "", err
	}
	var src image.Source
	var version string
	var errs []error
	ast.Inspect(f, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok || len(spec.Names) != 1 || len(spec.Values) != 1 {
			return true
		}
		switch spec.Names[0].Name {
		case "baseImage":
			lit, ok := spec.Values[0].(*ast.CompositeLit)
			if !ok {
				errs = append(errs, fmt.Errorf("%s: baseImage is not a composite literal", path))
				return false
			}
			for _, elt := range lit.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, _ := kv.Key.(*ast.Ident)
				val, _ := kv.Value.(*ast.BasicLit)
				if key == nil || val == nil {
					errs = append(errs, fmt.Errorf("%s: a field of baseImage is not a literal", path))
					continue
				}
				var err error
				switch key.Name {
				case "URL":
					src.URL, err = strconv.Unquote(val.Value)
				case "SHA512":
					src.SHA512, err = strconv.Unquote(val.Value)
				case "Size":
					src.Size, err = strconv.ParseInt(val.Value, 0, 64)
				}
				if err != nil {
					errs = append(errs, fmt.Errorf("%s: baseImage.%s: %w", path, key.Name, err))
				}
			}
		case "qemuVersion":
			val, ok := spec.Values[0].(*ast.BasicLit)
			if !ok {
				errs = append(errs, fmt.Errorf("%s: qemuVersion is not a literal", path))
				return false
			}
			var err error
			if version, err = strconv.Unquote(val.Value); err != nil {
				errs = append(errs, fmt.Errorf("%s: qemuVersion: %w", path, err))
			}
		}
		return true
	})
	return src, version, errors.Join(errs...)
}
