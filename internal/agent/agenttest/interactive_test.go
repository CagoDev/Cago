package agenttest_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/CagoDev/cago/internal/agent/agenttest"
	"github.com/CagoDev/cago/internal/guestssh"
	"golang.org/x/crypto/ssh"
)

// lockedBuffer collects output that is written while the test reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// liveSession is a session whose input the test writes step by step.
type liveSession struct {
	s      *ssh.Session
	stdin  io.WriteCloser
	stdout lockedBuffer
	stderr lockedBuffer
	ended  chan error
}

// startSession opens a session, with a PTY of 80x24 if pty is set, and
// starts command in it, or a shell if command is empty.
func startSession(t *testing.T, c *ssh.Client, pty bool, command string) *liveSession {
	t.Helper()
	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	l := &liveSession{s: s, ended: make(chan error, 1)}
	if l.stdin, err = s.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	s.Stdout, s.Stderr = &l.stdout, &l.stderr
	if pty {
		if err := s.RequestPty("xterm", 24, 80, ssh.TerminalModes{}); err != nil {
			t.Fatal(err)
		}
	}
	if command == "" {
		err = s.Shell()
	} else {
		err = s.Start(command)
	}
	if err != nil {
		t.Fatal(err)
	}
	go func() { l.ended <- s.Wait() }()
	return l
}

func (l *liveSession) write(t *testing.T, input string) {
	t.Helper()
	if _, err := io.WriteString(l.stdin, input); err != nil {
		t.Fatalf("write %q: %v", input, err)
	}
}

func (l *liveSession) signal(t *testing.T, sig ssh.Signal) {
	t.Helper()
	if err := l.s.Signal(sig); err != nil {
		t.Fatalf("signal %s: %v", sig, err)
	}
}

// running reports whether the session is still running once everything
// in the bubble has settled.
func (l *liveSession) running() bool {
	synctest.Wait()
	select {
	case err := <-l.ended:
		l.ended <- err
		return false
	default:
		return true
	}
}

// end waits for the session to end and returns its exit status and signal.
func (l *liveSession) end(t *testing.T) (status int, signal string) {
	t.Helper()
	err := <-l.ended
	var exitErr *ssh.ExitError
	switch {
	case err == nil:
		return 0, ""
	case errors.As(err, &exitErr):
		return exitErr.ExitStatus(), exitErr.Signal()
	}
	t.Fatalf("session: %v", err)
	return 0, ""
}

func checkContains(t *testing.T, what, got string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Errorf("%s %q does not contain %q", what, got, w)
		}
	}
}

func TestShellWithoutPTY(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := guest(t)
		l := startSession(t, c, false, "")
		l.write(t, "echo hi\ncd /tmp\npwd\nfrobnicate\nexit 4\necho never\n")
		if status, _ := l.end(t); status != 4 {
			t.Errorf("status %d, want 4", status)
		}
		// Without a terminal, bash reads a script: no prompt, no echo, and
		// errors carry the line number.
		if got := l.stdout.String(); got != "hi\n/tmp\n" {
			t.Errorf("stdout %q, want %q", got, "hi\n/tmp\n")
		}
		checkContains(t, "stderr", l.stderr.String(), "bash: line 4: frobnicate: command not found")

		// The end of input ends the shell with the last status.
		l = startSession(t, c, false, "")
		l.write(t, "true\nfalse\n")
		l.stdin.Close()
		if status, _ := l.end(t); status != 1 {
			t.Errorf("status %d at end of input, want 1", status)
		}

		// Not being interactive, it does not ignore TERM.
		l = startSession(t, c, false, "")
		l.write(t, "true\n")
		l.signal(t, ssh.SIGTERM)
		if _, sig := l.end(t); sig != "TERM" {
			t.Errorf("signal %q after TERM, want TERM", sig)
		}
	})
}

func TestShellWithPTY(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := guest(t)
		l := startSession(t, c, true, "")
		l.write(t, "echo hi\rcd /tmp\rfrobnicate\rexit 5\r")
		if status, _ := l.end(t); status != 5 {
			t.Errorf("status %d, want 5", status)
		}
		// A terminal echoes the input; the shell prompts, reports errors
		// without line numbers and says logout when a login shell ends.
		checkContains(t, "output", l.stdout.String(),
			"cago@guest:~$ echo hi\r\nhi\r\n",
			"cago@guest:~$ cd /tmp\r\n",
			"cago@guest:/tmp$ frobnicate\r\nbash: frobnicate: command not found\r\n",
			"cago@guest:/tmp$ exit 5\r\nlogout\r\n")
		if got := l.stderr.String(); got != "" {
			t.Errorf("stderr %q, want nothing: a terminal merges the outputs", got)
		}
	})
}

func TestPTYEndOfInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := guest(t)
		// Closing the input does not end a shell on a terminal.
		l := startSession(t, c, true, "")
		l.write(t, "true\r")
		l.stdin.Close()
		if !l.running() {
			t.Error("the shell ended when its input was closed")
		}
		l.s.Close()

		// Ctrl-D at the start of a line ends it at once.
		l = startSession(t, c, true, "")
		l.write(t, "false\r\x04")
		if status, _ := l.end(t); status != 1 {
			t.Errorf("status %d after Ctrl-D, want 1", status)
		}
		checkContains(t, "output", l.stdout.String(), "logout")
	})
}

func TestPTYInterrupt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := guest(t)
		// Ctrl-C interrupts the foreground command, not the shell.
		l := startSession(t, c, true, "")
		l.write(t, "cat\r")
		if !l.running() {
			t.Fatal("the shell ended")
		}
		l.write(t, "\x03")
		if !l.running() {
			t.Fatal("Ctrl-C ended the shell")
		}
		l.write(t, "exit\r")
		if status, _ := l.end(t); status != 130 {
			t.Errorf("status %d after an interrupted command, want 130", status)
		}
		checkContains(t, "output", l.stdout.String(), "^C")

		// At the prompt, it discards the line.
		l = startSession(t, c, true, "")
		l.write(t, "exit 3\x03exit\r")
		if status, _ := l.end(t); status != 130 {
			t.Errorf("status %d after Ctrl-C at the prompt, want 130", status)
		}

		// A command run without a shell is killed by SIGINT.
		l = startSession(t, c, true, "cat")
		l.write(t, "\x03")
		if _, sig := l.end(t); sig != "INT" {
			t.Errorf("signal %q after Ctrl-C, want INT", sig)
		}
	})
}

func TestInteractiveShellSignals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := guest(t)
		for _, command := range []string{"", "cd /tmp && exec bash -l"} {
			// An interactive shell ignores TERM and INT...
			l := startSession(t, c, true, command)
			// Like a real bash, the shell ignores the signals only once it
			// is running interactively.
			if !l.running() {
				t.Fatalf("%q: the shell ended", command)
			}
			l.signal(t, ssh.SIGTERM)
			l.signal(t, ssh.SIGINT)
			if !l.running() {
				t.Fatalf("%q: TERM or INT ended the interactive shell", command)
			}
			l.write(t, "exit 4\r")
			if status, _ := l.end(t); status != 4 {
				t.Errorf("%q: status %d, want 4", command, status)
			}
			// ...and ends on HUP and KILL.
			for _, sig := range []ssh.Signal{ssh.SIGHUP, ssh.SIGKILL} {
				l := startSession(t, c, true, command)
				l.signal(t, sig)
				if _, got := l.end(t); got != string(sig) {
					t.Errorf("%q: signal %q, want %q", command, got, sig)
				}
			}
		}
	})
}

func TestExecSignals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := guest(t)
		for _, sig := range []ssh.Signal{ssh.SIGTERM, ssh.SIGINT, ssh.SIGHUP, ssh.SIGKILL} {
			for _, pty := range []bool{false, true} {
				l := startSession(t, c, pty, "bash -lc 'cat'")
				l.signal(t, sig)
				if _, got := l.end(t); got != string(sig) {
					t.Errorf("pty %v: signal %q, want %q", pty, got, sig)
				}
			}
		}
	})
}

func TestNonLoginShellSaysExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := startSession(t, guest(t), true, "exec bash")
		l.write(t, "exit\r")
		l.end(t)
		checkContains(t, "output", l.stdout.String(), "exit\r\n")
		if strings.Contains(l.stdout.String(), "logout") {
			t.Errorf("non-login shell said logout: %q", l.stdout.String())
		}
	})
}

func TestSessionsAreRecorded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newKeys(t)
		m := startMachine(t, k.config())
		c := connect(t, m, k)
		run(t, c, "exit 3", "")

		s, err := c.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		stdin, err := s.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		s.Stdout = io.Discard
		if err := s.RequestPty("xterm-256color", 24, 80, ssh.TerminalModes{}); err != nil {
			t.Fatal(err)
		}
		if err := s.Shell(); err != nil {
			t.Fatal(err)
		}
		if err := s.WindowChange(50, 120); err != nil {
			t.Fatal(err)
		}
		if err := s.Signal(ssh.SIGINT); err != nil {
			t.Fatal(err)
		}
		if err := s.Signal(ssh.SIGHUP); err != nil {
			t.Fatal(err)
		}
		s.Wait()
		stdin.Close()
		s.Close()
		synctest.Wait()

		want := []agenttest.Session{
			{Command: "exit 3"},
			{
				Shell:         true,
				PTY:           &agenttest.PTY{Term: "xterm-256color", Size: agenttest.WindowSize{Cols: 80, Rows: 24}},
				WindowChanges: []agenttest.WindowSize{{Cols: 120, Rows: 50}},
				Signals:       []string{"INT", "HUP"},
			},
		}
		if got := m.Sessions(); !reflect.DeepEqual(got, want) {
			t.Errorf("Sessions() =\n%+v\nwant\n%+v", got, want)
		}
	})
}

func TestGuestsshShell(t *testing.T) {
	t.Parallel()
	k := newKeys(t)
	m := startMachine(t, k.config())
	c := guestsshClient(t, m, k)
	term := &guestssh.Terminal{
		Type:    "xterm-256color",
		MakeRaw: func() (func() error, error) { return func() error { return nil }, nil },
		Size:    func() (int, int, error) { return 100, 30, nil },
	}
	for _, tc := range []struct {
		dir, input, output string
		code               int
	}{
		{"", "pwd\rexit\r", "\r\n/home/cago\r\n", 0},
		{"/tmp", "pwd\rexit 6\r", "\r\n/tmp\r\n", 6},
		{"/nope", "", "cd: /nope: No such file or directory\r\n", 125},
	} {
		var stdout bytes.Buffer
		st, err := c.Shell(context.Background(), guestssh.Options{
			Dir: tc.dir, Stdin: strings.NewReader(tc.input), Stdout: &stdout, Terminal: term,
		})
		if err != nil {
			t.Fatalf("Shell in %q: %v", tc.dir, err)
		}
		if !strings.Contains(stdout.String(), tc.output) || st.Code != tc.code {
			t.Errorf("Shell in %q: %q, status %d; want output containing %q, status %d", tc.dir, stdout.String(), st.Code, tc.output, tc.code)
		}
	}
	want := &agenttest.PTY{Term: "xterm-256color", Size: agenttest.WindowSize{Cols: 100, Rows: 30}}
	for i, s := range m.Sessions() {
		if !reflect.DeepEqual(s.PTY, want) {
			t.Errorf("session %d: PTY %+v, want %+v", i, s.PTY, want)
		}
	}
}
