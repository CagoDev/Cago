package guestssh_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CagoDev/cago/internal/guestssh"
	"golang.org/x/crypto/ssh"
)

func TestExecRunsCommandThroughLoginShell(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		command string
		dir     string
		// want is the script bash -lc runs, split into shell words.
		want []string
	}{
		{
			name:    "home directory",
			command: `'echo' 'hi'`,
			want:    []string{"echo", "hi"},
		},
		{
			name:    "working directory",
			command: `'ls' 'a b'`,
			dir:     "/mnt/e/it's",
			want:    []string{"cd", "--", "/mnt/e/it's", "||", "exit", "125", ";", "ls", "a b"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, srv := mustConnect(t, exitWith(0))
			if _, err := c.Exec(context.Background(), tt.command, guestssh.Options{Dir: tt.dir}); err != nil {
				t.Fatalf("Exec: %v", err)
			}
			argv := shellWords(t, srv.session(0).command)
			if len(argv) != 3 || argv[0] != "bash" || argv[1] != "-lc" {
				t.Fatalf("exec argv = %q, want bash -lc <script>", argv)
			}
			if got := shellWords(t, argv[2]); !slices.Equal(got, tt.want) {
				t.Errorf("script words = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestExecKeepsStdoutAndStderrSeparate(t *testing.T) {
	t.Parallel()
	c, srv := mustConnect(t, func(ch ssh.Channel) exit {
		io.WriteString(ch, "to stdout\n")
		io.WriteString(ch.Stderr(), "to stderr\n")
		return exit{}
	})
	var stdout, stderr bytes.Buffer
	if _, err := c.Exec(context.Background(), "'prog'", guestssh.Options{Stdout: &stdout, Stderr: &stderr}); err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if got := stdout.String(); got != "to stdout\n" {
		t.Errorf("stdout = %q, want %q", got, "to stdout\n")
	}
	if got := stderr.String(); got != "to stderr\n" {
		t.Errorf("stderr = %q, want %q", got, "to stderr\n")
	}
	if events := srv.log.list(); slices.Contains(events, "pty-req") {
		t.Errorf("events = %q, want no pty-req", events)
	}
}

func TestExecForwardsStdinUntilEOF(t *testing.T) {
	t.Parallel()
	c, _ := mustConnect(t, func(ch ssh.Channel) exit {
		io.Copy(ch, ch) // cat: ends only when stdin reaches EOF
		return exit{}
	})
	var stdout bytes.Buffer
	in := strings.NewReader("line 1\nline 2\n")
	if _, err := c.Exec(context.Background(), "'cat'", guestssh.Options{Stdin: in, Stdout: &stdout}); err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if got := stdout.String(); got != "line 1\nline 2\n" {
		t.Errorf("stdout = %q, want %q", got, "line 1\nline 2\n")
	}
}

func TestExecWithoutStdinGivesEmptyInput(t *testing.T) {
	t.Parallel()
	c, _ := mustConnect(t, func(ch ssh.Channel) exit {
		n, _ := io.Copy(io.Discard, ch)
		return exit{status: int(n)}
	})
	got, err := c.Exec(context.Background(), "'cat'", guestssh.Options{})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if got != (guestssh.ExitStatus{}) {
		t.Errorf("Exec = %+v, want zero exit status", got)
	}
}

func TestExecReportsExitStatus(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		exit exit
		want guestssh.ExitStatus
	}{
		{"success", exit{status: 0}, guestssh.ExitStatus{Code: 0}},
		{"failure", exit{status: 3}, guestssh.ExitStatus{Code: 3}},
		{"command not found", exit{status: 127}, guestssh.ExitStatus{Code: 127}},
		// cd into the working directory failed (Cago's own error, §2.5).
		{"working directory unusable", exit{status: 125}, guestssh.ExitStatus{Code: 125}},
		// 128 + signal number, as in §2.5: SIGKILL is 9, SIGTERM is 15.
		{"killed", exit{signal: "KILL"}, guestssh.ExitStatus{Code: 137, Signal: "KILL"}},
		{"terminated", exit{signal: "TERM"}, guestssh.ExitStatus{Code: 143, Signal: "TERM"}},
		// Linux numbers: SIGUSR1 is 10, SIGBUS is 7.
		{"user signal 1", exit{signal: "USR1"}, guestssh.ExitStatus{Code: 138, Signal: "USR1"}},
		{"bus error", exit{signal: "BUS"}, guestssh.ExitStatus{Code: 135, Signal: "BUS"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, _ := mustConnect(t, func(ssh.Channel) exit { return tt.exit })
			got, err := c.Exec(context.Background(), "'prog'", guestssh.Options{})
			if err != nil {
				t.Fatalf("Exec: %v", err)
			}
			if got != tt.want {
				t.Errorf("Exec = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestExecFailsWithoutExitStatus(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		exit exit
	}{
		{"session ends without exit status", exit{missing: true}},
		{"connection lost", exit{dropConn: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, _ := mustConnect(t, func(ssh.Channel) exit { return tt.exit })
			got, err := c.Exec(context.Background(), "'prog'", guestssh.Options{})
			if err == nil {
				t.Fatalf("Exec = %+v, want an error", got)
			}
		})
	}
}

func TestExecStopsWhenContextIsCanceled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, srv := mustConnect(t, func(ch ssh.Channel) exit {
		cancel()
		io.Copy(io.Discard, ch) // runs until the client goes away
		return exit{}
	})
	stdin := newCancelableStdin() // never reaches EOF
	_, err := c.Exec(ctx, "'sleep' 'infinity'", guestssh.Options{Stdin: stdin})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Exec error = %v, want context.Canceled", err)
	}
	if stdin.readPending() {
		t.Error("a stdin read is still pending after Exec returned")
	}
	<-srv.done // the server has processed everything the client sent
	if events := srv.log.list(); !slices.Contains(events, "signal:INT") {
		t.Errorf("events = %q, want an INT signal request", events)
	}
}

func TestExecStopsWhenContextIsCanceledAndVMIsFrozen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		started := make(chan struct{})
		c, srv := mustConnect(t, func(ch ssh.Channel) exit {
			close(started)
			io.Copy(io.Discard, ch) // ends when the connection is gone
			return exit{}
		})
		done := make(chan error)
		go func() {
			_, err := c.Exec(ctx, "'sleep' 'infinity'", guestssh.Options{})
			done <- err
		}()
		<-started
		srv.freeze() // the VM stops reading: no reply will ever come
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("Exec error = %v, want context.Canceled", err)
		}
	})
}

func TestExecWithTerminalRequestsPtyInRawMode(t *testing.T) {
	t.Parallel()
	c, srv := mustConnect(t, exitWith(0))
	console := &fakeConsole{log: srv.log, size: size{cols: 120, rows: 40}}
	opts := guestssh.Options{Terminal: console.terminal("xterm-256color")}
	if _, err := c.Exec(context.Background(), "'vim'", opts); err != nil {
		t.Fatalf("Exec: %v", err)
	}
	got := srv.session(0)
	if got.term != "xterm-256color" || got.ptySize != (size{120, 40}) {
		t.Errorf("pty-req term %q size %+v, want %q %+v", got.term, got.ptySize, "xterm-256color", size{120, 40})
	}
	wantEvents := []string{"pty-req", "exec", "raw", "restore"}
	if events := srv.log.list(); !slices.Equal(events, wantEvents) {
		t.Errorf("events = %q, want %q", events, wantEvents)
	}
}

func TestShellStartsLoginShellInHomeDirectory(t *testing.T) {
	t.Parallel()
	c, srv := mustConnect(t, exitWith(0))
	console := &fakeConsole{log: srv.log, size: size{cols: 80, rows: 24}}
	if _, err := c.Shell(context.Background(), guestssh.Options{Terminal: console.terminal("xterm")}); err != nil {
		t.Fatalf("Shell: %v", err)
	}
	got := srv.session(0)
	if !got.shell || got.command != "" {
		t.Errorf("shell request = %v, exec command = %q; want a shell request", got.shell, got.command)
	}
	if got.term != "xterm" || got.ptySize != (size{80, 24}) {
		t.Errorf("pty-req term %q size %+v, want %q %+v", got.term, got.ptySize, "xterm", size{80, 24})
	}
	wantEvents := []string{"pty-req", "shell", "raw", "restore"}
	if events := srv.log.list(); !slices.Equal(events, wantEvents) {
		t.Errorf("events = %q, want %q", events, wantEvents)
	}
}

func TestShellStartsLoginShellInWorkingDirectory(t *testing.T) {
	t.Parallel()
	c, srv := mustConnect(t, exitWith(0))
	console := &fakeConsole{log: srv.log, size: size{cols: 80, rows: 24}}
	opts := guestssh.Options{Dir: "/mnt/e/Project/Cago_dev", Terminal: console.terminal("xterm")}
	if _, err := c.Shell(context.Background(), opts); err != nil {
		t.Fatalf("Shell: %v", err)
	}
	want := []string{"cd", "--", "/mnt/e/Project/Cago_dev", "||", "exit", "125", ";", "exec", "bash", "-l"}
	if got := shellWords(t, srv.session(0).command); !slices.Equal(got, want) {
		t.Errorf("exec command words = %q, want %q", got, want)
	}
}

func TestShellReportsExitStatus(t *testing.T) {
	t.Parallel()
	c, srv := mustConnect(t, exitWith(5))
	console := &fakeConsole{log: srv.log, size: size{cols: 80, rows: 24}}
	got, err := c.Shell(context.Background(), guestssh.Options{Terminal: console.terminal("xterm")})
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}
	if want := (guestssh.ExitStatus{Code: 5}); got != want {
		t.Errorf("Shell = %+v, want %+v", got, want)
	}
}

func TestShellRequiresTerminal(t *testing.T) {
	t.Parallel()
	c, srv := mustConnect(t, exitWith(0))
	if _, err := c.Shell(context.Background(), guestssh.Options{}); err == nil {
		t.Fatal("Shell without terminal succeeded, want an error")
	}
	if events := srv.log.list(); len(events) != 0 {
		t.Errorf("server saw %q, want no session", events)
	}
}

func TestRawModeIsNotEnteredWhenSessionCannotStart(t *testing.T) {
	t.Parallel()
	tests := []struct {
		refused    string
		wantEvents []string
	}{
		{"pty-req", nil},
		{"shell", []string{"pty-req"}},
	}
	for _, tt := range tests {
		t.Run(tt.refused, func(t *testing.T) {
			t.Parallel()
			c, srv := mustConnect(t, exitWith(0))
			srv.refuse(tt.refused)
			console := &fakeConsole{log: srv.log, size: size{cols: 80, rows: 24}}
			if _, err := c.Shell(context.Background(), guestssh.Options{Terminal: console.terminal("xterm")}); err == nil {
				t.Fatal("Shell succeeded, want an error")
			}
			if events := srv.log.list(); !slices.Equal(events, tt.wantEvents) {
				t.Errorf("events = %q, want %q", events, tt.wantEvents)
			}
		})
	}
}

func TestTerminalIsRestoredWhenConnectionIsLost(t *testing.T) {
	t.Parallel()
	c, srv := mustConnect(t, func(ssh.Channel) exit { return exit{dropConn: true} })
	console := &fakeConsole{log: srv.log, size: size{cols: 80, rows: 24}}
	if _, err := c.Shell(context.Background(), guestssh.Options{Terminal: console.terminal("xterm")}); err == nil {
		t.Fatal("Shell succeeded, want an error")
	}
	wantEvents := []string{"pty-req", "shell", "raw", "restore"}
	if events := srv.log.list(); !slices.Equal(events, wantEvents) {
		t.Errorf("events = %q, want %q", events, wantEvents)
	}
}

func TestShellEndsWhenRawModeFails(t *testing.T) {
	t.Parallel()
	c, srv := mustConnect(t, func(ch ssh.Channel) exit {
		io.Copy(io.Discard, ch) // an interactive shell: runs until the client leaves
		return exit{}
	})
	rawErr := errors.New("not a console")
	console := &fakeConsole{log: srv.log, rawErr: rawErr}
	_, err := c.Shell(context.Background(), guestssh.Options{Terminal: console.terminal("xterm")})
	if !errors.Is(err, rawErr) {
		t.Fatalf("Shell error = %v, want %v", err, rawErr)
	}
	wantEvents := []string{"pty-req", "shell"}
	if events := srv.log.list(); !slices.Equal(events, wantEvents) {
		t.Errorf("events = %q, want %q", events, wantEvents)
	}
}

func TestShellReportsFailureToRestoreTerminal(t *testing.T) {
	t.Parallel()
	c, srv := mustConnect(t, exitWith(0))
	restoreErr := errors.New("console gone")
	console := &fakeConsole{log: srv.log, size: size{cols: 80, rows: 24}, restoreErr: restoreErr}
	_, err := c.Shell(context.Background(), guestssh.Options{Terminal: console.terminal("xterm")})
	if !errors.Is(err, restoreErr) {
		t.Fatalf("Shell error = %v, want %v", err, restoreErr)
	}
}

func TestShellSendsWindowChangeOnlyWhenSizeChanges(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		c, srv := mustConnect(t, func(ssh.Channel) exit {
			<-release
			return exit{}
		})
		console := &fakeConsole{log: srv.log, size: size{cols: 80, rows: 24}}
		done := make(chan error)
		go func() {
			_, err := c.Shell(context.Background(), guestssh.Options{Terminal: console.terminal("xterm")})
			done <- err
		}()

		// Each step lasts long enough for several polls.
		const step = 10 * time.Second
		synctest.Sleep(step)
		console.setSize(size{cols: 100, rows: 30})
		synctest.Sleep(step)
		console.setSize(size{cols: 100, rows: 30})
		synctest.Sleep(step)
		console.setSize(size{cols: 90, rows: 20})
		synctest.Sleep(step)
		close(release)
		if err := <-done; err != nil {
			t.Fatalf("Shell: %v", err)
		}

		want := []size{{100, 30}, {90, 20}}
		if got := srv.session(0).windowChanges; !slices.Equal(got, want) {
			t.Errorf("window changes = %v, want %v", got, want)
		}
	})
}

func TestShellStopsPollingWhenSessionEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		c, srv := mustConnect(t, func(ssh.Channel) exit {
			<-release
			return exit{}
		})
		console := &fakeConsole{log: srv.log, size: size{cols: 80, rows: 24}}
		done := make(chan error)
		go func() {
			_, err := c.Shell(context.Background(), guestssh.Options{Terminal: console.terminal("xterm")})
			done <- err
		}()
		synctest.Sleep(10 * time.Second)
		if console.calls() < 2 {
			t.Fatalf("console size read %d times while the session ran, want polling", console.calls())
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatalf("Shell: %v", err)
		}
		before := console.calls()
		synctest.Sleep(time.Minute)
		if after := console.calls(); after != before {
			t.Errorf("console size read %d more times after the session ended", after-before)
		}
	})
}

func TestExecLeavesNoStdinReadPending(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c, _ := mustConnect(t, func(ch ssh.Channel) exit {
			buf := make([]byte, len("hello"))
			io.ReadFull(ch, buf) // the program reads one line and exits
			ch.Write(buf)
			return exit{}
		})
		stdin := newCancelableStdin("hello")
		var stdout bytes.Buffer
		if _, err := c.Exec(context.Background(), "'head' '-c5'", guestssh.Options{Stdin: stdin, Stdout: &stdout}); err != nil {
			t.Fatalf("Exec: %v", err)
		}
		if stdin.readPending() {
			t.Error("a stdin read is still pending after Exec returned")
		}
		if got := stdout.String(); got != "hello" {
			t.Errorf("stdout = %q, want %q", got, "hello")
		}
	})
}

// failingWriter fails every write, like a closed console or a broken pipe.
type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestExecEndsWhenOutputCannotBeWritten(t *testing.T) {
	t.Parallel()
	for _, stream := range []string{"stdout", "stderr"} {
		t.Run(stream, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c, _ := mustConnect(t, func(ch ssh.Channel) exit {
					out := io.Writer(ch)
					if stream == "stderr" {
						out = ch.Stderr()
					}
					chunk := bytes.Repeat([]byte("x"), 32*1024)
					for { // far more than the SSH window: blocks unless read
						if _, err := out.Write(chunk); err != nil {
							return exit{}
						}
					}
				})
				writeErr := errors.New("console closed")
				opts := guestssh.Options{Stdout: io.Discard, Stderr: io.Discard}
				if stream == "stdout" {
					opts.Stdout = failingWriter{writeErr}
				} else {
					opts.Stderr = failingWriter{writeErr}
				}
				_, err := c.Exec(context.Background(), "'yes'", opts)
				if !errors.Is(err, writeErr) {
					t.Fatalf("Exec error = %v, want %v", err, writeErr)
				}
			})
		})
	}
}

func TestExecDoesNotWaitLongForStdinThatCannotBeCanceled(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c, _ := mustConnect(t, exitWith(0))
		stdin := newCancelableStdin()
		stdin.cancelFails = true
		start := time.Now()
		if _, err := c.Exec(context.Background(), "'true'", guestssh.Options{Stdin: stdin}); err != nil {
			t.Fatalf("Exec: %v", err)
		}
		if waited := time.Since(start); waited > time.Second {
			t.Errorf("Exec returned after %v, want a short bounded wait", waited)
		}
		if !stdin.readPending() {
			t.Error("no stdin read pending; the test does not exercise an uncancelable read")
		}
		stdin.release() // the leftover read ends on its own later
	})
}
