package agent_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/CagoDev/cago/internal/agent"
	"github.com/CagoDev/cago/internal/platform"
	"github.com/CagoDev/cago/internal/vm"
)

// The tests in this file run host hooks as real processes: the program of
// a hook is the test binary itself, in a helper mode. They do not run in
// synctest bubbles, which cannot wait for processes.

// hookHelperArg as the first argument makes the test binary act as a hook
// program instead of running tests.
const hookHelperArg = "agent-hook-helper"

func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == hookHelperArg {
		os.Exit(runHookHelper(os.Args[2], os.Args[3:]))
	}
	os.Exit(m.Run())
}

// runHookHelper runs the helper mode with the arguments args and returns the
// exit status.
func runHookHelper(mode string, args []string) int {
	switch mode {
	case "probe":
		// Report the working directory and the size of standard input,
		// then write a message to the only message file in the data
		// directory args[0]. The tests may not read the environment
		// (internal/archtest), so the file is found by its name.
		wd, _ := os.Getwd()
		in, _ := io.ReadAll(os.Stdin)
		fmt.Printf("cwd=%s\nstdin=%d\n", wd, len(in))
		files, _ := filepath.Glob(filepath.Join(args[0], "hook-message-*"))
		if len(files) != 1 {
			fmt.Printf("message files: %q\n", files)
			return 1
		}
		if err := os.WriteFile(files[0], []byte("probe says no\n"), 0o600); err != nil {
			fmt.Println(err)
			return 1
		}
		return 3
	case "fail":
		fmt.Fprintln(os.Stderr, "some output")
		return 5
	case "ok":
		return 0
	case "tree":
		// Start a grandchild that holds the output too, report its pid
		// and wait to be killed.
		if err := startGrandchild("sleep", true); err != nil {
			fmt.Println(err)
			return 1
		}
		return sleepLong()
	case "daemon":
		// Start a grandchild running mode args[1] with the arguments
		// args[3:], with the output if args[2] is "inherit", report its
		// pid, and exit once the test has seen the grandchild: the file
		// args[0] appears.
		if err := startGrandchild(args[1], args[2] == "inherit", args[3:]...); err != nil {
			fmt.Println(err)
			return 1
		}
		return waitForFile(args[0])
	case "breakaway":
		// Start a grandchild that leaves the hook's job, as cago -d starts
		// an agent, keeps the output and runs chatter with args; report its
		// pid and wait to be killed.
		exe, _ := os.Executable()
		p, err := platform.SpawnDetached(exe, append([]string{exe, hookHelperArg, "chatter"}, args...),
			&os.ProcAttr{Files: []*os.File{nil, os.Stdout, os.Stderr}})
		if err != nil {
			fmt.Println(err)
			return 1
		}
		fmt.Printf("pid %d\n", p.Pid)
		return sleepLong()
	case "leave":
		// Start a grandchild without the output, report its pid and exit.
		if err := startGrandchild("sleep", false); err != nil {
			fmt.Println(err)
			return 1
		}
		return 0
	case "sleep":
		return sleepLong()
	case "chatter":
		// Once the hook, this process's parent, has exited, write to the
		// output without pause for well past the agent's grace for the
		// hook's output, far more than a pipe buffers; then create the
		// file args[0] and go on writing now and then until killed. A
		// write that fails ends the process with status 1; one that blocks
		// for good keeps args[0] from appearing.
		if !waitForExit(os.Getppid()) {
			return 1
		}
		line := strings.Repeat("x", 1023) + "\n"
		for start := time.Now(); time.Since(start) < 400*time.Millisecond; {
			if _, err := os.Stdout.WriteString(line); err != nil {
				return 1
			}
		}
		if err := os.WriteFile(args[0], nil, 0o600); err != nil {
			return 1
		}
		ticker := time.NewTicker(5 * time.Millisecond)
		for range ticker.C {
			if _, err := os.Stdout.WriteString(line); err != nil {
				return 1
			}
		}
	}
	return 2
}

// startGrandchild starts the test binary in mode with args, with this
// process's output if inherit is set, and prints "pid N" for it.
func startGrandchild(mode string, inherit bool, args ...string) error {
	cmd := exec.Command(os.Args[0], append([]string{hookHelperArg, mode}, args...)...)
	if inherit {
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	fmt.Printf("pid %d\n", cmd.Process.Pid)
	return nil
}

// waitForExit waits, at most a few seconds, until the process pid has exited
// and reports whether it has. A process that cannot be opened has exited
// already.
func waitForExit(pid int) bool {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return true
	}
	defer windows.CloseHandle(h)
	ev, _ := windows.WaitForSingleObject(h, 5000)
	return ev == windows.WAIT_OBJECT_0
}

// waitForFile waits until the file path exists and returns 0, or 1 after a
// few seconds.
func waitForFile(path string) int {
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		if _, err := os.Stat(path); err == nil {
			return 0
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			return 1
		}
	}
}

// sleepLong waits far longer than any test, until the process is killed.
func sleepLong() int {
	timer := time.NewTimer(time.Hour)
	<-timer.C
	return 4
}

// installHelper makes the test binary the program hooks/helper.exe in the
// configuration directory of h's virtual machine.
func installHelper(t *testing.T, h *harness) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(h.store.VMPaths(h.name).ConfigDir, "hooks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "helper.exe")
	if err := os.Link(exe, dst); err == nil {
		return
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestHostHookProcess(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "missing.exe")
	for _, tc := range []struct {
		name    string
		program string // "" for the helper, hooks/helper.exe
		args    string // after the program, as YAML
		wantErr string // "" for a hook that succeeds; a prefix if it ends with ": "
	}{
		{"probe", "", `"probe", ` + "DATA", "hook probe (pre-start) blocked the start: probe says no"},
		{"fail", "", `"fail"`, "hook fail (pre-start) failed with exit status 5: some output"},
		{"ok", "", `"ok"`, ""},
		{"missing", missing, `"ok"`, "start hook missing (pre-start): "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, nil)
			installHelper(t, h)
			paths := h.store.VMPaths(h.name)
			program := "hooks/helper.exe"
			if tc.program != "" {
				program = tc.program
			}
			args := strings.ReplaceAll(tc.args, "DATA", yamlQuote(paths.DataDir))
			h.writeHooks(fmt.Sprintf("version: 1\npre-start:\n  - name: %s\n    host: [%s, %q, %s]\n",
				tc.name, yamlQuote(program), hookHelperArg, args))
			h.start(h.config())
			if tc.wantErr == "" {
				h.waitState(vm.Running)
				if err := h.client.Stop(context.Background()); err != nil {
					t.Fatalf("Stop: %v", err)
				}
			}
			err := h.wait()
			if prefix, ok := strings.CutSuffix(tc.wantErr, ": "); ok {
				if !strings.HasPrefix(errText(err), prefix+": ") {
					t.Errorf("Run = %v, want an error starting with %q", err, tc.wantErr)
				}
			} else if errText(err) != tc.wantErr {
				t.Errorf("Run = %v, want %q", err, tc.wantErr)
			}
			if tc.name == "probe" {
				log := h.hooksLog()
				if want := "cwd=" + paths.ConfigDir + "\nstdin=0\n"; !strings.Contains(log, want) {
					t.Errorf("hooks.log:\n%s\nwant it to contain %q", log, want)
				}
			}
		})
	}
}

// openProcess opens the process pid to wait for it. The test kills it when
// it ends, so that a failed check leaves nothing running.
func openProcess(t *testing.T, pid int) (windows.Handle, error) {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return 0, fmt.Errorf("open process %d: %w", pid, err)
	}
	t.Cleanup(func() {
		_ = windows.TerminateProcess(h, 1)
		windows.CloseHandle(h)
	})
	return h, nil
}

// checkEnds fails the test unless the process h has ended, or ends within a
// few seconds.
func checkEnds(t *testing.T, h windows.Handle) {
	t.Helper()
	if ev, err := windows.WaitForSingleObject(h, 5000); ev != windows.WAIT_OBJECT_0 {
		t.Errorf("the hook's child still runs (wait = %#x, %v)", ev, err)
	}
}

// checkRuns fails the test unless the process h is still running.
func checkRuns(t *testing.T, h windows.Handle) {
	t.Helper()
	if ev, err := windows.WaitForSingleObject(h, 0); ev != uint32(windows.WAIT_TIMEOUT) {
		t.Errorf("the hook's child has ended (wait = %#x, %v), want it running", ev, err)
	}
}

func TestBackgroundProcessesOfAHostHookLiveUntilTheVMStops(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	installHelper(t, h)
	h.writeHooks(fmt.Sprintf("version: 1\npre-start:\n  - name: leave\n    host: [\"hooks/helper.exe\", %q, \"leave\"]\n", hookHelperArg))
	h.start(h.config())
	h.waitState(vm.Running)

	m := regexp.MustCompile(`(?m)^pid (\d+)\r?$`).FindStringSubmatch(h.hooksLog())
	if m == nil {
		t.Fatalf("hooks.log:\n%s\nwant the pid of the hook's child", h.hooksLog())
	}
	pid, _ := strconv.Atoi(m[1])
	child, err := openProcess(t, pid)
	if err != nil {
		t.Fatalf("%v: the hook's child ended with the hook", err)
	}
	checkRuns(t, child)

	if err := h.client.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := h.wait(); err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
	checkEnds(t, child)
}

// pidWriter is the output of a hook that reports the pid of a process it
// started, as "pid N" on a line of its own. It opens the process as soon as
// the line is written, before the hook can go on, and then calls seen. It
// counts the lines written.
type pidWriter struct {
	t    *testing.T
	seen func()

	mu      sync.Mutex
	line    []byte
	lines   int
	process windows.Handle // the reported process, or 0
}

func (p *pidWriter) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range b {
		if c != '\n' {
			p.line = append(p.line, c)
			continue
		}
		p.lines++
		n, ok := strings.CutPrefix(strings.TrimSpace(string(p.line)), "pid ")
		p.line = p.line[:0]
		pid, err := strconv.Atoi(n)
		if !ok || err != nil || p.process != 0 {
			continue
		}
		h, err := openProcess(p.t, pid)
		if err != nil {
			p.t.Error(err)
			continue
		}
		p.process = h
		p.seen()
	}
	return len(b), nil
}

// child returns the reported process, failing the test if there is none.
func (p *pidWriter) child() windows.Handle {
	p.t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.process == 0 {
		p.t.Fatal("the hook did not report its child")
	}
	return p.process
}

// written returns how many lines have been written.
func (p *pidWriter) written() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lines
}

// helperCommand returns the command that runs the test binary in mode with
// args.
func helperCommand(t *testing.T, out io.Writer, mode string, args ...string) agent.HostCommand {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return agent.HostCommand{Path: exe, Args: append([]string{hookHelperArg, mode}, args...), Dir: t.TempDir(), Output: out}
}

func TestEndingAHostHookEndsItsWholeTree(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Ended as soon as it has started its child, as by a timeout or a stop.
	out := &pidWriter{t: t, seen: cancel}
	status, leftovers, err := agent.RunProcess(ctx, helperCommand(t, out, "tree"))
	if !errors.Is(err, context.Canceled) || leftovers != nil {
		t.Errorf("RunProcess = %d, %v, %v; want the context's error and nothing left", status, leftovers, err)
	}
	checkEnds(t, out.child())
}

// goAhead returns a file name in a new directory and a function that creates
// the file.
func goAhead(t *testing.T) (path string, create func()) {
	path = filepath.Join(t.TempDir(), "go-ahead")
	return path, func() {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Error(err)
		}
	}
}

func TestWhatAHostHookLeavesRunningEndsWhenReleased(t *testing.T) {
	t.Parallel()
	path, create := goAhead(t)
	out := &pidWriter{t: t, seen: create}
	status, leftovers, err := agent.RunProcess(context.Background(), helperCommand(t, out, "daemon", path, "sleep", "quiet"))
	if err != nil || status != 0 || leftovers == nil {
		t.Fatalf("RunProcess = %d, %v, %v; want 0, the processes left, nil", status, leftovers, err)
	}
	child := out.child()
	checkRuns(t, child)
	if err := leftovers.Close(); err != nil {
		t.Errorf("close the processes left: %v", err)
	}
	checkEnds(t, child)
}

func TestWhatAHostHookLeavesCanKeepWriting(t *testing.T) {
	t.Parallel()
	path, create := goAhead(t)
	past := filepath.Join(t.TempDir(), "past")
	out := &pidWriter{t: t, seen: create}
	// The child inherits the output and goes on writing to it after the
	// hook has exited (hooks.md §5).
	start := time.Now()
	status, leftovers, err := agent.RunProcess(context.Background(),
		helperCommand(t, out, "daemon", path, "chatter", "inherit", past))
	if err != nil || status != 0 || leftovers == nil {
		t.Fatalf("RunProcess = %d, %v, %v; want 0, the processes left, nil", status, leftovers, err)
	}
	defer leftovers.Close()
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("RunProcess returned after %v, want it not to wait for the child's output", d)
	}
	checkKeepsWriting(t, out, past)
	if err := leftovers.Close(); err != nil {
		t.Errorf("close the processes left: %v", err)
	}
	checkEnds(t, out.child())
}

// checkKeepsWriting checks that the chatter reported to out, which writes
// once the hook has exited, gets past the grace for the hook's output, the
// file past appearing, and still runs, while nothing of what it writes
// reaches out after the hook.
func checkKeepsWriting(t *testing.T, out *pidWriter, past string) {
	t.Helper()
	written := out.written()
	if waitForFile(past) != 0 {
		t.Error("the child did not get past writing for 400ms")
	}
	checkRuns(t, out.child())
	if got := out.written(); got != written {
		t.Errorf("%d lines written after RunProcess returned", got-written)
	}
}

func TestWhatAnEndedHostHookLeftOutsideItsJobCanKeepWriting(t *testing.T) {
	t.Parallel()
	past := filepath.Join(t.TempDir(), "past")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The hook is ended as soon as it has started a child that left its
	// job, which keeps the output; ending the hook does not end it.
	out := &pidWriter{t: t, seen: cancel}
	start := time.Now()
	status, leftovers, err := agent.RunProcess(ctx, helperCommand(t, out, "breakaway", past))
	if !errors.Is(err, context.Canceled) || leftovers == nil {
		t.Fatalf("RunProcess = %d, %v, %v; want the context's error and the output kept for the child", status, leftovers, err)
	}
	defer leftovers.Close()
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("RunProcess returned after %v, want it not to wait for the child's output", d)
	}
	checkKeepsWriting(t, out, past)
}
