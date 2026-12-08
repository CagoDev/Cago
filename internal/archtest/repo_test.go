// Package archtest checks the dependency rules and forbidden calls of
// docs/design/code-structure.md §3.2 and §3.3. It contains only tests and
// runs with go test ./...
package archtest

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

// TestRepository checks the real repository tree and reports every
// violation.
func TestRepository(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root, err := findModuleRoot(wd)
	if err != nil {
		t.Fatal(err)
	}
	files, err := parseTree(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(files, func(f sourceFile) bool { return f.rel == "internal/archtest/repo_test.go" }) {
		t.Fatalf("walk of %s did not find internal/archtest/repo_test.go", root)
	}
	// Guard against a misread module path, which would make every project
	// import look external: internal/guestssh and internal/mount import
	// internal/vm.
	module, err := readModulePath(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(files, func(f sourceFile) bool { return importsOtherProjectPackage(module, f) }) {
		t.Fatalf("no import of another project package recognised (module path %q)", module)
	}
	vs, err := check(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vs {
		t.Error(v)
	}
}

// importsOtherProjectPackage reports whether f imports a project package
// other than its own.
func importsOtherProjectPackage(module string, f sourceFile) bool {
	for _, imp := range f.ast.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if target, ok := projectPackage(module, path); ok && target != f.pkg {
			return true
		}
	}
	return false
}
