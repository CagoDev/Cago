package l10n

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nicksnyder/go-i18n/v2/i18n"
)

func TestDeclaredMessageConventions(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/m\n",
		"a/a.go": `package a

import x "github.com/nicksnyder/go-i18n/v2/i18n"

const text = "Hello"

var (
	good      = &x.Message{ID: "a.good", Description: "d", One: "1 VM", Other: ` + "`{{.Count}} VMs`" + `}
	constant  = &x.Message{ID: "a.const", Other: text}
	prefix    = &x.Message{ID: "b.wrong", Other: "Hi"}
	bare      = &x.Message{ID: "a.", Other: "Hi"}
	duplicate = &x.Message{ID: "a.good", Other: "Hi"}
	noText    = &x.Message{ID: "a.notext"}
)
`,
		"a/a_test.go":     "package a\n\nimport \"github.com/nicksnyder/go-i18n/v2/i18n\"\n\nvar _ = i18n.Message{ID: \"test.only\", Other: \"x\"}\n",
		"a/testdata/t.go": "package t\n\nimport \"github.com/nicksnyder/go-i18n/v2/i18n\"\n\nvar _ = i18n.Message{ID: \"t.data\", Other: \"x\"}\n",
		".hidden/h.go":    "package h\n\nimport \"github.com/nicksnyder/go-i18n/v2/i18n\"\n\nvar _ = i18n.Message{ID: \"h.hidden\", Other: \"x\"}\n",
		"b/other.go":      "package b\n\ntype i18n struct{ Message struct{ ID string } }\n\nvar _ = i18n{}\n",
	}
	for name, content := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	declared, problems := declaredMessages(t, root)
	if got := slices.Sorted(func(yield func(string) bool) {
		for id := range declared {
			if !yield(id) {
				return
			}
		}
	}); !slices.Equal(got, []string{"a.", "a.good", "b.wrong"}) {
		t.Errorf("declared IDs = %q, want [a. a.good b.wrong]", got)
	}
	want := []string{
		`a/a.go:9: message field Other must be a string literal`,
		`a/a.go:10: message ID "b.wrong" must start with the package name "a" and a dot`,
		`a/a.go:11: message ID "a." must start with the package name "a" and a dot`,
		`a/a.go:12: message ID "a.good" is declared already at a/a.go:8`,
		`a/a.go:13: a message needs an ID and an Other text`,
	}
	slices.Sort(problems)
	slices.Sort(want)
	if !slices.Equal(problems, want) {
		t.Errorf("problems:\n%s\nwant:\n%s", strings.Join(problems, "\n"), strings.Join(want, "\n"))
	}
	good := declared["a.good"].msg
	if *good != (i18n.Message{ID: "a.good", Description: "d", One: "1 VM", Other: "{{.Count}} VMs"}) {
		t.Errorf("a.good = %+v", *good)
	}
}

func TestTemplateFields(t *testing.T) {
	t.Parallel()
	got, err := templateFields(&i18n.Message{
		One:   "{{.Name}} has one",
		Other: "{{if .Running}}{{.Name}} has {{.Count | printf \"%d\"}}{{else}}{{range .Items}}{{.X}}{{end}}{{end}}",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"Name": true, "Running": true, "Count": true, "Items": true, "X": true}
	if len(got) != len(want) {
		t.Errorf("fields = %v, want %v", got, want)
	}
	for f := range want {
		if !got[f] {
			t.Errorf("fields = %v, missing %s", got, f)
		}
	}
	if _, err := templateFields(&i18n.Message{Other: "{{.Name"}); err == nil {
		t.Error("broken template: err = nil, want an error")
	}
}

func TestCheckTranslation(t *testing.T) {
	t.Parallel()
	declared := map[string]sourceMessage{
		"a.created": {msg: &i18n.Message{ID: "a.created", Other: "Created {{.Name}}"}, pos: "a/a.go:3"},
		"a.vms":     {msg: &i18n.Message{ID: "a.vms", One: "{{.Count}} VM", Other: "{{.Count}} VMs"}, pos: "a/a.go:4"},
	}
	file := map[string]*i18n.Message{
		"a.created": {ID: "a.created", Other: "已创建 {{.Name}}，{{.Disk}}"},
		"a.vms":     {ID: "a.vms", Other: "{{.Count}} 台虚拟机"},
		"a.gone":    {ID: "a.gone", Other: "旧消息"},
	}
	got := checkTranslation(declared, "active.zh-CN.toml", file)
	want := []string{
		"locales/active.zh-CN.toml: message a.created uses {{.Disk}}, which the English text does not have",
		"locales/active.zh-CN.toml: message a.gone is not declared in the code",
	}
	if !slices.Equal(got, want) {
		t.Errorf("problems:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	broken := map[string]*i18n.Message{"a.created": {ID: "a.created", Other: "{{.Name"}}
	if got := checkTranslation(declared, "active.zh-CN.toml", broken); len(got) != 1 || !strings.Contains(got[0], "locales/active.zh-CN.toml: message a.created: template:") {
		t.Errorf("broken template: problems = %q, want one naming the file and the template error", got)
	}
}
