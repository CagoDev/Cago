package systemtest

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/CagoDev/cago/internal/vm"
)

// The system tests of hooks run guest hooks only: host hooks are real
// processes, which a synctest bubble cannot wait for. The agent's own tests
// and the end-to-end tests run host hooks (hooks.md §10).

// writeHooks writes the hooks.yaml of the virtual machine n.
func (w *world) writeHooks(n vm.Name, yaml string) {
	w.t.Helper()
	if err := os.WriteFile(w.store.VMPaths(n).Hooks, []byte(yaml), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

// hooksLog returns the hook log of the virtual machine n, or "" if there is
// none.
func (w *world) hooksLog(n vm.Name) string {
	w.t.Helper()
	b, err := os.ReadFile(filepath.Join(w.store.VMPaths(n).Logs, "hooks.log"))
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		w.t.Fatal(err)
	}
	return string(b)
}

// TestTheCommandRunsAfterTheBootHooks checks that cago -d runs the command
// only once the first-boot and boot hooks have run (hooks.md §2), that the
// hooks get their variables (§7), and that the progress names each hook
// (§6).
func TestTheCommandRunsAfterTheBootHooks(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		n := w.create("work")
		w.writeHooks(n, `version: 1
first-boot:
  - name: setup
    guest: echo "$CAGO_HOOK $CAGO_VM $CAGO_VM_CPUS" > /tmp/setup
boot:
  - name: mark
    guest: echo "$CAGO_HOOK $CAGO_FIRST_BOOT" > /tmp/mark
`)
		r := w.cago("-d", "work", "--", "cat", "/tmp/setup", "/tmp/mark")
		if want := "first-boot work 2\nboot 1\n"; r.code != 0 || r.stdout != want {
			t.Fatalf("cago -d work -- cat: %v; want exit code 0 and %q", r, want)
		}
		checkProgressOnly(t, r.stderr, "work")
		for _, want := range []string{"cago: starting work: running hook setup\n", "cago: starting work: running hook mark\n"} {
			if !strings.Contains(r.stderr, want) {
				t.Errorf("stderr = %q, want the progress line %q", r.stderr, want)
			}
		}
		if i, j := strings.Index(r.stderr, "hook setup"), strings.Index(r.stderr, "hook mark"); i > j {
			t.Errorf("stderr = %q, want setup reported before mark", r.stderr)
		}
	})
}

// TestFirstBootHooksRunOnlyOnce checks hooks.md §3: the marker written by
// Create makes the first start run the first-boot hooks, and later starts
// run only the boot hooks.
func TestFirstBootHooksRunOnlyOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		n := w.create("work")
		if pending, err := w.store.FirstBootPending(n); err != nil || !pending {
			t.Fatalf("after Create: FirstBootPending = %v, %v; want true", pending, err)
		}
		w.writeHooks(n, `version: 1
first-boot:
  - name: setup
    guest: "true"
boot:
  - name: every
    guest: |
      echo "first boot: $CAGO_FIRST_BOOT"
`)
		for i := range 2 {
			if r := w.cago("-d", "work", "--", "true"); r.code != 0 {
				t.Fatalf("start %d: %v; want exit code 0", i+1, r)
			}
			if err := w.svc.Stop(context.Background(), n); err != nil {
				t.Fatalf("Stop %d: %v", i+1, err)
			}
		}
		if pending, err := w.store.FirstBootPending(n); err != nil || pending {
			t.Errorf("after two starts: FirstBootPending = %v, %v; want false", pending, err)
		}
		log := w.hooksLog(n)
		if got := strings.Count(log, "first-boot setup: start"); got != 1 {
			t.Errorf("hooks.log runs the first-boot hook %d times, want 1:\n%s", got, log)
		}
		if got := strings.Count(log, "boot every: start") - strings.Count(log, "first-boot every: start"); got != 2 {
			t.Errorf("hooks.log runs the boot hook %d times, want 2:\n%s", got, log)
		}
		for _, want := range []string{"first boot: 1\n", "first boot: 0\n"} {
			if !strings.Contains(log, want) {
				t.Errorf("hooks.log lacks the output %q:\n%s", want, log)
			}
		}
	})
}

// TestABootHookCanStopTheStart checks hooks.md §2.1: a hook that writes a
// reason and exits with a non-zero status stops the start; cago exits with
// 125 and shows the reason, in the user's language around it.
func TestABootHookCanStopTheStart(t *testing.T) {
	t.Parallel()
	tests := []struct {
		languages []string
		want      string
	}{
		{nil, "hook vpn (boot) blocked the start: VPN down"},
		{[]string{"zh-CN"}, "钩子 vpn（boot）阻止了启动：VPN down"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(append([]string{"en"}, tt.languages...), "+"), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				w.languages = tt.languages
				n := w.create("work")
				w.writeHooks(n, `version: 1
boot:
  - name: vpn
    guest: |
      echo "VPN down" > "$CAGO_HOOK_MESSAGE"
      exit 1
  - name: never
    guest: echo never > /tmp/never
`)
				r := w.cago("-d", "work", "--", "echo", "ran")
				if r.code != 125 || r.stdout != "" {
					t.Fatalf("cago -d work -- echo ran: %v; want exit code 125 and no output", r)
				}
				if !strings.Contains(r.stderr, tt.want) {
					t.Errorf("stderr = %q, want %q", r.stderr, tt.want)
				}
				// cago returns on the failure; the agent then stops the
				// machine and records the final state.
				<-w.agents.launched(n)[0].result
				st, err := w.store.LoadState(n)
				if err != nil {
					t.Fatalf("LoadState: %v", err)
				}
				if st.State != vm.Stopped || st.Err == nil || !strings.Contains(st.Err.Error(), "VPN down") {
					t.Errorf("state = %v, %v; want stopped with the reason", st.State, st.Err)
				}
				if log := w.hooksLog(n); strings.Contains(log, "never") {
					t.Errorf("hooks.log = %q, want no hook run after the one that stopped the start", log)
				}
			})
		})
	}
}
