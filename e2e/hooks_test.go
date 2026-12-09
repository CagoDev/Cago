//go:build e2e && windows

package e2e

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// hostHookRecord is the file in the data directory of the virtual machine
// that the host hooks of lifecycleHooks append to.
const hostHookRecord = "host-hooks.txt"

// recordHostHook is the program of a host hook that appends a line to
// hostHookRecord: its point, CAGO_FIRST_BOOT and CAGO_STOP_REASON (hooks.md
// §7), separated by spaces and without trailing blanks. Windows PowerShell
// is part of every supported Windows; the bare name is found in PATH.
const recordHostHook = `["powershell", "-NoProfile", "-NonInteractive", "-Command",
      "Add-Content -LiteralPath (Join-Path $env:CAGO_VM_DATA_DIR 'host-hooks.txt') -Value ($env:CAGO_HOOK + ' ' + $env:CAGO_FIRST_BOOT + ' ' + $env:CAGO_STOP_REASON).Trim()"]`

// lifecycleHooks are the hooks of TestLifecycle: a guest hook at first-boot
// and boot that appends its point and CAGO_FIRST_BOOT to a file in the
// guest's home, and recordHostHook at pre-start and post-stop.
const lifecycleHooks = `version: 1
pre-start:
  - name: record
    host: ` + recordHostHook + `
first-boot:
  - name: first
    guest: echo "$CAGO_HOOK $CAGO_FIRST_BOOT" >> /home/cago/first-boot-runs
boot:
  - name: every
    guest: echo "$CAGO_HOOK $CAGO_FIRST_BOOT" >> /home/cago/boot-runs
post-stop:
  - name: record-stop
    host: ` + recordHostHook + `
`

// blockingHooks has a pre-start hook that stops every start with a reason
// (hooks.md §2.1).
const blockingHooks = `version: 1
pre-start:
  - name: check
    host: ["powershell", "-NoProfile", "-NonInteractive", "-Command",
      "Set-Content -LiteralPath $env:CAGO_HOOK_MESSAGE -Value 'blocked by the e2e test'; exit 1"]
`

// writeHooks writes hooks as the hooks.yaml at path.
func writeHooks(t *testing.T, path, hooks string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(hooks), 0o644); err != nil {
		t.Fatal(err)
	}
}

// checkHostRecord checks that the host hooks have appended exactly the
// lines want to the record at path.
func checkHostRecord(t *testing.T, path string, want ...string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Errorf("record of the host hooks: %v", err)
		return
	}
	var got []string
	for line := range strings.Lines(string(data)) {
		got = append(got, strings.TrimRight(line, "\r\n"))
	}
	if !slices.Equal(got, want) {
		t.Errorf("record of the host hooks = %q, want %q", got, want)
	}
}
