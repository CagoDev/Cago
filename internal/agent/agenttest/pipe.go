package agenttest

import (
	"io"
	"net"
	"os"
	"sync"
	"time"
)

// bufferedPipe returns two connected in-memory net.Conns whose writes are
// buffered without limit. net.Pipe cannot be used: both SSH peers send their
// version banner before reading, which deadlocks on an unbuffered pipe.
// Blocking uses sync.Cond, so the pipe also works inside a synctest bubble.
// Read deadlines are supported; writes never block.
func bufferedPipe() (net.Conn, net.Conn) {
	ab, ba := newHalf(), newHalf()
	return &pipeConn{r: ba, w: ab}, &pipeConn{r: ab, w: ba}
}

// half is one direction of a bufferedPipe.
type half struct {
	mu       sync.Mutex
	cond     *sync.Cond
	buf      []byte
	closed   bool
	deadline deadline
}

func newHalf() *half {
	h := &half{}
	h.cond = sync.NewCond(&h.mu)
	h.deadline.cond = h.cond
	return h
}

func (h *half) read(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for len(h.buf) == 0 && !h.closed && !h.deadline.expired {
		h.cond.Wait()
	}
	switch {
	case len(h.buf) > 0:
		n := copy(p, h.buf)
		h.buf = h.buf[n:]
		return n, nil
	case h.closed:
		return 0, io.EOF
	default:
		return 0, os.ErrDeadlineExceeded
	}
}

func (h *half) write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return 0, io.ErrClosedPipe
	}
	h.buf = append(h.buf, p...)
	h.cond.Broadcast()
	return len(p), nil
}

func (h *half) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	h.deadline.set(time.Time{})
	h.cond.Broadcast()
}

func (h *half) setDeadline(t time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.deadline.set(t)
}

// deadline is the read deadline of a half. Its fields are guarded by the
// half's mutex, which the timer's function takes.
type deadline struct {
	cond    *sync.Cond
	timer   *time.Timer
	expired bool
}

// set replaces the deadline by t; the zero time means none.
func (d *deadline) set(t time.Time) {
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	d.expired = false
	if t.IsZero() {
		return
	}
	wait := time.Until(t)
	if wait <= 0 {
		d.expired = true
		d.cond.Broadcast()
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(wait, func() {
		d.cond.L.Lock()
		defer d.cond.L.Unlock()
		if d.timer == timer {
			d.expired = true
			d.cond.Broadcast()
		}
	})
	d.timer = timer
}

// pipeConn is one end of a bufferedPipe.
type pipeConn struct {
	r, w *half
}

func (c *pipeConn) Read(p []byte) (int, error)  { return c.r.read(p) }
func (c *pipeConn) Write(p []byte) (int, error) { return c.w.write(p) }

// Close closes both directions; the peer reads EOF after the buffered data.
func (c *pipeConn) Close() error {
	c.r.close()
	c.w.close()
	return nil
}

func (c *pipeConn) LocalAddr() net.Addr  { return pipeAddr{} }
func (c *pipeConn) RemoteAddr() net.Addr { return pipeAddr{} }

func (c *pipeConn) SetDeadline(t time.Time) error     { return c.SetReadDeadline(t) }
func (c *pipeConn) SetReadDeadline(t time.Time) error { c.r.setDeadline(t); return nil }

// SetWriteDeadline is accepted and has no effect: writes never block.
func (c *pipeConn) SetWriteDeadline(time.Time) error { return nil }

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "agenttest" }
