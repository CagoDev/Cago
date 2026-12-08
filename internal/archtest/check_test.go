package archtest

import (
	"bufio"
	"errors"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// violation is one broken rule at a source position.
type violation struct {
	file string // slash-separated, relative to the module root
	line int
	msg  string
}

func (v violation) String() string {
	if v.line == 0 {
		return fmt.Sprintf("%s: %s", v.file, v.msg)
	}
	return fmt.Sprintf("%s:%d: %s", v.file, v.line, v.msg)
}

// sourceFile is one parsed Go file of the repository.
type sourceFile struct {
	rel  string // slash-separated path relative to the module root
	pkg  string // slash-separated directory relative to the module root
	fset *token.FileSet
	ast  *ast.File
	// e2e marks an end-to-end test file outside e2e/: its build constraint
	// can only be satisfied with the e2e tag.
	e2e bool
}

// check walks the module rooted at root and returns every violation of the
// dependency rules and forbidden-call rules, sorted by position.
func check(root string) ([]violation, error) {
	module, err := readModulePath(filepath.Join(root, "go.mod"))
	if err != nil {
		return nil, err
	}
	files, err := parseTree(root)
	if err != nil {
		return nil, err
	}
	var vs []violation
	unknown := map[string]bool{}
	for _, f := range files {
		if _, ok := ruleFor(f.pkg); !ok {
			unknown[f.pkg] = true
		}
	}
	for pkg := range unknown {
		vs = append(vs, violation{file: pkg,
			msg: fmt.Sprintf("package %s is not in the dependency table (update code-structure.md §3.2 and archtest)", pkg)})
	}
	for _, f := range files {
		vs = append(vs, checkImports(module, f)...)
		vs = append(vs, checkCalls(f)...)
	}
	slices.SortFunc(vs, func(a, b violation) int {
		if c := strings.Compare(a.file, b.file); c != 0 {
			return c
		}
		if a.line != b.line {
			return a.line - b.line
		}
		return strings.Compare(a.msg, b.msg)
	})
	return vs, nil
}

// readModulePath returns the module path declared in a go.mod file.
func readModulePath(gomod string) (string, error) {
	f, err := os.Open(gomod)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), "//")
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[0] != "module" {
			continue
		}
		path := fields[1]
		if unq, err := strconv.Unquote(path); err == nil {
			path = unq
		}
		return path, nil
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return "", errors.New("no module directive in " + gomod)
}

// parseTree parses every relevant .go file under root.
func parseTree(root string) ([]sourceFile, error) {
	var files []sourceFile
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && skipDir(path, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		if requiresTag(f, ignoredTag) {
			return nil
		}
		rel = filepath.ToSlash(rel)
		files = append(files, sourceFile{rel: rel, pkg: pathDir(rel), fset: fset, ast: f, e2e: requiresTag(f, e2eTag)})
		return nil
	})
	return files, err
}

// ignoredTag marks files that are not part of the program, such as the
// temporary dependency pin internal/deps/deps.go.
const ignoredTag = "deps"

// e2eTag marks end-to-end test files (code-structure.md §6.2).
const e2eTag = "e2e"

// skipDir reports whether the directory is outside the module's packages, as
// the go tool sees them: testdata, vendor, hidden and nested modules.
func skipDir(path, name string) bool {
	if name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
		return true
	}
	_, err := os.Stat(filepath.Join(path, "go.mod"))
	return err == nil
}

// requiresTag reports whether the file's //go:build constraint can only be
// satisfied when tag is set, whatever the other tags are.
func requiresTag(f *ast.File, tag string) bool {
	for _, g := range f.Comments {
		if g.Pos() >= f.Package {
			break
		}
		for _, c := range g.List {
			if !constraint.IsGoBuild(c.Text) {
				continue
			}
			expr, err := constraint.Parse(c.Text)
			if err != nil {
				return false
			}
			return !satisfiable(expr, tag)
		}
	}
	return false
}

// satisfiable reports whether expr is true for some assignment of its tags
// in which unset is false. Constraints mention few tags, so all assignments
// are tried.
func satisfiable(expr constraint.Expr, unset string) bool {
	var tags []string
	expr.Eval(func(t string) bool {
		if t != unset && !slices.Contains(tags, t) {
			tags = append(tags, t)
		}
		return false
	})
	for bits := 0; bits < 1<<len(tags); bits++ {
		if expr.Eval(func(t string) bool {
			i := slices.Index(tags, t)
			return i >= 0 && bits&(1<<i) != 0
		}) {
			return true
		}
	}
	return false
}

func pathDir(rel string) string {
	i := strings.LastIndex(rel, "/")
	if i < 0 {
		return "."
	}
	return rel[:i]
}

func (f sourceFile) isTest() bool {
	return strings.HasSuffix(f.rel, "_test.go")
}

func (f sourceFile) line(p token.Pos) int {
	return f.fset.Position(p).Line
}

// checkImports applies the dependency table to the imports of one file.
func checkImports(module string, f sourceFile) []violation {
	r, known := ruleFor(f.pkg)
	if !known {
		return nil // reported once as an unknown package
	}
	var vs []violation
	for _, imp := range f.ast.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		target, internal := projectPackage(module, path)
		if !internal && r.stdlibOnly && !isStdlib(path) && !(slices.Contains(r.thirdParty, path) && !f.isTest()) {
			vs = append(vs, violation{f.rel, f.line(imp.Pos()),
				fmt.Sprintf("package %s must only import the standard library, not %s (code-structure.md §3.2)", f.pkg, path)})
			continue
		}
		if !internal || target == f.pkg || r.any {
			continue
		}
		if f.isTest() && slices.Contains(r.testDeps, target) {
			continue
		}
		if slices.Contains(r.deps, target) {
			if allowed, ok := r.only[target]; ok {
				vs = append(vs, checkOnly(f, imp, target, allowed)...)
			}
			continue
		}
		vs = append(vs, violation{f.rel, f.line(imp.Pos()),
			fmt.Sprintf("package %s must not import %s (code-structure.md §3.2)", f.pkg, target)})
	}
	return vs
}

// projectPackage reports whether path belongs to the module and returns it
// relative to the module root.
func projectPackage(module, path string) (string, bool) {
	if path == module {
		return ".", true
	}
	rest, ok := strings.CutPrefix(path, module+"/")
	return rest, ok
}

// isStdlib reports whether an import path belongs to the standard library:
// its first element contains no dot. The cgo pseudo-package "C" is not.
func isStdlib(path string) bool {
	if path == "C" {
		return false
	}
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}

// importName returns the name under which imp is visible in its file: the
// explicit name if any, otherwise the last element of the import path.
func importName(imp *ast.ImportSpec) string {
	if imp.Name != nil {
		return imp.Name.Name
	}
	path, _ := strconv.Unquote(imp.Path.Value)
	return path[strings.LastIndex(path, "/")+1:]
}

// checkOnly reports uses of identifiers from the import imp (of project
// package target) that are not in allowed.
func checkOnly(f sourceFile, imp *ast.ImportSpec, target string, allowed []string) []violation {
	name := importName(imp)
	base := target[strings.LastIndex(target, "/")+1:]
	if name == "." {
		return []violation{{f.rel, f.line(imp.Pos()),
			fmt.Sprintf("package %s must not dot-import %s (only %s.%s is allowed)", f.pkg, target, base, strings.Join(allowed, ", "))}}
	}
	var vs []violation
	ast.Inspect(f.ast, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok || id.Name != name || id.Obj != nil || slices.Contains(allowed, sel.Sel.Name) {
			return true
		}
		vs = append(vs, violation{f.rel, f.line(sel.Pos()),
			fmt.Sprintf("package %s may only use %s.%s from %s, not %s.%s (code-structure.md §3.2)",
				f.pkg, base, strings.Join(allowed, ", "), target, base, sel.Sel.Name)})
		return true
	})
	return vs
}

// inTree reports whether pkg is one of the package subtrees in roots.
func inTree(pkg string, roots []string) bool {
	return slices.ContainsFunc(roots, func(r string) bool {
		return pkg == r || strings.HasPrefix(pkg, r+"/")
	})
}

// forbiddenCalls returns the call rules that apply to f, keyed by
// "importpath.Name".
func forbiddenCalls(f sourceFile) map[string]callRule {
	isTest := f.isTest()
	m := map[string]callRule{}
	for _, r := range callRules {
		if r.testsOnly && !isTest || inTree(f.pkg, r.allowedIn) || f.e2e && r.allowedInE2EFiles ||
			!isTest && inTree(f.pkg, r.allowedInProductionOf) {
			continue
		}
		for _, fn := range r.names {
			m[fn] = r
		}
	}
	return m
}

// checkCalls reports uses of forbidden functions in one file. Package
// references are resolved through the file's own imports, so renamed and dot
// imports are handled; locally declared identifiers shadow imports.
func checkCalls(f sourceFile) []violation {
	rules := forbiddenCalls(f)
	if len(rules) == 0 {
		return nil
	}
	named := map[string]string{} // local name -> import path
	var dotted []string          // dot-imported paths
	for _, imp := range f.ast.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		switch name := importName(imp); name {
		case ".":
			dotted = append(dotted, path)
		case "_":
		default:
			named[name] = path
		}
	}
	var vs []violation
	report := func(pos token.Pos, path, fn string) {
		r, ok := rules[path+"."+fn]
		if !ok {
			return
		}
		base := path[strings.LastIndex(path, "/")+1:]
		vs = append(vs, violation{f.rel, f.line(pos),
			fmt.Sprintf("%s.%s %s (code-structure.md §3.3)", base, fn, r.reason)})
	}
	// Every reference counts, not only calls. Unresolved identifiers (Obj ==
	// nil) are the only ones that can name an imported package or a
	// dot-imported identifier.
	var visit func(n ast.Node) bool
	visit = func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if id, ok := n.X.(*ast.Ident); ok && id.Obj == nil {
				if path, ok := named[id.Name]; ok {
					report(n.Pos(), path, n.Sel.Name)
				}
			}
			// n.Sel is a member name, never a dot-imported identifier.
			ast.Inspect(n.X, visit)
			return false
		case *ast.KeyValueExpr:
			// An identifier key is usually a struct field name.
			if _, ok := n.Key.(*ast.Ident); ok {
				ast.Inspect(n.Value, visit)
				return false
			}
		case *ast.Ident:
			if n.Obj == nil {
				for _, path := range dotted {
					report(n.Pos(), path, n.Name)
				}
			}
		}
		return true
	}
	ast.Inspect(f.ast, visit)
	return vs
}

// findModuleRoot returns the nearest directory at or above dir that contains
// a go.mod file.
func findModuleRoot(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("go.mod not found")
		}
		dir = parent
	}
}

// ruleFor returns the dependency rule of pkg: its own row, or else the row of
// the nearest enclosing package that may import anything, which covers its
// whole subtree.
func ruleFor(pkg string) (rule, bool) {
	if r, ok := depRules[pkg]; ok {
		return r, true
	}
	for dir := pkg; strings.Contains(dir, "/"); {
		dir = dir[:strings.LastIndex(dir, "/")]
		if r, ok := depRules[dir]; ok && r.any {
			return r, true
		}
	}
	return rule{}, false
}

// validateRules reports inconsistencies in a dependency table: a symbol
// restriction (only) on a package that the row does not allow importing.
func validateRules(rules map[string]rule) []string {
	var errs []string
	for pkg, r := range rules {
		for target := range r.only {
			if !slices.Contains(r.deps, target) {
				errs = append(errs, fmt.Sprintf("row %s restricts symbols of %s, which is not in its deps", pkg, target))
			}
		}
	}
	slices.Sort(errs)
	return errs
}
