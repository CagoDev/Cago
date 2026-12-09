package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

// stdio holds the standard files of a test run: regular files in a
// temporary directory, so that what Run writes can be read back.
type stdio struct {
	in, out, err *os.File
}

func newStdio(t *testing.T) stdio {
	t.Helper()
	dir := t.TempDir()
	open := func(name string) *os.File {
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	return stdio{in: open("stdin"), out: open("stdout"), err: open("stderr")}
}

// read returns what was written to f.
func read(t *testing.T, f *os.File) string {
	t.Helper()
	b, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// testEnv returns an Env for args on s, in which the files in terminals
// count as terminals.
func testEnv(s stdio, args []string, terminals ...*os.File) Env {
	return Env{
		Args:   args,
		Stdin:  s.in,
		Stdout: s.out,
		Stderr: s.err,
		Getwd:  func() (string, error) { return `E:\work`, nil },
		IsTerminal: func(f *os.File) bool {
			for _, t := range terminals {
				if f == t {
					return true
				}
			}
			return false
		},
		NewTerminal: func() *app.Terminal { return &app.Terminal{Type: "xterm-256color"} },
		RunTUI:      func(context.Context) error { return nil },
		Localizer:   l10n.New(),
	}
}

func TestRunHelpPrintsTheUsageToStdout(t *testing.T) {
	t.Parallel()
	s := newStdio(t)
	if code := Run(t.Context(), testEnv(s, []string{"--help"})); code != 0 {
		t.Errorf("Run(--help) = %d, want 0", code)
	}
	if out := read(t, s.out); !strings.Contains(out, "cago -d <name> -- <command>") {
		t.Errorf("stdout = %q, want the usage", out)
	}
	if errOut := read(t, s.err); errOut != "" {
		t.Errorf("stderr = %q, want nothing", errOut)
	}
}

func TestRunWithoutArgumentsOpensTheTUIOnATerminal(t *testing.T) {
	t.Parallel()
	s := newStdio(t)
	env := testEnv(s, nil, s.in, s.out)
	ran := false
	env.RunTUI = func(context.Context) error { ran = true; return nil }
	if code := Run(t.Context(), env); code != 0 || !ran {
		t.Errorf("Run() = %d, TUI ran = %v; want 0, true", code, ran)
	}
}

func TestRunWithoutArgumentsOffATerminalPrintsTheUsage(t *testing.T) {
	t.Parallel()
	for _, terminal := range []func(stdio) []*os.File{
		func(s stdio) []*os.File { return nil },
		func(s stdio) []*os.File { return []*os.File{s.in} },
		func(s stdio) []*os.File { return []*os.File{s.out} },
	} {
		s := newStdio(t)
		env := testEnv(s, nil, terminal(s)...)
		ran := false
		env.RunTUI = func(context.Context) error { ran = true; return nil }
		if code := Run(t.Context(), env); code != 2 || ran {
			t.Errorf("Run() = %d, TUI ran = %v; want 2, false", code, ran)
		}
		if errOut := read(t, s.err); !strings.Contains(errOut, "Usage:") {
			t.Errorf("stderr = %q, want the usage", errOut)
		}
		if out := read(t, s.out); out != "" {
			t.Errorf("stdout = %q, want nothing", out)
		}
	}
}

func TestRunReportsATUIFailure(t *testing.T) {
	t.Parallel()
	s := newStdio(t)
	env := testEnv(s, nil, s.in, s.out)
	env.RunTUI = func(context.Context) error { return errors.New("console lost") }
	if code := Run(t.Context(), env); code != vm.ExitCagoError {
		t.Errorf("Run() = %d, want %d", code, vm.ExitCagoError)
	}
	if errOut := read(t, s.err); errOut != "cago: console lost\n" {
		t.Errorf("stderr = %q, want %q", errOut, "cago: console lost\n")
	}
}

func TestRunRejectsAMisusedCommandLine(t *testing.T) {
	t.Parallel()
	s := newStdio(t)
	if code := Run(t.Context(), testEnv(s, []string{"-x"}, s.in, s.out)); code != vm.ExitCagoError {
		t.Errorf("Run(-x) = %d, want %d", code, vm.ExitCagoError)
	}
	errOut := read(t, s.err)
	if !strings.HasPrefix(errOut, "cago: unknown option -x\n") || !strings.Contains(errOut, "cago --help") {
		t.Errorf("stderr = %q, want the mistake and a hint to cago --help", errOut)
	}
}

func TestRunRejectsAnInvalidName(t *testing.T) {
	t.Parallel()
	s := newStdio(t)
	if code := Run(t.Context(), testEnv(s, []string{"-d", "Work"})); code != vm.ExitCagoError {
		t.Errorf("Run(-d Work) = %d, want %d", code, vm.ExitCagoError)
	}
	if errOut := read(t, s.err); !strings.HasPrefix(errOut, "cago: invalid virtual machine name") {
		t.Errorf("stderr = %q, want it to report the invalid name", errOut)
	}
}

// recorder stands in for the sessions of app.Service, recording the last
// call and answering with result and err.
type recorder struct {
	called bool
	name   vm.Name
	argv   []string
	opts   app.SessionOptions
	result app.SessionResult
	err    error
}

func (r *recorder) sessions() sessions {
	return sessions{
		enter: func(ctx context.Context, name vm.Name, opts app.SessionOptions) (app.SessionResult, error) {
			r.called, r.name, r.opts = true, name, opts
			return r.result, r.err
		},
		exec: func(ctx context.Context, name vm.Name, argv []string, opts app.SessionOptions) (app.SessionResult, error) {
			r.called, r.name, r.argv, r.opts = true, name, argv, opts
			return r.result, r.err
		},
	}
}

func TestRunExecRunsTheCommandInTheCurrentDirectory(t *testing.T) {
	t.Parallel()
	s := newStdio(t)
	rec := &recorder{result: app.SessionResult{ExitCode: 3}}
	code := run(t.Context(), testEnv(s, []string{"-d", "work", "--", "npm", "test"}), rec.sessions())
	if code != 3 {
		t.Errorf("run() = %d, want the command's exit code 3", code)
	}
	if rec.name.String() != "work" || !slices.Equal(rec.argv, []string{"npm", "test"}) {
		t.Errorf("Exec(%q, %q), want Exec(work, [npm test])", rec.name, rec.argv)
	}
	if rec.opts.HostDir != `E:\work` {
		t.Errorf("HostDir = %q, want the current directory", rec.opts.HostDir)
	}
	if rec.opts.Stdout != s.out || rec.opts.Stderr != s.err {
		t.Errorf("Stdout, Stderr = %v, %v; want the process's", rec.opts.Stdout, rec.opts.Stderr)
	}
}

func TestRunExecUsesAPTYOnlyBetweenTerminals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		desc      string
		terminals func(stdio) []*os.File
		pty       bool
	}{
		{"both terminals", func(s stdio) []*os.File { return []*os.File{s.in, s.out} }, true},
		{"stdin only", func(s stdio) []*os.File { return []*os.File{s.in} }, false},
		{"stdout only", func(s stdio) []*os.File { return []*os.File{s.out} }, false},
		{"neither", func(s stdio) []*os.File { return nil }, false},
	} {
		s := newStdio(t)
		rec := &recorder{}
		run(t.Context(), testEnv(s, []string{"-d", "work", "--", "claude"}, tc.terminals(s)...), rec.sessions())
		if got := rec.opts.Terminal != nil; got != tc.pty {
			t.Errorf("%s: PTY = %v, want %v", tc.desc, got, tc.pty)
		}
	}
}

// Stdin is passed as is, console or not: the process exits right after the
// session, so a read left pending by it is harmless, whereas wrapping the
// console would change its mode before the virtual machine boots.
func TestRunExecForwardsStdinAsIs(t *testing.T) {
	t.Parallel()
	for _, terminals := range []func(stdio) []*os.File{
		func(s stdio) []*os.File { return nil },
		func(s stdio) []*os.File { return []*os.File{s.in} },
		func(s stdio) []*os.File { return []*os.File{s.out} },
		func(s stdio) []*os.File { return []*os.File{s.in, s.out} },
	} {
		s := newStdio(t)
		rec := &recorder{}
		run(t.Context(), testEnv(s, []string{"-d", "work", "--", "cat"}, terminals(s)...), rec.sessions())
		if rec.opts.Stdin != s.in {
			t.Errorf("Stdin = %v, want the process's stdin %v", rec.opts.Stdin, s.in)
		}
	}
}

func TestRunEnterOpensAShellInTheCurrentDirectory(t *testing.T) {
	t.Parallel()
	s := newStdio(t)
	rec := &recorder{result: app.SessionResult{ExitCode: 4}}
	code := run(t.Context(), testEnv(s, []string{"-d", "work"}, s.in, s.out), rec.sessions())
	if code != 4 {
		t.Errorf("run() = %d, want the shell's exit code 4", code)
	}
	if !rec.called || rec.argv != nil || rec.name.String() != "work" {
		t.Fatalf("called = %v, name %q, argv %q; want Enter(work)", rec.called, rec.name, rec.argv)
	}
	if rec.opts.HostDir != `E:\work` || rec.opts.Terminal == nil {
		t.Errorf("HostDir = %q, Terminal = %v; want the current directory and a terminal", rec.opts.HostDir, rec.opts.Terminal)
	}
	if rec.opts.Stdin != s.in {
		t.Errorf("Stdin = %v, want the process's stdin %v", rec.opts.Stdin, s.in)
	}
	if rec.opts.Stdout != s.out || rec.opts.Stderr != s.err {
		t.Errorf("Stdout, Stderr = %v, %v; want the process's", rec.opts.Stdout, rec.opts.Stderr)
	}
}

func TestRunEnterReportsASkippedMount(t *testing.T) {
	t.Parallel()
	s := newStdio(t)
	rec := &recorder{result: app.SessionResult{MountSkipped: true}}
	run(t.Context(), testEnv(s, []string{"-d", "work"}, s.in, s.out), rec.sessions())
	want := `cago: E:\work cannot be mounted (network and device paths are not supported); the shell opens in the home directory` + "\n"
	if errOut := read(t, s.err); errOut != want {
		t.Errorf("stderr = %q, want %q", errOut, want)
	}
}

func TestRunReportsBootProgressOnStderr(t *testing.T) {
	t.Parallel()
	s := newStdio(t)
	rec := &recorder{}
	run(t.Context(), testEnv(s, []string{"-d", "work", "--", "true"}), rec.sessions())
	if rec.opts.Progress == nil {
		t.Fatal("Progress = nil, want a callback")
	}
	rec.opts.Progress(vm.Progress{Stage: vm.StageStartingVM})
	rec.opts.Progress(vm.Progress{Stage: vm.StageWaitingForSSH})
	// The stages are shown as the user reads them, not by their wire names.
	want := "cago: starting work: Starting the virtual machine\n" +
		"cago: starting work: Waiting for the virtual machine to boot\n"
	if errOut := read(t, s.err); errOut != want {
		t.Errorf("stderr = %q, want %q", errOut, want)
	}
	if out := read(t, s.out); out != "" {
		t.Errorf("stdout = %q, want nothing", out)
	}
}

func TestRunReportsTheRunningHookOnStderr(t *testing.T) {
	t.Parallel()
	s := newStdio(t)
	rec := &recorder{}
	run(t.Context(), testEnv(s, []string{"-d", "work", "--", "true"}), rec.sessions())
	rec.opts.Progress(vm.Progress{Stage: vm.StageRunningHooks, Hook: "install-node"})
	rec.opts.Progress(vm.Progress{Stage: vm.StageRunningHooks, Hook: "warm-cache"})
	// Without a name, as no agent sends it, the stage is shown like any other.
	rec.opts.Progress(vm.Progress{Stage: vm.StageRunningHooks})
	want := "cago: starting work: running hook install-node\n" +
		"cago: starting work: running hook warm-cache\n" +
		"cago: starting work: Running hooks\n"
	if errOut := read(t, s.err); errOut != want {
		t.Errorf("stderr = %q, want %q", errOut, want)
	}
}

func TestRunReportsCagoErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		desc string
		err  error
		want string // a part of the message
	}{
		{"not found", fmt.Errorf("load work: %w", app.ErrNotFound), "no such VM"},
		{"busy", fmt.Errorf("start work: %w", app.ErrBusy), "start work: virtual machine is busy"},
		{"start failure", errors.New("start work: qemu exited: no WHPX"), "start work: qemu exited: no WHPX"},
		{"network path", fmt.Errorf("mount in work: %w", vm.ErrUnsupportedPath), "mount in work: unsupported host path"},
	} {
		for _, args := range [][]string{{"-d", "work"}, {"-d", "work", "--", "ls"}} {
			s := newStdio(t)
			rec := &recorder{err: tc.err}
			code := run(t.Context(), testEnv(s, args, s.in, s.out), rec.sessions())
			if code != vm.ExitCagoError {
				t.Errorf("%s, %q: run() = %d, want %d", tc.desc, args, code, vm.ExitCagoError)
			}
			if errOut := read(t, s.err); !strings.HasPrefix(errOut, "cago: ") || !strings.Contains(errOut, tc.want) {
				t.Errorf("%s, %q: stderr = %q, want cago: ...%s...", tc.desc, args, errOut, tc.want)
			}
			if out := read(t, s.out); out != "" {
				t.Errorf("%s, %q: stdout = %q, want nothing", tc.desc, args, out)
			}
		}
	}
}

func TestRunReportsAnUnknownCurrentDirectory(t *testing.T) {
	t.Parallel()
	s := newStdio(t)
	env := testEnv(s, []string{"-d", "work", "--", "ls"})
	env.Getwd = func() (string, error) { return "", errors.New("getwd: gone") }
	rec := &recorder{}
	if code := run(t.Context(), env, rec.sessions()); code != vm.ExitCagoError || rec.called {
		t.Errorf("run() = %d, session started = %v; want %d, false", code, rec.called, vm.ExitCagoError)
	}
	if errOut := read(t, s.err); !strings.Contains(errOut, "getwd: gone") {
		t.Errorf("stderr = %q, want the reason", errOut)
	}
}

func TestRunEnterOffATerminalPassesNoTerminal(t *testing.T) {
	t.Parallel()
	s := newStdio(t)
	rec := &recorder{err: errors.New("enter: an interactive shell needs a terminal")}
	code := run(t.Context(), testEnv(s, []string{"-d", "work"}, s.out), rec.sessions())
	if !rec.called || rec.opts.Terminal != nil || rec.opts.Stdin != s.in {
		t.Errorf("Enter called = %v, Terminal = %v, Stdin = %v; want a call without a terminal and with the plain stdin", rec.called, rec.opts.Terminal, rec.opts.Stdin)
	}
	if code != vm.ExitCagoError {
		t.Errorf("run() = %d, want %d", code, vm.ExitCagoError)
	}
}

func TestRunReportsAnInterruptedSession(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"-d", "work"}, {"-d", "work", "--", "sleep", "60"}} {
		s := newStdio(t)
		ctx, cancel := context.WithCancelCause(t.Context())
		cancel(ErrInterrupted)
		rec := &recorder{err: fmt.Errorf("start work: %w", ctx.Err())}
		code := run(ctx, testEnv(s, args, s.in, s.out), rec.sessions())
		if code != 130 {
			t.Errorf("%q: run() = %d, want 130 (128+SIGINT)", args, code)
		}
		if errOut := read(t, s.err); errOut != "cago: interrupted\n" {
			t.Errorf("%q: stderr = %q, want %q", args, errOut, "cago: interrupted\n")
		}
		if out := read(t, s.out); out != "" {
			t.Errorf("%q: stdout = %q, want nothing", args, out)
		}
	}
}

func TestRunReportsAnotherCancellationAsACagoError(t *testing.T) {
	t.Parallel()
	s := newStdio(t)
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(errors.New("shutting down"))
	rec := &recorder{err: fmt.Errorf("start work: %w", ctx.Err())}
	code := run(ctx, testEnv(s, []string{"-d", "work", "--", "ls"}), rec.sessions())
	if code != vm.ExitCagoError {
		t.Errorf("run() = %d, want %d", code, vm.ExitCagoError)
	}
	if errOut := read(t, s.err); !strings.HasPrefix(errOut, "cago: start work: context canceled") {
		t.Errorf("stderr = %q, want the error", errOut)
	}
}
