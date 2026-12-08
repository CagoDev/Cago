package archtest

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// writeTree creates a fake module rooted in a temporary directory. files maps
// slash-separated paths relative to the root to file contents.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	all := map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n"}
	for name, content := range files {
		all[name] = content
	}
	for name, content := range all {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// runCheck runs the checker on root and returns the violations as strings.
func runCheck(t *testing.T, root string) []string {
	t.Helper()
	vs, err := check(root)
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	out := make([]string, len(vs))
	for i, v := range vs {
		out[i] = v.String()
	}
	return out
}

func assertNone(t *testing.T, got []string) {
	t.Helper()
	if len(got) != 0 {
		t.Errorf("unexpected violations:\n%s", strings.Join(got, "\n"))
	}
}

// assertExactly checks that each want substring matches exactly one violation
// and that there are no other violations.
func assertExactly(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("got %d violations, want %d:\n%s", len(got), len(want), strings.Join(got, "\n"))
		return
	}
	for _, w := range want {
		if !slices.ContainsFunc(got, func(g string) bool { return strings.Contains(g, w) }) {
			t.Errorf("no violation contains %q; got:\n%s", w, strings.Join(got, "\n"))
		}
	}
}

func TestAllowedImport(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/vm/vm.go": "package vm\n",
		"internal/qemu/qemu.go": `package qemu

import (
	"fmt"

	_ "example.com/m/internal/netstack"
	"example.com/m/internal/vm"
)

var _ = fmt.Sprint(vm.X)
`,
	})
	assertNone(t, runCheck(t, root))
}

func TestForbiddenImport(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/vm/vm.go": "package vm\n\nimport _ \"example.com/m/internal/api\"\n",
	})
	assertExactly(t, runCheck(t, root), `internal/vm/vm.go:3: package internal/vm must not import internal/api`)
}

func TestUnknownPackage(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/vm/vm.go":        "package vm\n",
		"internal/extra/a.go":      "package extra\n\nimport _ \"example.com/m/internal/vm\"\n",
		"internal/extra/b_test.go": "package extra\n",
	})
	assertExactly(t, runCheck(t, root), `internal/extra: package internal/extra is not in the dependency table`)
}

func TestThirdPartyImport(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/vm/vm.go":       "package vm\n\nimport _ \"golang.org/x/sys/windows\"\n",
		"internal/vm/vm_test.go":  "package vm\n\nimport (\n\t\"testing\"\n\n\t_ \"github.com/x/y\"\n)\n\nvar _ testing.T\n",
		"internal/store/store.go": "package store\n\nimport _ \"github.com/goccy/go-yaml\"\n",
	})
	assertExactly(t, runCheck(t, root),
		`internal/vm/vm.go:3: package internal/vm must only import the standard library, not golang.org/x/sys/windows`,
		`internal/vm/vm_test.go:6: package internal/vm must only import the standard library, not github.com/x/y`,
	)
}

func TestExternalTestPackageUsesBaseRow(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/api/api.go": "package api\n",
		"internal/api/api_test.go": `package api_test

import (
	_ "example.com/m/internal/api"
	_ "example.com/m/internal/vm"
	_ "example.com/m/internal/store"
)
`,
		"internal/agent/agenttest/fake.go": "package agenttest\n\nimport (\n\t_ \"example.com/m/internal/agent\"\n\t_ \"example.com/m/internal/qemu\"\n)\n",
	})
	assertExactly(t, runCheck(t, root),
		`internal/api/api_test.go:6: package internal/api must not import internal/store`,
		`internal/agent/agenttest/fake.go:5: package internal/agent/agenttest must not import internal/qemu`,
	)
}

func TestAppUsesOnlyQemuCreateDisk(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/app/ok.go": `package app

import q "example.com/m/internal/qemu"

var _ = q.CreateDisk
`,
		"internal/app/bad.go": `package app

import "example.com/m/internal/qemu"

var _ qemu.Machine
`,
	})
	assertExactly(t, runCheck(t, root),
		`internal/app/bad.go:5: package internal/app may only use qemu.CreateDisk from internal/qemu, not qemu.Machine`)
}

func TestEnvironmentCalls(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/store/store.go": `package store

import sys "os"

func home() (string, error) {
	_ = sys.Getenv("CAGO_HOME")
	return sys.UserHomeDir()
}
`,
		"internal/store/store_test.go": `package store

import "os"

func init() { _, _ = os.LookupEnv("X") }
`,
		"cmd/cago/main.go": `package main

import "os"

func main() { _ = os.Getenv("CAGO_HOME"); _, _ = os.UserHomeDir() }
`,
		"e2e/e2e_test.go": `package e2e

import "os"

var _ = os.Getenv("CAGO_E2E_QEMU")
`,
	})
	assertExactly(t, runCheck(t, root),
		`internal/store/store.go:6: os.Getenv is only allowed in cmd/cago`,
		`internal/store/store.go:7: os.UserHomeDir is only allowed in cmd/cago`,
		`internal/store/store_test.go:5: os.LookupEnv is only allowed in cmd/cago`,
	)
}

func TestSleepInTests(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/image/image.go": `package image

import "time"

func wait() { time.Sleep(time.Second) }
`,
		"internal/image/image_test.go": `package image

import "time"

func a() { time.Sleep(1) }
`,
		"internal/image/dot_test.go": `package image

import . "time"

func b() { Sleep(1) }
`,
		"internal/image/shadow_test.go": `package image

type clock struct{}

func (clock) Sleep(int) {}

func c() {
	time := clock{}
	time.Sleep(1)
}
`,
	})
	assertExactly(t, runCheck(t, root),
		`internal/image/dot_test.go:5: time.Sleep is forbidden in tests`,
		`internal/image/image_test.go:5: time.Sleep is forbidden in tests`,
	)
}

func TestTempAndSetenvInTests(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/store/store.go": `package store

import "os"

func tmp() { _, _ = os.MkdirTemp("", "x"); _, _ = os.CreateTemp("", "x") }
`,
		"internal/store/store_test.go": `package store

import "os"

func a() {
	_ = os.Setenv("A", "B")
	_, _ = os.MkdirTemp("", "x")
	_, _ = os.CreateTemp("", "x")
}
`,
	})
	assertExactly(t, runCheck(t, root),
		`internal/store/store_test.go:6: os.Setenv is forbidden in tests`,
		`internal/store/store_test.go:7: os.MkdirTemp is forbidden in tests`,
		`internal/store/store_test.go:8: os.CreateTemp is forbidden in tests`,
	)
}

func TestNetworkCalls(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/qemu/netdev.go": `package qemu

import "net"

func listen() { _, _ = net.Listen("tcp", "127.0.0.1:0") }
`,
		"internal/qemu/netdev_test.go": `package qemu

import "net"

func a() { _, _ = net.Listen("tcp", "127.0.0.1:0") }
`,
		"internal/guestssh/ssh.go": `package guestssh

import "net"

func dial() { _, _ = net.Dial("tcp", "x:22") }
`,
		"internal/image/image_test.go": `package image

import ht "net/http/httptest"

var _ = ht.NewServer(nil)
`,
		"e2e/net_test.go": `package e2e

import "net"

var _, _ = net.Dial("tcp", "x:22")
`,
	})
	assertExactly(t, runCheck(t, root),
		`internal/qemu/netdev_test.go:5: net.Listen is forbidden outside e2e tests`,
		`internal/guestssh/ssh.go:5: net.Dial is forbidden outside e2e tests`,
		`internal/image/image_test.go:5: httptest.NewServer is forbidden outside e2e tests`,
	)
}

func TestIgnoredFiles(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/vm/vm.go": "package vm\n",
		"internal/deps/deps.go": `//go:build deps

// Package deps pins dependencies.
package deps

import _ "golang.org/x/sys/windows"
`,
		"internal/vm/pin.go":                   "//go:build deps && windows\n\npackage vm\n\nimport _ \"github.com/x/y\"\n",
		"internal/vm/testdata/bad.go":          "package bad\n\nimport \"os\"\n\nvar _ = os.Getenv(\"X\")\n",
		"vendor/github.com/x/y/y.go":           "package y\n\nimport \"os\"\n\nvar _ = os.Getenv(\"X\")\n",
		"internal/vm/testdata/notgo/broken.go": "this is not Go",
	})
	assertNone(t, runCheck(t, root))
}

func TestNegatedDepsTagIsChecked(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/vm/vm.go":  "//go:build !deps\n\npackage vm\n\nimport _ \"github.com/x/y\"\n",
		"internal/vm/win.go": "//go:build windows && !linux\n\npackage vm\n\nimport _ \"github.com/x/y\"\n",
	})
	assertExactly(t, runCheck(t, root),
		`internal/vm/vm.go:5: package internal/vm must only import the standard library`,
		`internal/vm/win.go:5: package internal/vm must only import the standard library`,
	)
}

func TestFindModuleRoot(t *testing.T) {
	root := writeTree(t, map[string]string{"internal/vm/vm.go": "package vm\n"})
	got, err := findModuleRoot(filepath.Join(root, "internal", "vm"))
	if err != nil {
		t.Fatal(err)
	}
	if got != root {
		t.Errorf("findModuleRoot = %q, want %q", got, root)
	}
}

func TestFindModuleRootWithoutGoMod(t *testing.T) {
	if _, err := findModuleRoot(t.TempDir()); err == nil {
		t.Error("findModuleRoot without go.mod: want error")
	}
}

func TestAgentTestsMayImportAgenttest(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/agent/agent.go":      "package agent\n\nimport _ \"example.com/m/internal/agent/agenttest\"\n",
		"internal/agent/agent_test.go": "package agent_test\n\nimport _ \"example.com/m/internal/agent/agenttest\"\n",
	})
	assertExactly(t, runCheck(t, root),
		`internal/agent/agent.go:3: package internal/agent must not import internal/agent/agenttest`)
}

func TestMoreNetworkCalls(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/image/image.go": `package image

import (
	"net"
	"net/http"
	"net/http/httptest"
)

func f() {
	_, _ = net.ListenPacket("udp", "")
	_, _ = net.ListenUDP("udp", nil)
	_, _ = net.ListenUnix("unix", nil)
	_, _ = net.ListenUnixgram("unixgram", nil)
	_, _ = net.DialUDP("udp", nil, nil)
	_, _ = net.DialUnix("unix", nil, nil)
	_, _ = net.DialIP("ip", nil, nil)
	_, _ = net.ListenIP("ip", nil)
	var d net.Dialer
	_ = &net.ListenConfig{}
	_ = d
	_ = http.ListenAndServe("", nil)
	_ = http.ListenAndServeTLS("", "", "", nil)
	_, _ = http.Get("")
	_, _ = http.Head("")
	_, _ = http.Post("", "", nil)
	_, _ = http.PostForm("", nil)
	_ = http.DefaultClient
	_ = httptest.NewUnstartedServer(nil)
}
`,
		"internal/qemu/netdev.go": "package qemu\n\nimport \"net\"\n\nvar _ net.ListenConfig\n",
		"e2e/e2e_test.go":         "package e2e\n\nimport \"net/http\"\n\nvar _ = http.DefaultClient\n",
	})
	want := []string{}
	for line, fn := range map[int]string{
		10: "net.ListenPacket", 11: "net.ListenUDP", 12: "net.ListenUnix", 13: "net.ListenUnixgram",
		14: "net.DialUDP", 15: "net.DialUnix", 16: "net.DialIP", 17: "net.ListenIP",
		18: "net.Dialer", 19: "net.ListenConfig", 21: "http.ListenAndServe ", 22: "http.ListenAndServeTLS",
		23: "http.Get", 24: "http.Head", 25: "http.Post ", 26: "http.PostForm", 27: "http.DefaultClient",
		28: "httptest.NewUnstartedServer",
	} {
		want = append(want, fmt.Sprintf("internal/image/image.go:%d: %s", line, fn))
	}
	assertExactly(t, runCheck(t, root), want...)
}

func TestMoreEnvironmentCalls(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/store/store.go": `package store

import (
	"os"
	"syscall"
)

func f() {
	_ = os.Environ()
	_ = os.ExpandEnv("$HOME")
	_, _ = syscall.Getenv("X")
	_ = syscall.Environ()
	_, _ = os.UserCacheDir()
	_, _ = os.UserConfigDir()
}
`,
		"cmd/cago/main.go": "package main\n\nimport \"os\"\n\nfunc main() { _ = os.Environ(); _, _ = os.UserCacheDir() }\n",
		"e2e/e2e_test.go":  "package e2e\n\nimport \"os\"\n\nvar _, _ = os.UserConfigDir()\n",
	})
	assertExactly(t, runCheck(t, root),
		`internal/store/store.go:9: os.Environ is only allowed in cmd/cago`,
		`internal/store/store.go:10: os.ExpandEnv is only allowed in cmd/cago`,
		`internal/store/store.go:11: syscall.Getenv is only allowed in cmd/cago`,
		`internal/store/store.go:12: syscall.Environ is only allowed in cmd/cago`,
		`internal/store/store.go:13: os.UserCacheDir is only allowed in cmd/cago`,
		`internal/store/store.go:14: os.UserConfigDir is only allowed in cmd/cago`,
	)
}

func TestMoreTestFileCalls(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/store/store_test.go": `package store

import (
	"io/ioutil"
	"os"
	"syscall"
)

func f() {
	_ = os.Unsetenv("X")
	os.Clearenv()
	_ = syscall.Setenv("X", "Y")
	_ = syscall.Unsetenv("X")
	_, _ = ioutil.TempDir("", "x")
	_, _ = ioutil.TempFile("", "x")
}
`,
	})
	assertExactly(t, runCheck(t, root),
		`internal/store/store_test.go:10: os.Unsetenv is forbidden in tests`,
		`internal/store/store_test.go:11: os.Clearenv is forbidden in tests`,
		`internal/store/store_test.go:12: syscall.Setenv is forbidden in tests`,
		`internal/store/store_test.go:13: syscall.Unsetenv is forbidden in tests`,
		`internal/store/store_test.go:14: ioutil.TempDir is forbidden in tests`,
		`internal/store/store_test.go:15: ioutil.TempFile is forbidden in tests`,
	)
}

func TestE2ETempDirAndSleep(t *testing.T) {
	root := writeTree(t, map[string]string{
		"e2e/e2e_test.go": `package e2e

import (
	"os"
	"time"
)

func f() {
	_, _ = os.MkdirTemp("", "cago-e2e")
	time.Sleep(time.Second)
}
`,
	})
	assertExactly(t, runCheck(t, root),
		`e2e/e2e_test.go:10: time.Sleep is forbidden in tests; use testing/synctest (synctest.Sleep / synctest.Wait) or wait on an event`)
}

func TestNonCallReferences(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/store/dot.go": `package store

import . "os"

var get = Getenv

func use(f func(string) string) { use(Getenv) }
`,
		"internal/store/named.go": `package store

import "os"

var get2 = os.Getenv

func use2() { use(os.Getenv) }
`,
		"internal/store/local.go": `package store

func Environ() []string { return nil }
`,
	})
	assertExactly(t, runCheck(t, root),
		`internal/store/dot.go:5: os.Getenv`,
		`internal/store/dot.go:7: os.Getenv`,
		`internal/store/named.go:5: os.Getenv`,
		`internal/store/named.go:7: os.Getenv`,
	)
}

func TestModuleLineComment(t *testing.T) {
	root := writeTree(t, map[string]string{
		"go.mod":            "// The module.\nmodule example.com/m // trailing comment\n\ngo 1.27\n",
		"internal/vm/vm.go": "package vm\n\nimport _ \"example.com/m/internal/api\"\n",
	})
	assertExactly(t, runCheck(t, root), `internal/vm/vm.go:3: package internal/vm must not import internal/api`)
}

func TestAnyRowsCoverSubtrees(t *testing.T) {
	root := writeTree(t, map[string]string{
		"cmd/cago/main.go":                 "package main\n\nimport (\n\t_ \"example.com/m/internal/agent\"\n\t_ \"example.com/m/internal/cli\"\n)\n",
		"cmd/cago/internal/wire/wire.go":   "package wire\n\nimport _ \"example.com/m/internal/app\"\n",
		"internal/systemtest/flow_test.go": "package systemtest\n\nimport (\n\t_ \"example.com/m/internal/agent/agenttest\"\n\t_ \"example.com/m/internal/cli\"\n)\n",
		"e2e/e2e_test.go":                  "package e2e\n\nimport _ \"example.com/m/e2e/harness\"\n",
		"e2e/harness/harness.go":           "package harness\n\nimport (\n\t_ \"example.com/m/internal/app\"\n\t_ \"example.com/m/internal/qemu\"\n)\n",
		"internal/systemtest/fake/fake.go": "package fake\n\nimport _ \"example.com/m/internal/agent\"\n",
	})
	assertNone(t, runCheck(t, root))
}

func TestValidateRulesRejectsOnlyOutsideDeps(t *testing.T) {
	bad := map[string]rule{
		"internal/app": {deps: []string{"internal/vm"}, only: map[string][]string{"internal/qemu": {"CreateDisk"}}},
	}
	got := validateRules(bad)
	if len(got) != 1 || !strings.Contains(got[0], "internal/app") || !strings.Contains(got[0], "internal/qemu") {
		t.Errorf("validateRules = %q, want one error naming internal/app and internal/qemu", got)
	}
}

func TestRulesTableIsValid(t *testing.T) {
	for _, e := range validateRules(depRules) {
		t.Error(e)
	}
}

func TestCgoIsNotStandardLibrary(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/vm/cgo.go": "package vm\n\nimport \"C\"\n",
	})
	assertExactly(t, runCheck(t, root), `internal/vm/cgo.go:3: package internal/vm must only import the standard library, not C`)
}

func TestE2ETaggedFilesOutsideE2E(t *testing.T) {
	const body = `package platform

import (
	"net"
	"os"
)

func f() {
	_, _ = net.Listen("tcp", "127.0.0.1:0")
	_, _ = os.MkdirTemp("", "x")
	_ = os.Getenv("X")
}
`
	root := writeTree(t, map[string]string{
		"internal/platform/loopback_e2e_windows_test.go": "//go:build e2e && windows\n\n" + body,
		"internal/platform/not_e2e_test.go":              "//go:build !e2e\n\n" + body,
		"internal/platform/plain_test.go":                body,
	})
	assertExactly(t, runCheck(t, root),
		`internal/platform/loopback_e2e_windows_test.go:13: os.Getenv is only allowed in cmd/cago`,
		`internal/platform/not_e2e_test.go:11: net.Listen is forbidden outside e2e tests`,
		`internal/platform/not_e2e_test.go:12: os.MkdirTemp is forbidden in tests`,
		`internal/platform/not_e2e_test.go:13: os.Getenv is only allowed in cmd/cago`,
		`internal/platform/plain_test.go:9: net.Listen is forbidden outside e2e tests`,
		`internal/platform/plain_test.go:10: os.MkdirTemp is forbidden in tests`,
		`internal/platform/plain_test.go:11: os.Getenv is only allowed in cmd/cago`,
	)
}

func TestAgenttestTestsMayImportMountAndGuestssh(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/agent/agenttest/fake.go":      "package agenttest\n\nimport _ \"example.com/m/internal/mount\"\n",
		"internal/agent/agenttest/fake_test.go": "package agenttest_test\n\nimport (\n\t_ \"example.com/m/internal/guestssh\"\n\t_ \"example.com/m/internal/mount\"\n)\n",
	})
	assertExactly(t, runCheck(t, root),
		`internal/agent/agenttest/fake.go:3: package internal/agent/agenttest must not import internal/mount`)
}

func TestAgentMayImportGuestssh(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/agent/ready.go": "package agent\n\nimport _ \"example.com/m/internal/guestssh\"\n",
	})
	assertNone(t, runCheck(t, root))
}

func TestAppTestsMayImportAgentAndAgenttest(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/app/app.go":      "package app\n\nimport _ \"example.com/m/internal/agent\"\n",
		"internal/app/app_test.go": "package app_test\n\nimport (\n\t_ \"example.com/m/internal/agent\"\n\t_ \"example.com/m/internal/agent/agenttest\"\n)\n",
	})
	assertExactly(t, runCheck(t, root),
		`internal/app/app.go:3: package internal/app must not import internal/agent`)
}

func TestEveryPackageMayImportL10n(t *testing.T) {
	files := map[string]string{}
	for pkg := range depRules {
		if pkg == "internal/archtest" || pkg == "internal/l10n" {
			continue
		}
		files[pkg+"/l10n.go"] = "package p\n\nimport _ \"example.com/m/internal/l10n\"\n"
	}
	assertNone(t, runCheck(t, writeTree(t, files)))
}

func TestArchtestMustNotImportL10n(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/archtest/a_test.go": "package archtest\n\nimport _ \"example.com/m/internal/l10n\"\n",
	})
	assertExactly(t, runCheck(t, root),
		`internal/archtest/a_test.go:3: package internal/archtest must not import internal/l10n`)
}

func TestL10nImportsNoProjectPackage(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/l10n/l10n.go": "package l10n\n\nimport (\n\t_ \"example.com/m/internal/vm\"\n\t_ \"github.com/nicksnyder/go-i18n/v2/i18n\"\n\t_ \"golang.org/x/text/language\"\n)\n",
	})
	assertExactly(t, runCheck(t, root),
		`internal/l10n/l10n.go:4: package internal/l10n must not import internal/vm`)
}

func TestVMMayDeclareMessages(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/vm/msg.go":      "package vm\n\nimport (\n\t_ \"example.com/m/internal/l10n\"\n\t_ \"github.com/nicksnyder/go-i18n/v2/i18n\"\n)\n",
		"internal/vm/msg_test.go": "package vm\n\nimport _ \"golang.org/x/text/language\"\n",
	})
	assertExactly(t, runCheck(t, root),
		`internal/vm/msg_test.go:3: package internal/vm must only import the standard library, not golang.org/x/text/language`)
}

func TestGoI18nLocalizationOnlyInL10n(t *testing.T) {
	const src = `package %s

import "github.com/nicksnyder/go-i18n/v2/i18n"

var _ = i18n.Message{ID: "x.y", Other: "z"}
var _ = i18n.NewBundle
var _ = i18n.NewLocalizer
var _ *i18n.Localizer
var _ i18n.LocalizeConfig
var _ *i18n.Bundle
`
	root := writeTree(t, map[string]string{
		"internal/tui/a.go":      fmt.Sprintf(src, "tui"),
		"internal/l10n/l10n.go":  fmt.Sprintf(src, "l10n"),
		"internal/tui/a_test.go": "package tui\n\nimport \"github.com/nicksnyder/go-i18n/v2/i18n\"\n\nvar _ = i18n.NewBundle\n",
	})
	assertExactly(t, runCheck(t, root),
		`internal/tui/a.go:6: i18n.NewBundle is only allowed in internal/l10n`,
		`internal/tui/a.go:7: i18n.NewLocalizer is only allowed in internal/l10n`,
		`internal/tui/a.go:8: i18n.Localizer is only allowed in internal/l10n`,
		`internal/tui/a.go:9: i18n.LocalizeConfig is only allowed in internal/l10n`,
		`internal/tui/a.go:10: i18n.Bundle is only allowed in internal/l10n`,
		`internal/tui/a_test.go:5: i18n.NewBundle is only allowed in internal/l10n`,
	)
}
