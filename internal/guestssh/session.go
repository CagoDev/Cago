package guestssh

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/CagoDev/cago/internal/vm"
	"golang.org/x/crypto/ssh"
)

// Options describes the local side of a session.
type Options struct {
	// Dir is the working directory inside the VM. When empty, the session
	// starts in the user's home directory.
	Dir string
	// Stdin is forwarded to the remote program; its end of file closes the
	// remote standard input. Nil means empty input.
	//
	// If Stdin has a method Cancel() bool, as a cancelreader.CancelReader
	// does, it is called when the session ends. When Cancel returns true,
	// Exec and Shell return only after the pending Read has returned, so no
	// input is lost to a read that outlives the session. When it returns
	// false (cancelreader does this on Windows when it cannot interrupt the
	// read), they wait at most 200 ms and then return, leaving that Read to
	// finish on its own; whatever it reads is discarded. A Stdin without
	// Cancel may likewise be left with one Read pending after the session
	// ends. Reading from Stdin afterwards is then the caller's responsibility.
	Stdin io.Reader
	// Stdout and Stderr receive the remote program's output. Nil discards it.
	Stdout io.Writer
	Stderr io.Writer
	// Terminal, when not nil, is the local console the session is attached
	// to: a PTY is requested and the console is in raw mode while the session
	// runs. When nil, no PTY is requested and Stdout and Stderr stay separate.
	Terminal *Terminal
}

// cancelReader is an input whose pending Read can be interrupted, such as
// github.com/muesli/cancelreader.CancelReader.
type cancelReader interface {
	io.Reader
	Cancel() bool
}

// Terminal is the local console a session with a PTY is attached to.
type Terminal struct {
	// Type is the terminal type reported to the VM, such as "xterm-256color".
	Type string
	// MakeRaw puts the console into raw mode and returns a function that
	// restores its previous state.
	MakeRaw func() (restore func() error, err error)
	// Size reports the current console size in columns and rows.
	Size func() (cols, rows int, err error)
}

// ExitStatus is how a remote program ended.
type ExitStatus struct {
	// Code is the exit code. For a program killed by a signal it is 128 plus
	// the signal number, as a shell reports it.
	Code int
	// Signal is the name of the signal that killed the program without the
	// "SIG" prefix, such as "KILL", or empty when the program exited normally.
	Signal string
}

// Exec runs command in the VM through a login shell and waits for it to end.
// command is a shell command line whose words are already quoted, for example
// by vm.ShellQuote. An error is returned only when the program's exit status
// cannot be obtained, for example because the connection was lost.
//
// When ctx ends first, the remote program is sent SIGINT, as docker run does
// for Ctrl-C, and the connection is closed without waiting for the VM; Exec
// returns ctx.Err() and the Client cannot be used any more. Likewise, when writing to Stdout or Stderr fails,
// the connection is closed and Exec returns that error.
func (c *Client) Exec(ctx context.Context, command string, opts Options) (ExitStatus, error) {
	return c.run(ctx, opts, func(s *ssh.Session) error {
		return s.Start(remoteCommand(command, opts.Dir))
	})
}

// Shell starts an interactive login shell in the VM, attached to
// opts.Terminal, and waits for it to end. Cancellation through ctx behaves as
// for Exec and leaves the Client unusable.
func (c *Client) Shell(ctx context.Context, opts Options) (ExitStatus, error) {
	if opts.Terminal == nil {
		return ExitStatus{}, errors.New("interactive shell needs a terminal")
	}
	return c.run(ctx, opts, func(s *ssh.Session) error {
		if opts.Dir == "" {
			return s.Shell()
		}
		// The command runs in the user's shell, which is not a login shell;
		// the bash it replaces itself with is.
		return s.Start(changeDir(opts.Dir) + "exec bash -l")
	})
}

// run opens a session set up as opts describes, starts the remote program
// with start and waits for it to end.
func (c *Client) run(ctx context.Context, opts Options, start func(*ssh.Session) error) (status ExitStatus, err error) {
	// Cancellation must not depend on the VM answering, so it ends the whole
	// connection; it is registered first to cover every step below.
	var (
		mu      sync.Mutex
		session *ssh.Session
	)
	stop := context.AfterFunc(ctx, func() {
		mu.Lock()
		s := session
		mu.Unlock()
		c.cancel(s)
	})
	defer func() {
		if !stop() {
			status, err = ExitStatus{}, ctx.Err()
		}
	}()

	term := opts.Terminal
	var cols, rows int
	if term != nil {
		cols, rows, err = term.Size()
		if err != nil {
			return ExitStatus{}, fmt.Errorf("get terminal size: %w", err)
		}
	}

	s, err := c.client.NewSession()
	if err != nil {
		return ExitStatus{}, fmt.Errorf("open session: %w", err)
	}
	defer s.Close()
	mu.Lock()
	session = s
	mu.Unlock()
	out := &outputGuard{onFail: func() { c.client.Close() }}
	s.Stdout, s.Stderr = out.wrap(opts.Stdout), out.wrap(opts.Stderr)
	// Stdin is pumped here rather than by x/crypto, so that the read can be
	// canceled and waited for when the session ends.
	var stdin io.WriteCloser
	if opts.Stdin != nil {
		stdin, err = s.StdinPipe()
		if err != nil {
			return ExitStatus{}, fmt.Errorf("open stdin: %w", err)
		}
	}
	if term != nil {
		if err := s.RequestPty(term.Type, rows, cols, ssh.TerminalModes{}); err != nil {
			return ExitStatus{}, fmt.Errorf("request pty: %w", err)
		}
	}
	if err := start(s); err != nil {
		return ExitStatus{}, fmt.Errorf("start remote program: %w", err)
	}

	if term != nil {
		// Raw mode covers only the running session, so a failure to set the
		// session up leaves the console untouched.
		var restore func() error
		restore, err = term.MakeRaw()
		if err != nil {
			return ExitStatus{}, fmt.Errorf("enter raw mode: %w", err)
		}
		defer func() {
			if rerr := restore(); rerr != nil && err == nil {
				err = fmt.Errorf("restore terminal: %w", rerr)
			}
		}()
	}
	if stdin != nil {
		pumpDone := make(chan struct{})
		go func() {
			defer close(pumpDone)
			io.Copy(stdin, opts.Stdin)
			stdin.Close() // end of input: the remote program sees EOF
		}()
		defer func() {
			r, ok := opts.Stdin.(cancelReader)
			if !ok {
				return
			}
			if r.Cancel() {
				<-pumpDone
				return
			}
			// The pending Read could not be canceled: give it a moment to
			// return, then leave the pump to finish on its own.
			timer := time.NewTimer(uncanceledReadGrace)
			defer timer.Stop()
			select {
			case <-pumpDone:
			case <-timer.C:
			}
		}()
	}
	if term != nil {
		watchDone := make(chan struct{})
		stopWatch := make(chan struct{})
		go func() {
			defer close(watchDone)
			watchSize(s, term, cols, rows, stopWatch)
		}()
		defer func() {
			close(stopWatch)
			<-watchDone
		}()
	}
	waitErr := s.Wait()
	if err := out.failure(); err != nil {
		return ExitStatus{}, fmt.Errorf("write output: %w", err)
	}
	return exitStatus(waitErr)
}

// outputGuard ends the connection on the first failure to write output:
// x/crypto stops reading a stream whose writer fails, after which the remote
// program, and with it the session, would block forever.
type outputGuard struct {
	onFail func()

	mu  sync.Mutex
	err error
}

// wrap returns w reporting its write errors to g, or nil when w is nil.
func (g *outputGuard) wrap(w io.Writer) io.Writer {
	if w == nil {
		return nil
	}
	return guardedWriter{w: w, g: g}
}

func (g *outputGuard) fail(err error) {
	g.mu.Lock()
	first := g.err == nil
	if first {
		g.err = err
	}
	g.mu.Unlock()
	if first {
		g.onFail()
	}
}

func (g *outputGuard) failure() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.err
}

type guardedWriter struct {
	w io.Writer
	g *outputGuard
}

func (w guardedWriter) Write(p []byte) (int, error) {
	n, err := w.w.Write(p)
	if err != nil {
		w.g.fail(err)
	}
	return n, err
}

// uncanceledReadGrace bounds how long a session end waits for a stdin Read
// whose Cancel reported failure.
const uncanceledReadGrace = 200 * time.Millisecond

// signalGrace bounds how long cancellation waits for the INT signal request
// to be sent before closing the connection.
const signalGrace = 100 * time.Millisecond

// cancel stops a session because its context ended: it asks the remote
// program to terminate, as far as the VM still listens, and closes the
// connection so that nothing waits for the VM. With a PTY, the VM also hangs
// up the terminal.
func (c *Client) cancel(s *ssh.Session) {
	if s != nil {
		sent := make(chan struct{})
		go func() {
			defer close(sent)
			s.Signal(ssh.SIGINT)
		}()
		timer := time.NewTimer(signalGrace)
		select {
		case <-sent:
		case <-timer.C:
		}
		timer.Stop()
	}
	c.client.Close()
}

// sizePollInterval is how often the console size is checked. Windows has no
// SIGWINCH, so changes are detected by polling.
const sizePollInterval = 250 * time.Millisecond

// watchSize polls the console size until stop is closed and sends a
// window-change request whenever it differs from the last size sent.
func watchSize(s *ssh.Session, term *Terminal, cols, rows int, stop <-chan struct{}) {
	ticker := time.NewTicker(sizePollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
		}
		c, r, err := term.Size()
		if err != nil || (c == cols && r == rows) {
			continue
		}
		if err := s.WindowChange(r, c); err != nil {
			continue
		}
		cols, rows = c, r
	}
}

// exitStatus converts the result of ssh.Session.Wait into an ExitStatus.
func exitStatus(err error) (ExitStatus, error) {
	var exitErr *ssh.ExitError
	switch {
	case err == nil:
		return ExitStatus{}, nil
	case errors.As(err, &exitErr) && exitErr.Signal() != "":
		// x/crypto knows only some signal names; use the Linux numbers.
		return ExitStatus{Code: vm.ExitCodeFromSignal(exitErr.Signal()), Signal: exitErr.Signal()}, nil
	case errors.As(err, &exitErr):
		return ExitStatus{Code: vm.ExitCodeFromStatus(uint32(exitErr.ExitStatus()))}, nil
	default:
		return ExitStatus{}, fmt.Errorf("wait for remote program: %w", err)
	}
}

// remoteCommand composes the command line sent to the VM: command runs in a
// login shell, after changing to dir when dir is not empty.
func remoteCommand(command, dir string) string {
	script := command
	if dir != "" {
		script = changeDir(dir) + command
	}
	return "bash -lc " + vm.ShellQuote([]string{script})
}

// changeDir returns a shell command prefix that changes to dir, or exits with
// vm.ExitCagoError when it cannot: an unusable working directory is Cago's
// own error, not the result of the user's command.
func changeDir(dir string) string {
	return fmt.Sprintf("cd -- %s || exit %d; ", vm.ShellQuote([]string{dir}), vm.ExitCagoError)
}
