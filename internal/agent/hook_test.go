package agent_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CagoDev/cago/internal/agent"
	"github.com/CagoDev/cago/internal/agent/agenttest"
	"github.com/CagoDev/cago/internal/api"
	"github.com/CagoDev/cago/internal/guestssh"
	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
)

// writeHooks writes the hooks.yaml of the harness's virtual machine.
func (h *harness) writeHooks(yaml string) {
	h.t.Helper()
	if err := os.WriteFile(h.store.VMPaths(h.name).Hooks, []byte(yaml), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

// markFirstBoot creates the first-boot marker, as creating the virtual
// machine does.
func (h *harness) markFirstBoot() {
	h.t.Helper()
	if err := h.store.MarkFirstBootPending(h.name); err != nil {
		h.t.Fatal(err)
	}
}

// firstBootPending reports whether the first-boot marker is there.
func (h *harness) firstBootPending() bool {
	h.t.Helper()
	pending, err := h.store.FirstBootPending(h.name)
	if err != nil {
		h.t.Fatal(err)
	}
	return pending
}

// hooksLog returns the content of hooks.log, or "" if there is none.
func (h *harness) hooksLog() string {
	h.t.Helper()
	data, err := os.ReadFile(filepath.Join(h.store.VMPaths(h.name).Logs, "hooks.log"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		h.t.Fatal(err)
	}
	return string(data)
}

// checkNoMessageFiles fails the test if a message file of a host hook is
// left in the data directory.
func (h *harness) checkNoMessageFiles() {
	h.t.Helper()
	left, err := filepath.Glob(filepath.Join(h.store.VMPaths(h.name).DataDir, "hook-message-*"))
	if err != nil {
		h.t.Fatal(err)
	}
	if len(left) > 0 {
		h.t.Errorf("message files left in the data directory: %q", left)
	}
}

// waitWithin waits at most d for Run to return and returns its result. It
// fails the test if Run is still running then.
func (h *harness) waitWithin(d time.Duration) error {
	h.t.Helper()
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case err := <-h.result:
		h.result <- err // for the cleanup of start
		return err
	case <-timer.C:
		h.t.Fatalf("Run still running after %v", d)
		return nil
	}
}

// startGatedWith is startGated with the agent configuration cfg.
func (h *harness) startGatedWith(cfg agent.Config) (release func()) {
	h.t.Helper()
	g := gatedMachine{Machine: h.machine, release: make(chan struct{})}
	cfg.Machine = g
	h.start(cfg)
	synctest.Wait()
	return sync.OnceFunc(func() { close(g.release) })
}

// guestCommands returns the commands of the guest sessions so far.
func (h *harness) guestCommands() []string {
	var commands []string
	for _, s := range h.machine.Sessions() {
		commands = append(commands, s.Command)
	}
	return commands
}

// guestHookCommand returns the end of the command of a guest hook with
// script, after the environment (hooks.md §5): a login shell, for the
// profile, that replaces itself with a non-login bash running the script,
// so that ~/.bash_logout does not run after it.
func guestHookCommand(script string) string {
	return " " + vm.ShellQuote([]string{"bash", "-lc", `exec bash -c "$1"`, "bash", script})
}

// isGuestHook reports whether command runs a guest hook with script.
func isGuestHook(command, script string) bool {
	return strings.HasSuffix(command, guestHookCommand(script))
}

// ranGuest reports whether a guest hook with script ran.
func (h *harness) ranGuest(script string) bool {
	return slices.ContainsFunc(h.guestCommands(), func(c string) bool { return isGuestHook(c, script) })
}

// hooksUntilRunning returns the hooks that the progress events of sub name
// until the virtual machine is running, or until the stream ends.
func hooksUntilRunning(sub interface{ Events() <-chan vm.Event }) []string {
	var hooks []string
	for ev := range sub.Events() {
		if p, ok := ev.(vm.Progress); ok && p.Stage == vm.StageRunningHooks {
			hooks = append(hooks, p.Hook)
		}
		if sc, ok := ev.(vm.StateChanged); ok && sc.To == vm.Running {
			break
		}
	}
	return hooks
}

// hostProgram is a fake host hook program. It runs in the test process
// with the command of the hook and returns the exit status. A program that
// waits for ctx returns once ctx has ended, as a process that is killed.
type hostProgram func(ctx context.Context, cmd agent.HostCommand) int

// fakeHost runs host hooks with fake programs, chosen by the base name of
// the program; any other program cannot be started.
type fakeHost struct {
	mu       sync.Mutex
	programs map[string]hostProgram
	// leaves are the processes that programs leave running, by name.
	leaves map[string]*leftover
	runs   []agent.HostCommand
}

func (f *fakeHost) run(ctx context.Context, cmd agent.HostCommand) (int, io.Closer, error) {
	f.mu.Lock()
	prog := f.programs[filepath.Base(cmd.Path)]
	left := f.leaves[filepath.Base(cmd.Path)]
	f.runs = append(f.runs, cmd)
	f.mu.Unlock()
	if prog == nil {
		return 0, nil, fmt.Errorf("exec: %q: file does not exist", cmd.Path)
	}
	status := prog(ctx, cmd)
	if err := ctx.Err(); err != nil {
		return 0, nil, err
	}
	if left != nil {
		return status, left, nil
	}
	return status, nil, nil
}

// leftover stands for the processes a host hook leaves running.
type leftover struct {
	mu     sync.Mutex
	closed int // how often Close was called
}

func (l *leftover) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed++
	return nil
}

func (l *leftover) closes() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.closed
}

// ran returns the base names of the programs run so far, in order.
func (f *fakeHost) ran() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var names []string
	for _, cmd := range f.runs {
		names = append(names, filepath.Base(cmd.Path))
	}
	return names
}

// command returns the command of the last run of the program called name.
func (f *fakeHost) command(t *testing.T, name string) agent.HostCommand {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.runs) - 1; i >= 0; i-- {
		if filepath.Base(f.runs[i].Path) == name {
			return f.runs[i]
		}
	}
	t.Fatalf("program %s did not run", name)
	return agent.HostCommand{}
}

// withHost returns cfg with host hooks run by fake programs.
func withHost(cfg agent.Config, programs map[string]hostProgram) (agent.Config, *fakeHost) {
	f := &fakeHost{programs: programs}
	agent.SetHostRunner(&cfg, f.run)
	return cfg, f
}

// env returns the value of the environment variable name of cmd and
// whether it is set. The last entry wins, as on every system.
func env(cmd agent.HostCommand, name string) (string, bool) {
	for i := len(cmd.Env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(cmd.Env[i], name+"="); ok {
			return v, true
		}
	}
	return "", false
}

// countEnv returns how many entries of cmd set name.
func countEnv(cmd agent.HostCommand, name string) int {
	n := 0
	for _, kv := range cmd.Env {
		if strings.HasPrefix(kv, name+"=") {
			n++
		}
	}
	return n
}

// exits returns a program that prints output and exits with status.
func exits(status int, output string) hostProgram {
	return func(_ context.Context, cmd agent.HostCommand) int {
		fmt.Fprint(cmd.Output, output)
		return status
	}
}

// blocks returns a program that writes message to the message file and
// exits with status.
func blocks(t *testing.T, status int, message string) hostProgram {
	return func(_ context.Context, cmd agent.HostCommand) int {
		path, _ := env(cmd, "CAGO_HOOK_MESSAGE")
		if err := os.WriteFile(path, []byte(message), 0o600); err != nil {
			t.Errorf("write the message file: %v", err)
		}
		return status
	}
}

// waits returns a program that runs until it is killed; cancelled is
// closed then.
func waits(cancelled chan struct{}) hostProgram {
	return func(ctx context.Context, _ agent.HostCommand) int {
		<-ctx.Done()
		close(cancelled)
		return 1
	}
}

// yamlQuote quotes s for YAML, as a double-quoted string.
func yamlQuote(s string) string {
	// Go's escapes, \n among them, are escapes of YAML's double-quoted
	// strings too.
	return strconv.Quote(s)
}

func TestInvalidHooksFailTheStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.writeHooks("version: 1\nboot:\n  - name: Bad Name\n    guest: echo hi\n")

		h.start(h.config())
		err := h.waitWithin(time.Hour)
		if !errors.Is(err, vm.ErrInvalidHooks) {
			t.Fatalf("Run = %v, want an error matching vm.ErrInvalidHooks", err)
		}
		if !strings.Contains(err.Error(), h.store.VMPaths(h.name).Hooks) {
			t.Errorf("Run = %v, want the error to name %s", err, h.store.VMPaths(h.name).Hooks)
		}
		got := h.loadState()
		if got.State != vm.Stopped || got.PID != 0 || errText(got.Err) != err.Error() {
			t.Errorf("state.json = %+v, want stopped with %q", got, err.Error())
		}
		// The recorded failure can be translated: it keeps its messages.
		if ids := messageIDs(got.Err); !slices.Contains(ids, "agent.prepare") || !slices.Contains(ids, "vm.hookName") {
			t.Errorf("message IDs of the recorded failure = %v, want agent.prepare and vm.hookName", ids)
		}
		if len(h.machine.Sessions()) != 0 {
			t.Error("the machine was started")
		}
	})
}

func TestBootHooksRunAfterCloudInitBeforeRunning(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.writeHooks("version: 1\nboot:\n  - name: first\n    guest: echo one\n  - name: second\n    guest: echo two\n")
		release := h.startGated()
		sub := h.subscribe()
		release()

		want := []vm.Event{
			vm.Progress{Stage: vm.StageWaitingForSSH},
			vm.Progress{Stage: vm.StageProvisioning},
			vm.Progress{Stage: vm.StageRunningHooks, Hook: "first"},
			vm.Progress{Stage: vm.StageRunningHooks, Hook: "second"},
			vm.StateChanged{From: vm.Starting, To: vm.Running},
		}
		for i, w := range want {
			if got := <-sub.Events(); got != w {
				t.Fatalf("event %d = %#v, want %#v", i, got, w)
			}
		}
		commands := h.guestCommands()
		cloudInit := slices.Index(commands, "bash -lc 'cloud-init status --wait'")
		first := slices.IndexFunc(commands, func(c string) bool { return isGuestHook(c, "echo one") })
		second := slices.IndexFunc(commands, func(c string) bool { return isGuestHook(c, "echo two") })
		if cloudInit < 0 || first < cloudInit || second < first {
			t.Errorf("guest commands = %q, want cloud-init, then the hooks in order", commands)
		}
	})
}

// hookLogLine matches the start of a line of the agent in hooks.log.
const hookLogLine = `--- \d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(Z|[+-]\d\d:\d\d) `

func TestHooksLogFramesTheOutputOfEveryHook(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.writeHooks("version: 1\nboot:\n  - name: first\n    guest: echo one\n  - name: second\n    guest: echo two\n")
		h.boot()

		want := regexp.MustCompile(`\A` +
			hookLogLine + `boot first: start\n` + `one\n` + hookLogLine + `boot first: ok\n` +
			hookLogLine + `boot second: start\n` + `two\n` + hookLogLine + `boot second: ok\n\z`)
		if got := h.hooksLog(); !want.MatchString(got) {
			t.Errorf("hooks.log:\n%s\nwant it to match %s", got, want)
		}
	})
}

func TestTheFirstFailingHookEndsItsPoint(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.writeHooks("version: 1\nboot:\n" +
			"  - name: a\n    guest: echo a\n" +
			"  - name: b\n    guest: |\n      echo partial output\n      exit 4\n" +
			"  - name: c\n    guest: echo c\n")
		h.start(h.config())
		err := h.waitWithin(time.Hour)

		const want = "hook b (boot) failed with exit status 4: partial output"
		if errText(err) != want {
			t.Errorf("Run = %v, want %q", err, want)
		}
		if ids := messageIDs(err); !slices.Equal(ids, []string{"agent.hookFailed"}) {
			t.Errorf("message IDs = %v, want agent.hookFailed", ids)
		}
		if s := h.loadState(); s.State != vm.Stopped || errText(s.Err) != want {
			t.Errorf("state.json = %+v, want stopped with %q", s, want)
		}
		if !h.ranGuest("echo a") || h.ranGuest("echo c") {
			t.Errorf("guest commands = %q, want a to run and c not to, after b failed", h.guestCommands())
		}
		if log := h.hooksLog(); !strings.Contains(log, "boot b: failed: "+want+"\n") || strings.Contains(log, "boot c") {
			t.Errorf("hooks.log:\n%s\nwant b's failure and nothing of c", log)
		}
	})
}

func TestHookFailingSilently(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.writeHooks("version: 1\nboot:\n  - name: quiet\n    guest: exit 3\n")
		h.start(h.config())
		err := h.waitWithin(time.Hour)
		if want := "hook quiet (boot) failed with exit status 3"; errText(err) != want {
			t.Errorf("Run = %v, want %q", err, want)
		}
		if ids := messageIDs(err); !slices.Equal(ids, []string{"agent.hookFailedSilently"}) {
			t.Errorf("message IDs = %v, want agent.hookFailedSilently", ids)
		}
	})
}

func TestGuestHookMessageBlocksTheStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.writeHooks("version: 1\nboot:\n  - name: check-vpn\n    guest: |\n" +
			"      echo '  VPN down  ' > \"$CAGO_HOOK_MESSAGE\"\n" +
			"      echo 'try again' >> \"$CAGO_HOOK_MESSAGE\"\n" +
			"      exit 1\n")
		h.start(h.config())
		err := h.waitWithin(time.Hour)

		// Trimmed, and the line break replaced by a space (hooks.md §2.1).
		const want = "hook check-vpn (boot) blocked the start: VPN down   try again"
		if errText(err) != want {
			t.Errorf("Run = %v, want %q", err, want)
		}
		if ids := messageIDs(err); !slices.Equal(ids, []string{"agent.hookBlocked"}) {
			t.Errorf("message IDs = %v, want agent.hookBlocked", ids)
		}
		// The message file is read and removed in one command.
		message := regexp.MustCompile(`CAGO_HOOK_MESSAGE='(/tmp/cago-hook-message-[0-9a-f]{16})'`)
		var path string
		for _, c := range h.guestCommands() {
			if m := message.FindStringSubmatch(c); m != nil {
				path = m[1]
			}
		}
		read := "cat '" + path + "' 2>/dev/null; rm -f '" + path + "'"
		if path == "" || !slices.Contains(h.guestCommands(), read) {
			t.Errorf("guest commands = %q, want the hook with a message file and %q", h.guestCommands(), read)
		}
	})
}

func TestHostHookMessageBlocksTheStartBeforeTheMachineStarts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.writeHooks("version: 1\npre-start:\n  - name: check-vpn\n    host: [\"hooks/check-vpn\"]\n")
		cfg, host := withHost(h.config(), map[string]hostProgram{"check-vpn": blocks(t, 1, "\ufeffVPN 未连接\r\n")})
		h.start(cfg)
		err := h.waitWithin(time.Hour)

		const want = "hook check-vpn (pre-start) blocked the start: VPN 未连接"
		if errText(err) != want {
			t.Errorf("Run = %v, want %q", err, want)
		}
		if s := h.loadState(); s.State != vm.Stopped || errText(s.Err) != want {
			t.Errorf("state.json = %+v, want stopped with %q", s, want)
		}
		if len(h.machine.Sessions()) != 0 {
			t.Error("the machine was started")
		}
		select {
		case <-h.machine.Done():
			t.Error("the machine was started")
		default:
		}
		path, _ := env(host.command(t, "check-vpn"), "CAGO_HOOK_MESSAGE")
		if dir, file := filepath.Split(path); filepath.Clean(dir) != h.store.VMPaths(h.name).DataDir || !strings.HasPrefix(file, "hook-message-") {
			t.Errorf("CAGO_HOOK_MESSAGE = %q, want a file hook-message-* in %s", path, h.store.VMPaths(h.name).DataDir)
		}
	})
}

func TestHookMessageIsCutAfterOneKiB(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.writeHooks("version: 1\npre-start:\n  - name: long\n    host: [\"hooks/long\"]\n")
		// 1 + 2×1000 bytes: the 1024th byte starts a character, which is
		// left out rather than cut.
		message := "a" + strings.Repeat("é", 1000)
		cfg, _ := withHost(h.config(), map[string]hostProgram{"long": blocks(t, 1, message)})
		h.start(cfg)
		err := h.waitWithin(time.Hour)
		if want := "hook long (pre-start) blocked the start: a" + strings.Repeat("é", 511); errText(err) != want {
			t.Errorf("Run = %v, want %q", err, want)
		}
	})
}

func TestHookThatCannotStart(t *testing.T) {
	t.Parallel()
	type testCase struct {
		name    string
		program string
		wantIDs []string
	}
	cases := []testCase{
		// No file name can contain '*' on Windows, so no PATH has it.
		{"bare name not found", "cago-test-*-missing", []string{"agent.hookStart"}},
	}
	if runtime.GOOS == "windows" {
		// Relative to the current directory of a drive, which is the
		// agent's, not the configuration directory (hooks.md §4).
		cases = append(cases,
			testCase{"drive-relative", `C:hook.exe`, []string{"agent.hookStart", "agent.hookDriveRelative"}},
			testCase{"rooted without drive", `\hooks\hook.exe`, []string{"agent.hookStart", "agent.hookDriveRelative"}},
		)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, nil)
				h.writeHooks("version: 1\npre-start:\n  - name: missing\n    host: [" + yamlQuote(tc.program) + "]\n")
				cfg, host := withHost(h.config(), nil)
				h.start(cfg)
				err := h.waitWithin(time.Hour)
				if !strings.HasPrefix(errText(err), "start hook missing (pre-start): ") {
					t.Errorf("Run = %v, want the hook not to start", err)
				}
				if ids := messageIDs(err); !slices.Equal(ids, tc.wantIDs) {
					t.Errorf("message IDs = %v, want %v", ids, tc.wantIDs)
				}
				if ran := host.ran(); len(ran) != 0 {
					t.Errorf("programs run = %q, want none", ran)
				}
			})
		})
	}
}

func TestHostHookProgramsAndEnvironment(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		abs := filepath.Join(t.TempDir(), "abs")
		h.writeHooks("version: 1\nboot:\n" +
			"  - name: rel\n    host: [\"hooks/rel\", \"a b\", \"\"]\n" +
			"  - name: abs\n    host: [" + yamlQuote(abs) + "]\n")
		cfg, host := withHost(h.config(), map[string]hostProgram{"rel": exits(0, ""), "abs": exits(0, "")})
		cfg.Spec = vm.Spec{CPUs: 3, Memory: 6 * vm.GiB, Disk: 40 * vm.GiB}
		cfg.Executable = filepath.Join(h.home, "bin", "cago.exe")
		cfg.HostEnv = []string{"KEEP=kept", "CAGO_VM=stale", "=C:=C:\\dir", "cago_hook=stale"}
		h.start(cfg)
		h.waitState(vm.Running)

		paths := h.store.VMPaths(h.name)
		rel := host.command(t, "rel")
		if want := filepath.Join(paths.ConfigDir, "hooks", "rel"); rel.Path != want {
			t.Errorf("program = %q, want %q (relative to the configuration directory)", rel.Path, want)
		}
		if !slices.Equal(rel.Args, []string{"a b", ""}) {
			t.Errorf("arguments = %q, want %q", rel.Args, []string{"a b", ""})
		}
		if rel.Dir != paths.ConfigDir {
			t.Errorf("working directory = %q, want %q", rel.Dir, paths.ConfigDir)
		}
		if got := host.command(t, "abs").Path; got != abs {
			t.Errorf("program = %q, want %q as it is", got, abs)
		}

		for name, want := range map[string]string{
			"CAGO_HOOK":          "boot",
			"CAGO_HOOK_NAME":     "rel",
			"CAGO_VM":            "work",
			"CAGO_FIRST_BOOT":    "0",
			"CAGO_VM_CPUS":       "3",
			"CAGO_VM_MEMORY":     "6GiB",
			"CAGO_VM_DISK":       "40GiB",
			"CAGO_EXE":           cfg.Executable,
			"CAGO_HOME":          h.home,
			"CAGO_VM_CONFIG_DIR": paths.ConfigDir,
			"CAGO_VM_DATA_DIR":   paths.DataDir,
			"CAGO_VM_LOG_DIR":    paths.Logs,
			"CAGO_GUEST_USER":    "cago",
			"CAGO_GUEST_HOME":    "/home/cago",
			"KEEP":               "kept",
			"=C:":                "C:\\dir",
		} {
			if got, ok := env(rel, name); !ok || got != want {
				t.Errorf("%s = %q (set %v), want %q", name, got, ok, want)
			}
		}
		if _, ok := env(rel, "CAGO_STOP_REASON"); ok {
			t.Error("CAGO_STOP_REASON is set for a boot hook")
		}
		// The agent's value is replaced, not added to.
		if n := countEnv(rel, "CAGO_VM"); n != 1 {
			t.Errorf("CAGO_VM is set %d times, want once", n)
		}
		if _, stale := env(rel, "cago_hook"); stale == (runtime.GOOS == "windows") {
			t.Errorf("environment %q: want cago_hook replaced by CAGO_HOOK exactly on Windows, where names ignore case", rel.Env)
		}
	})
}

func TestGuestHookEnvironment(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.markFirstBoot()
		h.writeHooks("version: 1\nfirst-boot:\n  - name: genv\n    guest: |\n" +
			"      echo \"[$CAGO_HOOK|$CAGO_HOOK_NAME|$CAGO_VM|$CAGO_FIRST_BOOT|$CAGO_VM_CPUS|$CAGO_VM_MEMORY|$CAGO_VM_DISK]\"\n" +
			"      echo \"[$CAGO_EXE|$CAGO_HOME|$CAGO_GUEST_USER|$KEEP]\"\n" +
			"      echo \"$CAGO_HOOK_MESSAGE\"\n" +
			"      pwd\n")
		cfg := h.config()
		cfg.Spec = vm.DefaultSpec()
		cfg.Executable = filepath.Join(h.home, "cago.exe")
		cfg.HostEnv = []string{"KEEP=kept"}
		h.start(cfg)
		h.waitState(vm.Running)

		log := h.hooksLog()
		for _, want := range []string{
			"[first-boot|genv|work|1|2|4GiB|20GiB]\n",
			// Only the variables that every hook has (hooks.md §7).
			"[|||]\n",
			"/home/cago\n",
		} {
			if !strings.Contains(log, want) {
				t.Errorf("hooks.log:\n%s\nwant it to contain %q", log, want)
			}
		}
		message := regexp.MustCompile(`(?m)^/tmp/cago-hook-message-[0-9a-f]{16}$`).FindString(log)
		if message == "" {
			t.Fatalf("hooks.log:\n%s\nwant the path of the message file in /tmp", log)
		}
		var out strings.Builder
		status, err := h.guestShell().Exec(context.Background(), "cat "+vm.ShellQuote([]string{message}), guestssh.Options{Stdout: &out, Stderr: &out})
		if err != nil || status.Code == 0 {
			t.Errorf("cat %s = %+v, %v (%q); want it to fail, the file being gone", message, status, err, out.String())
		}
	})
}

func TestFirstBootHooksRunOnceBeforeTheBootHooks(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.markFirstBoot()
		h.writeHooks("version: 1\n" +
			"first-boot:\n  - name: install\n    host: [\"hooks/install\"]\n" +
			"boot:\n  - name: each\n    host: [\"hooks/each\"]\n")
		programs := map[string]hostProgram{"install": exits(0, ""), "each": exits(0, "")}
		cfg, host := withHost(h.config(), programs)
		release := h.startGatedWith(cfg)
		sub := h.subscribe()
		release()

		if got, want := hooksUntilRunning(sub), []string{"install", "each"}; !slices.Equal(got, want) {
			t.Errorf("hooks reported = %q, want %q", got, want)
		}
		if got, want := host.ran(), []string{"install", "each"}; !slices.Equal(got, want) {
			t.Errorf("programs run = %q, want %q", got, want)
		}
		if v, _ := env(host.command(t, "each"), "CAGO_FIRST_BOOT"); v != "1" {
			t.Errorf("CAGO_FIRST_BOOT of the first boot = %q, want 1", v)
		}
		if h.firstBootPending() {
			t.Error("the first-boot marker is still there after the first-boot hooks succeeded")
		}
		if err := h.client.Stop(context.Background()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if err := h.wait(); err != nil {
			t.Fatalf("Run = %v", err)
		}

		next := h.again()
		cfg, host = withHost(next.config(), programs)
		next.start(cfg)
		next.waitState(vm.Running)
		if got, want := host.ran(), []string{"each"}; !slices.Equal(got, want) {
			t.Errorf("programs run at the next start = %q, want %q", got, want)
		}
		if v, _ := env(host.command(t, "each"), "CAGO_FIRST_BOOT"); v != "0" {
			t.Errorf("CAGO_FIRST_BOOT of the next boot = %q, want 0", v)
		}
	})
}

func TestFailedFirstBootHookKeepsTheMarker(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.markFirstBoot()
		h.writeHooks("version: 1\n" +
			"first-boot:\n  - name: install\n    host: [\"hooks/install\"]\n" +
			"boot:\n  - name: each\n    host: [\"hooks/each\"]\n")
		cfg, host := withHost(h.config(), map[string]hostProgram{"install": exits(1, "no network"), "each": exits(0, "")})
		h.start(cfg)
		err := h.waitWithin(time.Hour)
		if want := "hook install (first-boot) failed with exit status 1: no network"; errText(err) != want {
			t.Errorf("Run = %v, want %q", err, want)
		}
		if !h.firstBootPending() {
			t.Error("the first-boot marker is gone after a first-boot hook failed")
		}
		if got, want := host.ran(), []string{"install"}; !slices.Equal(got, want) {
			t.Errorf("programs run = %q, want %q", got, want)
		}
	})
}

func TestFailedBootHookAfterTheFirstBootKeepsItDone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.markFirstBoot()
		h.writeHooks("version: 1\n" +
			"first-boot:\n  - name: install\n    host: [\"hooks/install\"]\n" +
			"boot:\n  - name: each\n    host: [\"hooks/each\"]\n")
		cfg, _ := withHost(h.config(), map[string]hostProgram{"install": exits(0, ""), "each": exits(1, "")})
		h.start(cfg)
		if err := h.waitWithin(time.Hour); err == nil {
			t.Fatal("Run = nil, want the failure of the boot hook")
		}
		if h.firstBootPending() {
			t.Error("the first-boot marker is still there although the first-boot hooks succeeded")
		}
	})
}

func TestFirstBootWithoutFirstBootHooksClearsTheMarker(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil) // no hooks.yaml at all
		h.markFirstBoot()
		h.boot()
		if h.firstBootPending() {
			t.Error("the first-boot marker is still there")
		}
	})
}

func TestGuestHookTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		// The hook writes its message file, which is to be removed
		// although the hook did not end.
		h.writeHooks("version: 1\nboot:\n  - name: slow\n    timeout: 1m\n    guest: |\n" +
			"      echo late > \"$CAGO_HOOK_MESSAGE\"\n      sleep infinity\n")
		h.start(h.config())
		start := time.Now()
		err := h.waitWithin(time.Hour)

		if want := "hook slow (boot) did not finish within 1m0s"; errText(err) != want {
			t.Errorf("Run = %v, want %q", err, want)
		}
		if ids := messageIDs(err); !slices.Equal(ids, []string{"agent.hookTimeout"}) {
			t.Errorf("message IDs = %v, want agent.hookTimeout", ids)
		}
		if d := time.Since(start); d < time.Minute || d > time.Minute+10*time.Second {
			t.Errorf("Run returned after %v, want about 1m", d)
		}
		// The message file is removed on a connection of its own.
		message := regexp.MustCompile(`CAGO_HOOK_MESSAGE='(/tmp/cago-hook-message-[0-9a-f]{16})'`)
		var path string
		for _, c := range h.guestCommands() {
			if m := message.FindStringSubmatch(c); m != nil {
				path = m[1]
			}
		}
		if path == "" || !slices.Contains(h.guestCommands(), "rm -f '"+path+"'") {
			t.Errorf("guest commands = %q, want the message file removed", h.guestCommands())
		}
	})
}

func TestStopDuringABootHookEndsIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		// The stop ends the hook, whose message file stays in the guest
		// rather than delaying the stop (hooks.md §5); checked below.
		h.leavesGuestMessages()
		h.markFirstBoot()
		const script = "echo stopped > \"$CAGO_HOOK_MESSAGE\"\nsleep infinity\n"
		h.writeHooks("version: 1\n" +
			"first-boot:\n  - name: install\n    guest: " + yamlQuote(script) + "\n" +
			"pre-stop:\n  - name: before\n    host: [\"hooks/before\"]\n" +
			"post-stop:\n  - name: after\n    host: [\"hooks/after\"]\n")
		cfg, host := withHost(h.config(), map[string]hostProgram{"before": exits(0, ""), "after": exits(0, "")})
		h.start(cfg)
		h.waitState(vm.Starting)
		synctest.Wait() // the first-boot hook runs
		if !h.ranGuest(script) {
			t.Fatalf("guest commands = %q, want the first-boot hook running", h.guestCommands())
		}
		start := time.Now()
		if err := h.client.Stop(context.Background()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if err := h.wait(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		if d := time.Since(start); d > 10*time.Second {
			t.Errorf("Run returned %v after Stop", d)
		}
		if !h.firstBootPending() {
			t.Error("the first-boot marker is gone after the first-boot hook was ended")
		}
		// Not running yet: no pre-stop, but post-stop (hooks.md §2).
		if got, want := host.ran(), []string{"after"}; !slices.Equal(got, want) {
			t.Errorf("programs run = %q, want %q", got, want)
		}
		var left []string
		for _, f := range h.machine.Files("/tmp") {
			if strings.HasPrefix(f, "/tmp/cago-hook-message-") {
				left = append(left, f)
			}
		}
		if len(left) != 1 {
			t.Errorf("message files in the guest's /tmp = %q, want the one of the ended hook", left)
		}
	})
}

func TestReadyHooksRunInTheBackgroundUntilTheStop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.writeHooks("version: 1\n" +
			"ready:\n  - name: notify\n    host: [\"hooks/notify\"]\n" +
			"pre-stop:\n  - name: before\n    host: [\"hooks/before\"]\n")
		cancelled := make(chan struct{})
		var readyEndedFirst bool
		cfg, host := withHost(h.config(), map[string]hostProgram{
			"notify": waits(cancelled),
			"before": func(context.Context, agent.HostCommand) int {
				select {
				case <-cancelled:
					readyEndedFirst = true
				default:
				}
				return 0
			},
		})
		h.start(cfg)
		h.waitState(vm.Running)
		synctest.Wait()
		if got, want := host.ran(), []string{"notify"}; !slices.Equal(got, want) {
			t.Fatalf("programs run once running = %q, want %q", got, want)
		}
		if v, _ := env(host.command(t, "notify"), "CAGO_HOOK"); v != "ready" {
			t.Errorf("CAGO_HOOK = %q, want ready", v)
		}

		if err := h.client.Stop(context.Background()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if err := h.wait(); err != nil {
			t.Errorf("Run = %v, want nil: a ready hook cannot fail the virtual machine", err)
		}
		select {
		case <-cancelled:
		default:
			t.Error("the ready hook was not ended")
		}
		if !readyEndedFirst {
			t.Error("the ready hook still ran when the pre-stop hooks began")
		}
	})
}

func TestFailingReadyHookIsOnlyLogged(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.writeHooks("version: 1\nready:\n" +
			"  - name: one\n    host: [\"hooks/one\"]\n" +
			"  - name: two\n    host: [\"hooks/two\"]\n")
		cfg, host := withHost(h.config(), map[string]hostProgram{"one": blocks(t, 7, "not blocking"), "two": exits(0, "")})
		h.start(cfg)
		h.waitState(vm.Running)
		synctest.Wait()

		if s, err := h.client.Status(context.Background()); err != nil || s.State != vm.Running || s.Err != nil {
			t.Errorf("Status = %+v, %v; want running without an error", s, err)
		}
		if got, want := host.ran(), []string{"one"}; !slices.Equal(got, want) {
			t.Errorf("programs run = %q, want %q", got, want)
		}
		if log := h.hooksLog(); !strings.Contains(log, "ready one: failed: hook one (ready) failed with exit status 7; message: not blocking\n") {
			t.Errorf("hooks.log:\n%s\nwant the failure and the message of hook one", log)
		}
	})
}

func TestPreStopHooksRunOnARequestedStopWithTheGuestStillThere(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.writeHooks("version: 1\npre-stop:\n" +
			"  - name: flush\n    guest: echo flushing\n" +
			"  - name: before\n    host: [\"hooks/before\"]\n")
		var mounts []string
		var state vm.State
		cfg, host := withHost(h.config(), map[string]hostProgram{
			"before": func(context.Context, agent.HostCommand) int {
				mounts = h.machine.Mounts()
				s, _ := h.client.Status(context.Background())
				state = s.State
				return 0
			},
		})
		h.start(cfg)
		h.waitState(vm.Running)
		dir := t.TempDir()
		if _, err := h.client.EnsureMount(context.Background(), dir); err != nil {
			t.Fatalf("EnsureMount: %v", err)
		}

		if err := h.client.Stop(context.Background()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if err := h.wait(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		if got, want := host.ran(), []string{"before"}; !slices.Equal(got, want) {
			t.Errorf("programs run = %q, want %q", got, want)
		}
		if !h.ranGuest("echo flushing") {
			t.Errorf("guest commands = %q, want the guest pre-stop hook", h.guestCommands())
		}
		if len(mounts) != 1 {
			t.Errorf("mounts during pre-stop = %q, want the mount still there", mounts)
		}
		if state != vm.Stopping {
			t.Errorf("state during pre-stop = %v, want %v", state, vm.Stopping)
		}
	})
}

func TestPreStopHooksDoNotRunWhenTheGuestPowersOff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.writeHooks("version: 1\npre-stop:\n  - name: before\n    host: [\"hooks/before\"]\n")
		cfg, host := withHost(h.config(), map[string]hostProgram{"before": exits(0, "")})
		h.start(cfg)
		h.waitState(vm.Running)
		_, _ = h.guestShell().Exec(context.Background(), "sudo poweroff", guestssh.Options{})
		if err := h.waitWithin(time.Hour); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		if ran := host.ran(); len(ran) != 0 {
			t.Errorf("programs run = %q, want none", ran)
		}
	})
}

func TestPreStopHooksShareTheirBudget(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.writeHooks("version: 1\npre-stop:\n" +
			"  - name: quick\n    host: [\"hooks/quick\"]\n" +
			"  - name: slow\n    host: [\"hooks/slow\"]\n" +
			"  - name: never\n    host: [\"hooks/never\"]\n")
		cancelled := make(chan struct{})
		cfg, host := withHost(h.config(), map[string]hostProgram{
			"quick": func(ctx context.Context, _ agent.HostCommand) int {
				<-time.After(5 * time.Second) // on the fake clock of the bubble
				return 0
			},
			"slow":  waits(cancelled),
			"never": exits(0, ""),
		})
		h.start(cfg)
		h.waitState(vm.Running)

		start := time.Now()
		if err := h.client.Stop(context.Background()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if err := h.wait(); err != nil {
			t.Errorf("Run = %v, want nil: the stop goes on", err)
		}
		// 15 s for all of them: slow is ended 10 s after it started,
		// although its own timeout is 15 s.
		if d := time.Since(start); d < vm.StopHookBudget || d > vm.StopHookBudget+5*time.Second {
			t.Errorf("Run returned %v after Stop, want about %v", d, vm.StopHookBudget)
		}
		if got, want := host.ran(), []string{"quick", "slow"}; !slices.Equal(got, want) {
			t.Errorf("programs run = %q, want %q", got, want)
		}
		// The time slow actually had, what the budget left of it.
		if log := h.hooksLog(); !strings.Contains(log, "pre-stop slow: failed: hook slow (pre-stop) did not finish within 10s\n") {
			t.Errorf("hooks.log:\n%s\nwant slow's timeout after 10s", log)
		}
		if s := h.loadState(); s.State != vm.Stopped || s.Err != nil {
			t.Errorf("state.json = %+v, want stopped without an error", s)
		}
	})
}

func TestPostStopHooks(t *testing.T) {
	t.Parallel()
	crash := errors.New("triple fault")
	for _, tc := range []struct {
		name    string
		hooks   string
		machine func(*agenttest.Config)
		end     func(*harness) // ends the virtual machine; nil: the boot fails
		// starting makes end act while the boot waits for SSH, rather than
		// once the virtual machine is running.
		starting    bool
		stopTimeout time.Duration
		// machineRuns: the machine still runs when post-stop does, because
		// teardown gave up on it.
		machineRuns bool
		wantReason  string
		wantError   string // contained in CAGO_ERROR; "" for none
		wantStates  []vm.StateChanged
	}{
		{
			name: "requested", end: func(h *harness) { _ = h.client.Stop(context.Background()) },
			wantReason: "requested",
			wantStates: []vm.StateChanged{{From: vm.Running, To: vm.Stopping}, {From: vm.Stopping, To: vm.Stopped}},
		},
		{
			name: "guest power-off",
			end: func(h *harness) {
				_, _ = h.guestShell().Exec(context.Background(), "sudo poweroff", guestssh.Options{})
			},
			wantReason: "guest-shutdown",
			// Stopping while the post-stop hooks run.
			wantStates: []vm.StateChanged{{From: vm.Running, To: vm.Stopping}, {From: vm.Stopping, To: vm.Stopped}},
		},
		{
			name: "stop during boot", machine: func(c *agenttest.Config) { c.BootDelay = time.Hour }, starting: true,
			end:        func(h *harness) { _ = h.client.Stop(context.Background()) },
			wantReason: "requested",
		},
		{
			name: "stop timed out", machine: func(c *agenttest.Config) { c.ShutdownDelay = time.Hour },
			stopTimeout: time.Minute, machineRuns: true,
			end:        func(h *harness) { _ = h.client.Stop(context.Background()) },
			wantReason: "failed", wantError: "stop the virtual machine",
		},
		{
			name: "crash", end: func(h *harness) { h.machine.Crash(crash) },
			wantReason: "failed", wantError: crash.Error(),
		},
		{
			name: "failed boot", machine: func(c *agenttest.Config) { c.CloudInitResult = agenttest.CloudInitError },
			wantReason: "failed", wantError: "cloud-init failed",
		},
		{
			name: "blocked start", hooks: "pre-start:\n  - name: check\n    host: [\"hooks/check\"]\n",
			wantReason: "failed", wantError: "hook check (pre-start) failed with exit status 1",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, tc.machine)
				h.writeHooks("version: 1\n" + tc.hooks + "post-stop:\n  - name: after\n    host: [\"hooks/after\"]\n")
				var status agentStatus
				cfg, host := withHost(h.config(), map[string]hostProgram{
					"check": exits(1, ""),
					"after": func(context.Context, agent.HostCommand) int {
						status = h.status()
						return 0
					},
				})
				cfg.StopTimeout = tc.stopTimeout
				h.start(cfg)
				var sub *api.Subscription
				switch {
				case tc.end != nil && tc.starting:
					h.waitState(vm.Starting)
					synctest.Wait() // the boot waits for SSH
					tc.end(h)
				case tc.end != nil:
					h.waitState(vm.Running)
					sub = h.subscribe()
					tc.end(h)
				}
				err := h.waitWithin(time.Hour)
				if (err != nil) != (tc.wantError != "") {
					t.Errorf("Run = %v", err)
				}

				after := host.command(t, "after")
				reason, _ := env(after, "CAGO_STOP_REASON")
				text, ok := env(after, "CAGO_ERROR")
				if reason != tc.wantReason || !ok || (tc.wantError == "") != (text == "") || !strings.Contains(text, tc.wantError) {
					t.Errorf("CAGO_STOP_REASON = %q, CAGO_ERROR = %q (set %v); want %q and an error containing %q",
						reason, text, ok, tc.wantReason, tc.wantError)
				}
				if err != nil && text != err.Error() {
					t.Errorf("CAGO_ERROR = %q, want the failure %q", text, err.Error())
				}
				// Still this agent's, stopping: before the virtual machine
				// is stopped.
				if status.state != vm.Stopping || status.recorded.State != vm.Stopping || status.recorded.PID != agentPID {
					t.Errorf("during post-stop: state %v, state.json %+v; want stopping, recorded with the agent", status.state, status.recorded)
				}
				select {
				case <-h.machine.Done():
					if tc.machineRuns {
						t.Error("the machine has exited, want it still running")
					}
				default:
					if tc.name != "blocked start" && !tc.machineRuns {
						t.Error("post-stop ran, but the machine is still running")
					}
				}
				if tc.wantStates != nil {
					if got := stateChanges(collect(sub)); !slices.Equal(got, tc.wantStates) {
						t.Errorf("state changes = %+v, want %+v", got, tc.wantStates)
					}
				}
				if tc.machineRuns {
					<-h.machine.Done() // the stand-in's shutdown goes on
				}
			})
		})
	}
}

// agentStatus is what a hook saw of the agent.
type agentStatus struct {
	state    vm.State    // reported by the agent
	recorded store.State // in state.json
}

// status returns the agent's state as clients see it.
func (h *harness) status() agentStatus {
	s, err := h.client.Status(context.Background())
	if err != nil {
		h.t.Errorf("Status: %v", err)
	}
	return agentStatus{state: s.State, recorded: h.loadState()}
}

func TestWhatHostHooksLeaveRunningEndsWhenTheVMHasStopped(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.writeHooks("version: 1\n" +
			"pre-start:\n  - name: tunnel\n    host: [\"hooks/tunnel\"]\n" +
			"ready:\n  - name: daemon\n    host: [\"hooks/daemon\"]\n" +
			"post-stop:\n  - name: after\n    host: [\"hooks/after\"]\n")
		tunnel, daemon := &leftover{}, &leftover{}
		var closedDuringPostStop int
		cfg, host := withHost(h.config(), map[string]hostProgram{
			"tunnel": exits(0, ""),
			"daemon": exits(0, ""),
			"after": func(context.Context, agent.HostCommand) int {
				closedDuringPostStop = tunnel.closes() + daemon.closes()
				return 0
			},
		})
		host.leaves = map[string]*leftover{"tunnel": tunnel, "daemon": daemon}
		h.start(cfg)
		h.waitState(vm.Running)
		synctest.Wait() // the ready hook has run
		if tunnel.closes() != 0 || daemon.closes() != 0 {
			t.Errorf("closes while running: tunnel %d, daemon %d; want what the hooks left to keep running", tunnel.closes(), daemon.closes())
		}

		if err := h.client.Stop(context.Background()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if err := h.wait(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		if closedDuringPostStop != 0 {
			t.Error("what the hooks left was ended before the post-stop hooks")
		}
		if tunnel.closes() != 1 || daemon.closes() != 1 {
			t.Errorf("closes after Run: tunnel %d, daemon %d; want 1 each", tunnel.closes(), daemon.closes())
		}
	})
}

func TestGuestHookWhoseConnectionDrops(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.writeHooks("version: 1\nboot:\n  - name: slow\n    guest: sleep infinity\n")
		f := h.startFreezing()
		synctest.Wait() // the boot hook runs
		if !h.ranGuest("sleep infinity") {
			t.Fatalf("guest commands = %q, want the boot hook running", h.guestCommands())
		}
		f.drop() // the connections break; the machine keeps running

		err := h.waitWithin(time.Hour)
		if !strings.HasPrefix(errText(err), "hook slow (boot) lost the connection to the guest: ") {
			t.Errorf("Run = %v, want the hook's connection lost", err)
		}
		if ids := messageIDs(err); !slices.Equal(ids, []string{"agent.hookConnLost"}) {
			t.Errorf("message IDs = %v, want agent.hookConnLost", ids)
		}
		if s := h.loadState(); s.State != vm.Stopped || errText(s.Err) != errText(err) {
			t.Errorf("state.json = %+v, want stopped with %v", s, err)
		}
	})
}

func TestGuestHookWithErrexitEndingInExitZeroSucceeds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		const script = "set -e\necho \"$CAGO_HOOK_NAME\"\nexit 0\n"
		h.writeHooks("version: 1\nboot:\n  - name: strict\n    guest: |\n      set -e\n      echo \"$CAGO_HOOK_NAME\"\n      exit 0\n")
		h.start(h.config())
		h.waitState(vm.Running)

		// The script runs in a non-login bash that the login shell execs
		// into: nothing runs after it, such as ~/.bash_logout.
		if !h.ranGuest(script) {
			t.Errorf("guest commands = %q, want the hook as ...%s", h.guestCommands(), guestHookCommand(script))
		}
		if log := h.hooksLog(); !strings.Contains(log, "strict\n") || !strings.Contains(log, "boot strict: ok\n") {
			t.Errorf("hooks.log:\n%s\nwant the hook's output and its success", log)
		}
	})
}
