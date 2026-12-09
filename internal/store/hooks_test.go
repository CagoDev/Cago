package store_test

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
)

// writeHooks writes content to hooks.yaml of the virtual machine work in
// home.
func writeHooks(t *testing.T, home, content string) string {
	t.Helper()
	path := filepath.Join(home, "vms", "work", "hooks.yaml")
	writeFile(t, path, content)
	return path
}

func TestLoadHooksMissingFileHasNoHooks(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	name := mustName(t, "work")
	if err := s.Create(name, vm.DefaultSpec()); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := s.LoadHooks(name)
	if err != nil || got != nil {
		t.Errorf("LoadHooks = %v, %v; want nil, nil", got, err)
	}
}

// exampleHooks is the example of hooks.md §4.
const exampleHooks = `version: 1
pre-start:
  - name: check-vpn
    host: ["pwsh", "-NoProfile", "-File", "hooks/check-vpn.ps1"]
first-boot:
  - name: install-node
    guest: |
      set -e
      curl -fsSL https://deb.nodesource.com/setup_22.x | sudo bash -
      sudo apt-get install -y nodejs
    timeout: 20m
boot:
  - name: start-docker
    guest: sudo systemctl start docker
ready:
  - name: notify
    host: ["pwsh", "-NoProfile", "-Command", "Write-Host ready"]
`

func TestLoadHooksReadsTheExample(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	writeHooks(t, home, exampleHooks)
	got, err := s.LoadHooks(mustName(t, "work"))
	if err != nil {
		t.Fatalf("LoadHooks: %v", err)
	}
	want := vm.Hooks{
		vm.HookPreStart: {{Name: "check-vpn", Host: []string{"pwsh", "-NoProfile", "-File", "hooks/check-vpn.ps1"}}},
		vm.HookFirstBoot: {{
			Name: "install-node",
			Guest: "set -e\n" +
				"curl -fsSL https://deb.nodesource.com/setup_22.x | sudo bash -\n" +
				"sudo apt-get install -y nodejs\n",
			Timeout: 20 * time.Minute,
		}},
		vm.HookBoot:  {{Name: "start-docker", Guest: "sudo systemctl start docker"}},
		vm.HookReady: {{Name: "notify", Host: []string{"pwsh", "-NoProfile", "-Command", "Write-Host ready"}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("LoadHooks =\n%#v\nwant\n%#v", got, want)
	}
}

func TestLoadHooksKeepsTheOrderOfEveryPoint(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	writeHooks(t, home, `version: 1
pre-stop:
  - name: b
    guest: echo b
  - name: a
    host: [a.exe]
    timeout: 5s
post-stop:
  - name: c
    host: [c.exe]
`)
	got, err := s.LoadHooks(mustName(t, "work"))
	if err != nil {
		t.Fatalf("LoadHooks: %v", err)
	}
	want := vm.Hooks{
		vm.HookPreStop: {
			{Name: "b", Guest: "echo b"},
			{Name: "a", Host: []string{"a.exe"}, Timeout: 5 * time.Second},
		},
		vm.HookPostStop: {{Name: "c", Host: []string{"c.exe"}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("LoadHooks =\n%#v\nwant\n%#v", got, want)
	}
}

func TestLoadHooksAcceptsEveryPoint(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	content := "version: 1\n"
	want := vm.Hooks{}
	for _, p := range vm.HookPoints() {
		name := "at-" + p.String()
		content += p.String() + ":\n  - name: " + name + "\n    host: [a.exe]\n"
		want[p] = []vm.Hook{{Name: name, Host: []string{"a.exe"}}}
	}
	writeHooks(t, home, content)
	got, err := s.LoadHooks(mustName(t, "work"))
	if err != nil {
		t.Fatalf("LoadHooks: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("LoadHooks =\n%#v\nwant\n%#v", got, want)
	}
}

func TestLoadHooksReportsEveryProblem(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	writeHooks(t, home, "version: 1\nboot:\n  - name: a\n    guest: echo\n    timeout: 1x\n  - name: B\n    guest: echo\n")
	_, err := s.LoadHooks(mustName(t, "work"))
	for _, want := range []string{`invalid timeout "1x"`, `invalid hook name "B"`} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("LoadHooks error = %v, want it to mention %s", err, want)
		}
	}
}

func TestLoadHooksWithoutHooksIsEmpty(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	writeHooks(t, home, "version: 1\nboot: []\n")
	got, err := s.LoadHooks(mustName(t, "work"))
	if err != nil || len(got) != 0 {
		t.Errorf("LoadHooks = %v, %v; want no hooks", got, err)
	}
}

func TestLoadHooksRejectsInvalidFiles(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		content string
		target  error  // nil: any error
		text    string // part of the error message, if not empty
	}{
		{"missing version", "boot:\n  - name: a\n    guest: echo\n", nil, "missing version"},
		{"newer version", "version: 2\n", store.ErrUnsupportedVersion, ""},
		{"unknown point", "version: 1\nshutdown:\n  - name: a\n    host: [a]\n", nil, "shutdown"},
		{"unknown hook key", "version: 1\nboot:\n  - name: a\n    guest: echo\n    user: root\n", nil, "user"},
		{"anchor and alias", "version: 1\nboot:\n  - &h\n    name: a\n    guest: echo\nready:\n  - *h\n", nil, "anchors"},
		{"merge key", "version: 1\nboot:\n  - <<: {name: a}\n    guest: echo\n", nil, "merge"},
		{"tag", "version: 1\nboot:\n  - name: !!str a\n    guest: echo\n", nil, "tags"},
		{"second document", "version: 1\n---\nversion: 1\n", nil, "document"},
		{"point not a list", "version: 1\nboot:\n  name: a\n  guest: echo\n", nil, ""},
		{"host not a list", "version: 1\nboot:\n  - name: a\n    host: a.exe\n", nil, ""},
		{"timeout without unit", "version: 1\nboot:\n  - name: a\n    guest: echo\n    timeout: 20\n", nil, `"20"`},
		{"malformed timeout", "version: 1\nboot:\n  - name: a\n    guest: echo\n    timeout: 20 minutes\n", nil, `"20 minutes"`},
		{"empty timeout", "version: 1\nboot:\n  - name: a\n    guest: echo\n    timeout: \"\"\n", vm.ErrInvalidHooks, `invalid timeout ""`},
		{"zero timeout", "version: 1\nboot:\n  - name: a\n    guest: echo\n    timeout: 0s\n", vm.ErrInvalidHooks, `at least 1s, got "0s"`},
		{"bare zero timeout", "version: 1\nboot:\n  - name: a\n    guest: echo\n    timeout: 0\n", vm.ErrInvalidHooks, `at least 1s, got "0"`},
		{"negative timeout", "version: 1\nboot:\n  - name: a\n    guest: echo\n    timeout: -5s\n", vm.ErrInvalidHooks, "timeout must be between 1s and 2h0m0s, got -5s"},
		{"empty host", "version: 1\nboot:\n  - name: a\n    host: []\n", vm.ErrInvalidHooks, "program"},
		{"no side", "version: 1\nboot:\n  - name: a\n", vm.ErrInvalidHooks, "exactly one of host and guest"},
		{"guest at pre-start", "version: 1\npre-start:\n  - name: a\n    guest: echo\n", vm.ErrInvalidHooks, ""},
		{"timeout too long", "version: 1\npost-stop:\n  - name: a\n    host: [a]\n    timeout: 16s\n", vm.ErrInvalidHooks, ""},
		{"duplicate name", "version: 1\nboot:\n  - name: a\n    guest: echo\nready:\n  - name: a\n    host: [a]\n", vm.ErrInvalidHooks, ""},
		{"malformed YAML", "version: 1\nboot: [\n", nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, home := newStore(t)
			path := writeHooks(t, home, tt.content)
			_, err := s.LoadHooks(mustName(t, "work"))
			if err == nil {
				t.Fatalf("LoadHooks(%q) succeeded, want error", tt.content)
			}
			t.Logf("LoadHooks error: %v", err)
			if tt.target != nil && !errors.Is(err, tt.target) {
				t.Errorf("LoadHooks(%q) error = %v, want %v", tt.content, err, tt.target)
			}
			if !strings.Contains(err.Error(), path) {
				t.Errorf("LoadHooks(%q) error = %v, want it to name %s", tt.content, err, path)
			}
			if !strings.Contains(err.Error(), tt.text) {
				t.Errorf("LoadHooks(%q) error = %v, want it to mention %q", tt.content, err, tt.text)
			}
		})
	}
}

func TestLoadHooksBadTimeoutNamesTheHook(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	writeHooks(t, home, "version: 1\nfirst-boot:\n  - name: install-node\n    guest: echo\n    timeout: 1x\n")
	_, err := s.LoadHooks(mustName(t, "work"))
	for _, want := range []string{"first-boot", `"install-node"`, `"1x"`} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("LoadHooks error = %v, want it to mention %s", err, want)
		}
	}
}

func TestFirstBootMarkerLifecycle(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	name := mustName(t, "work")
	if err := s.Create(name, vm.DefaultSpec()); err != nil {
		t.Fatalf("Create: %v", err)
	}
	pending := func(want bool) {
		t.Helper()
		got, err := s.FirstBootPending(name)
		if err != nil || got != want {
			t.Fatalf("FirstBootPending = %v, %v; want %v, nil", got, err, want)
		}
	}
	pending(false)
	if err := s.MarkFirstBootPending(name); err != nil {
		t.Fatalf("MarkFirstBootPending: %v", err)
	}
	pending(true)
	if data, err := os.ReadFile(s.VMPaths(name).FirstBootPending); err != nil || len(data) != 0 {
		t.Errorf("marker file = %q, %v; want an empty file", data, err)
	}
	if err := s.MarkFirstBootPending(name); err != nil {
		t.Fatalf("second MarkFirstBootPending: %v", err)
	}
	pending(true)
	if err := s.ClearFirstBootPending(name); err != nil {
		t.Fatalf("ClearFirstBootPending: %v", err)
	}
	pending(false)
	if err := s.ClearFirstBootPending(name); err != nil {
		t.Errorf("ClearFirstBootPending without a marker: %v, want nil", err)
	}
}

func TestMarkFirstBootPendingNeedsTheDataDirectory(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	err := s.MarkFirstBootPending(mustName(t, "work"))
	if !errors.Is(err, store.ErrNotFound) {
		t.Errorf("MarkFirstBootPending error = %v, want ErrNotFound", err)
	}
	if got := dirNames(t, home); got != nil {
		t.Errorf("data directory contains %q, want nothing", got)
	}
}
