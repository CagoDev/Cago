package l10n

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"text/template"
	"text/template/parse"

	"github.com/BurntSushi/toml"
	"github.com/nicksnyder/go-i18n/v2/i18n"
)

// goI18n is the import path of the package in which messages are declared.
const goI18n = "github.com/nicksnyder/go-i18n/v2/i18n"

// extractCommand regenerates the English source file.
const extractCommand = "go tool goi18n extract -sourceLanguage en -outdir internal/l10n/locales -format toml ."

// sourceMessage is a message declared in the repository's Go code.
type sourceMessage struct {
	msg *i18n.Message
	pos string // file:line, relative to the module root
}

// The checks in this file read the real repository. They verify what the
// message extractor and the translators produce, so that a forgotten
// extraction or a broken translation fails the fast tests.

func TestEnglishSourceFileIsUpToDate(t *testing.T) {
	t.Parallel()
	declared, problems := declaredMessages(t, moduleRoot(t))
	for _, p := range problems {
		t.Error(p)
	}
	file := readMessageFile(t, "active.en.toml")
	for id, d := range declared {
		f, ok := file[id]
		if !ok {
			t.Errorf("%s: message %s is missing from locales/active.en.toml; run %s", d.pos, id, extractCommand)
			continue
		}
		if !sameText(d.msg, f) {
			t.Errorf("%s: message %s differs from locales/active.en.toml; run %s", d.pos, id, extractCommand)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(file)) {
		if _, ok := declared[id]; !ok {
			t.Errorf("locales/active.en.toml: message %s is not declared in the code; run %s", id, extractCommand)
		}
	}
}

func TestTranslations(t *testing.T) {
	t.Parallel()
	declared, _ := declaredMessages(t, moduleRoot(t))
	paths, err := fs.Glob(locales, "locales/active.*.toml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loadBundle(locales, "locales"); err != nil {
		t.Fatalf("load the embedded message files: %v", err)
	}
	for _, p := range paths {
		name := path.Base(p)
		if name == "active.en.toml" {
			continue
		}
		for _, problem := range checkTranslation(declared, name, readMessageFile(t, name)) {
			t.Error(problem)
		}
	}
}

// checkTranslation returns a description of every problem of the message
// file name, whose messages are file: a message that the code does not
// declare, a text that is not a valid template, or a template field that
// the English text does not have.
func checkTranslation(declared map[string]sourceMessage, name string, file map[string]*i18n.Message) []string {
	var problems []string
	for _, id := range slices.Sorted(maps.Keys(file)) {
		d, ok := declared[id]
		if !ok {
			problems = append(problems, fmt.Sprintf("locales/%s: message %s is not declared in the code", name, id))
			continue
		}
		allowed, err := templateFields(d.msg)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: message %s: %v", d.pos, id, err))
			continue
		}
		used, err := templateFields(file[id])
		if err != nil {
			problems = append(problems, fmt.Sprintf("locales/%s: message %s: %v", name, id, err))
			continue
		}
		for _, f := range slices.Sorted(maps.Keys(used)) {
			if !allowed[f] {
				problems = append(problems, fmt.Sprintf("locales/%s: message %s uses {{.%s}}, which the English text does not have", name, id, f))
			}
		}
	}
	return problems
}

// moduleRoot returns the directory of the go.mod that contains the current
// directory.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test directory")
		}
		dir = parent
	}
}

// declaredMessages returns the messages declared in the non-test Go files
// under root, by ID, and a description of every declaration that breaks
// the conventions: fields must be string literals, the ID must start with
// the package name and a dot, and an ID must be declared only once.
func declaredMessages(t *testing.T, root string) (map[string]sourceMessage, []string) {
	t.Helper()
	messages := map[string]sourceMessage{}
	var problems []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata" || d.Name() == "vendor") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, m := range fileMessages(f) {
			pos := fmt.Sprintf("%s:%d", filepath.ToSlash(rel), fset.Position(m.Pos()).Line)
			msg, err := literalMessage(m)
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", pos, err))
				continue
			}
			if !strings.HasPrefix(msg.ID, f.Name.Name+".") || len(msg.ID) == len(f.Name.Name)+1 {
				problems = append(problems, fmt.Sprintf("%s: message ID %q must start with the package name %q and a dot", pos, msg.ID, f.Name.Name))
			}
			if prev, ok := messages[msg.ID]; ok {
				problems = append(problems, fmt.Sprintf("%s: message ID %q is declared already at %s", pos, msg.ID, prev.pos))
				continue
			}
			messages[msg.ID] = sourceMessage{msg: msg, pos: pos}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return messages, problems
}

// fileMessages returns the composite literals of type i18n.Message in f.
func fileMessages(f *ast.File) []*ast.CompositeLit {
	name := ""
	for _, imp := range f.Imports {
		if p, _ := strconv.Unquote(imp.Path.Value); p == goI18n {
			name = "i18n"
			if imp.Name != nil {
				name = imp.Name.Name
			}
		}
	}
	if name == "" {
		return nil
	}
	var lits []*ast.CompositeLit
	ast.Inspect(f, func(n ast.Node) bool {
		cl, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		if sel, ok := cl.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "Message" {
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == name {
				lits = append(lits, cl)
			}
		}
		return true
	})
	return lits
}

// literalMessage returns the message that cl declares. Every field must be
// a string literal, so that the extractor and this test agree on the text.
func literalMessage(cl *ast.CompositeLit) (*i18n.Message, error) {
	fields := map[string]string{}
	for _, elt := range cl.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			return nil, errors.New("message fields must be named")
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok {
			return nil, errors.New("message fields must be named")
		}
		lit, ok := kv.Value.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return nil, fmt.Errorf("message field %s must be a string literal", key.Name)
		}
		s, err := strconv.Unquote(lit.Value)
		if err != nil {
			return nil, err
		}
		fields[key.Name] = s
	}
	m := &i18n.Message{
		ID: fields["ID"], Description: fields["Description"],
		Zero: fields["Zero"], One: fields["One"], Two: fields["Two"],
		Few: fields["Few"], Many: fields["Many"], Other: fields["Other"],
	}
	if m.ID == "" || m.Other == "" {
		return nil, errors.New("a message needs an ID and an Other text")
	}
	return m, nil
}

// readMessageFile parses locales/name of the embedded files.
func readMessageFile(t *testing.T, name string) map[string]*i18n.Message {
	t.Helper()
	data, err := fs.ReadFile(locales, "locales/"+name)
	if err != nil {
		t.Fatal(err)
	}
	mf, err := i18n.ParseMessageFileBytes(data, name, map[string]i18n.UnmarshalFunc{"toml": toml.Unmarshal})
	if err != nil {
		t.Fatalf("parse locales/%s: %v", name, err)
	}
	messages := map[string]*i18n.Message{}
	for _, m := range mf.Messages {
		messages[m.ID] = m
	}
	return messages
}

// sameText reports whether a and b have the same description and texts.
func sameText(a, b *i18n.Message) bool {
	return a.Description == b.Description && a.Zero == b.Zero && a.One == b.One && a.Two == b.Two &&
		a.Few == b.Few && a.Many == b.Many && a.Other == b.Other
}

// templateFields returns the names of the template fields ({{.Name}}) that
// the texts of m use.
func templateFields(m *i18n.Message) (map[string]bool, error) {
	fields := map[string]bool{}
	for _, text := range []string{m.Zero, m.One, m.Two, m.Few, m.Many, m.Other} {
		if text == "" {
			continue
		}
		tmpl, err := template.New("message").Parse(text)
		if err != nil {
			return nil, err
		}
		for _, tt := range tmpl.Templates() {
			collectFields(tt.Root, fields)
		}
	}
	return fields, nil
}

func collectFields(n parse.Node, fields map[string]bool) {
	switch n := n.(type) {
	case *parse.ListNode:
		if n == nil {
			return
		}
		for _, c := range n.Nodes {
			collectFields(c, fields)
		}
	case *parse.ActionNode:
		collectFields(n.Pipe, fields)
	case *parse.PipeNode:
		if n == nil {
			return
		}
		for _, c := range n.Cmds {
			collectFields(c, fields)
		}
	case *parse.CommandNode:
		for _, a := range n.Args {
			collectFields(a, fields)
		}
	case *parse.FieldNode:
		fields[n.Ident[0]] = true
	case *parse.IfNode:
		collectFields(n.Pipe, fields)
		collectFields(n.List, fields)
		collectFields(n.ElseList, fields)
	case *parse.RangeNode:
		collectFields(n.Pipe, fields)
		collectFields(n.List, fields)
		collectFields(n.ElseList, fields)
	case *parse.WithNode:
		collectFields(n.Pipe, fields)
		collectFields(n.List, fields)
		collectFields(n.ElseList, fields)
	}
}
