package agenttest

import "slices"

// Session is what the guest's SSH server saw of one session channel.
type Session struct {
	// Command is the command of the exec request; empty for a shell.
	Command string
	// Shell reports a shell request.
	Shell bool
	// PTY is the terminal of the pty-req request, nil without one.
	PTY *PTY
	// WindowChanges are the sizes of the window-change requests, in order.
	WindowChanges []WindowSize
	// Signals are the names of the signal requests, in order.
	Signals []string
}

// PTY is a pseudo-terminal requested for a session.
type PTY struct {
	Term string
	Size WindowSize
}

// WindowSize is a terminal size in characters.
type WindowSize struct {
	Cols, Rows int
}

// Sessions returns what the guest's SSH server saw of every session so far,
// in the order the sessions were opened. A request is recorded once the
// server has handled it: in a synctest bubble after synctest.Wait, or after
// the machine has stopped, every request sent before has been.
func (m *Machine) Sessions() []Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Session, len(m.sessions))
	for i, s := range m.sessions {
		out[i] = *s
		if s.PTY != nil {
			pty := *s.PTY
			out[i].PTY = &pty
		}
		out[i].WindowChanges = slices.Clone(s.WindowChanges)
		out[i].Signals = slices.Clone(s.Signals)
	}
	return out
}

// record changes the record of a session.
func (m *Machine) record(s *Session, change func(*Session)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	change(s)
}
