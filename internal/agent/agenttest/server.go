package agenttest

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"

	"golang.org/x/crypto/ssh"
)

// serveConn runs the guest's SSH server on one connection until it ends.
// ctx ends with the boot the connection belongs to.
func (m *Machine) serveConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	sc, chans, reqs, err := ssh.NewServerConn(conn, m.server)
	if err != nil {
		return
	}
	defer sc.Close()
	var wg sync.WaitGroup
	wg.Go(func() { ssh.DiscardRequests(reqs) })
	for nc := range chans {
		if nc.ChannelType() != "session" {
			nc.Reject(ssh.UnknownChannelType, "only session channels are supported")
			continue
		}
		ch, chReqs, err := nc.Accept()
		if err != nil {
			continue
		}
		wg.Go(func() { m.serveSession(ctx, ch, chReqs) })
	}
	wg.Wait()
}

// session is the server side of a session channel.
type session struct {
	ctx    context.Context // ends the session's program
	cancel context.CancelCauseFunc

	mu sync.Mutex
	// interactive is set while the session's program is an interactive
	// shell, which ignores SIGTERM and SIGINT.
	interactive bool
	// foreground interrupts the command an interactive shell runs.
	foreground context.CancelCauseFunc
}

// signal delivers the signal name to the session's program: it ends the
// program, unless an interactive shell ignores it.
func (s *session) signal(name string) {
	if !isSignal(name) {
		return
	}
	s.mu.Lock()
	ignored := s.interactive && (name == "TERM" || name == "INT")
	s.mu.Unlock()
	if !ignored {
		s.cancel(signalError(name))
	}
}

// interrupt handles Ctrl-C on the session's terminal: it interrupts the
// foreground command of an interactive shell, or kills the program with
// SIGINT. It returns false if an interactive shell waits at its prompt and
// is to read the interrupt.
func (s *session) interrupt() bool {
	s.mu.Lock()
	fg, interactive := s.foreground, s.interactive
	s.mu.Unlock()
	switch {
	case fg != nil:
		fg(errInterrupted)
	case interactive:
		return false
	default:
		s.cancel(signalError("INT"))
	}
	return true
}

func (s *session) setInteractive() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.interactive = true
}

func (s *session) setForeground(cancel context.CancelCauseFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.foreground = cancel
}

// serveSession serves one session channel: it handles its requests and runs
// the program an exec or shell request starts.
func (m *Machine) serveSession(bootCtx context.Context, ch ssh.Channel, reqs <-chan *ssh.Request) {
	s := &session{}
	s.ctx, s.cancel = context.WithCancelCause(bootCtx)
	var (
		stdin   *input
		program sync.WaitGroup
	)
	m.mu.Lock()
	rec := &Session{}
	m.sessions = append(m.sessions, rec)
	m.active[s] = struct{}{}
	m.mu.Unlock()
	defer func() {
		// The client has closed the channel, or the program has ended and
		// closed it: stop the program, then the input pump, which
		// returns once the closed channel's reads fail.
		s.cancel(errSessionClosed)
		program.Wait()
		ch.Close()
		if stdin != nil {
			stdin.close()
		}
		m.mu.Lock()
		delete(m.active, s)
		m.mu.Unlock()
	}()

	started, pty := false, false
	for req := range reqs {
		ok := false
		switch req.Type {
		case "pty-req":
			var p struct {
				Term             string
				Cols, Rows, W, H uint32
				Modes            string
			}
			if started || ssh.Unmarshal(req.Payload, &p) != nil {
				break
			}
			ok, pty = true, true
			m.record(rec, func(s *Session) {
				s.PTY = &PTY{Term: p.Term, Size: WindowSize{Cols: int(p.Cols), Rows: int(p.Rows)}}
			})
		case "window-change":
			var p struct{ Cols, Rows, W, H uint32 }
			if ssh.Unmarshal(req.Payload, &p) != nil {
				break
			}
			ok = true
			m.record(rec, func(s *Session) {
				s.WindowChanges = append(s.WindowChanges, WindowSize{Cols: int(p.Cols), Rows: int(p.Rows)})
			})
		case "signal":
			var p struct{ Name string }
			if ssh.Unmarshal(req.Payload, &p) != nil {
				break
			}
			m.record(rec, func(s *Session) { s.Signals = append(s.Signals, p.Name) })
			if started && isSignal(p.Name) {
				ok = true
				s.signal(p.Name)
			}
		case "exec", "shell":
			var p struct{ Command string }
			if started || (req.Type == "exec" && ssh.Unmarshal(req.Payload, &p) != nil) {
				break
			}
			ok, started = true, true
			shell := req.Type == "shell"
			m.record(rec, func(r *Session) { r.Command, r.Shell = p.Command, shell })
			proc := &process{m: m, sess: s, ctx: s.ctx, stdout: ch, stderr: ch.Stderr(), dir: homeDir, pty: pty, top: true, vars: loginVariables(), args: []string{"bash"}}
			var tty *terminal
			if pty {
				// The terminal merges both outputs and turns line feeds into
				// carriage return and line feed.
				proc.stdout = crlfWriter{ch}
				proc.stderr = proc.stdout
				tty = &terminal{echo: ch, interrupt: s.interrupt}
				if shell {
					// The login shell is interactive from the start.
					s.setInteractive()
				}
			}
			stdin = newInput(ch, tty)
			proc.stdin = stdin
			// Reply first: the program may end, and close the channel,
			// before the loop gets to it.
			if req.WantReply {
				req.Reply(true, nil)
			}
			req.WantReply = false
			program.Go(func() {
				var code int
				if shell {
					code = proc.readCommands(true)
				} else {
					code, _ = proc.runScript(p.Command)
				}
				sendExit(ch, proc.result(code))
				ch.Close()
			})
		}
		if req.WantReply {
			req.Reply(ok, nil)
		}
	}
}

// crlfWriter writes to a terminal: it turns each line feed into carriage
// return and line feed, as a PTY does.
type crlfWriter struct{ w io.Writer }

func (c crlfWriter) Write(b []byte) (int, error) {
	if _, err := c.w.Write(bytes.ReplaceAll(b, []byte("\n"), []byte("\r\n"))); err != nil {
		return 0, err
	}
	return len(b), nil
}

// errSessionClosed ends the program of a session whose channel has closed.
var errSessionClosed = errors.New("session closed")

// isSignal reports whether name is one of the signal names of RFC 4254
// section 6.10. Each of them kills a program that does not handle it.
func isSignal(name string) bool {
	switch name {
	case "ABRT", "ALRM", "FPE", "HUP", "ILL", "INT", "KILL", "PIPE", "QUIT", "SEGV", "TERM", "USR1", "USR2":
		return true
	}
	return false
}

// exitStatus is how a guest program ended.
type exitStatus struct {
	code   int
	signal string // name without "SIG", or empty
}

// sendExit reports st to the client.
func sendExit(ch ssh.Channel, st exitStatus) {
	if st.signal != "" {
		ch.SendRequest("exit-signal", false, ssh.Marshal(struct {
			Signal     string
			CoreDumped bool
			Error      string
			Lang       string
		}{Signal: st.signal}))
		return
	}
	ch.SendRequest("exit-status", false, binary.BigEndian.AppendUint32(nil, uint32(st.code)))
}
