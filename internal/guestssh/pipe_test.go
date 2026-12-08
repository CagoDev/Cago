package guestssh_test

import (
	"io"
	"net"
	"os"
	"sync"
	"time"
)

// bufferedPipe returns two connected in-memory net.Conns whose writes are
// buffered. net.Pipe cannot be used directly: both SSH peers send their
// version banner before reading, which deadlocks on an unbuffered pipe.
// Blocking uses sync.Cond, so the pipe also works inside a synctest bubble.
func bufferedPipe() (net.Conn, net.Conn) {
	ab, ba := newHalf(), newHalf()
	return &pipeConn{r: ba, w: ab}, &pipeConn{r: ab, w: ba}
}

// half is one direction of a bufferedPipe.
type half struct {
	mu     sync.Mutex
	cond   *sync.Cond
	buf    []byte
	closed bool
	frozen bool
}

func newHalf() *half {
	h := &half{}
	h.cond = sync.NewCond(&h.mu)
	return h
}

func (h *half) read(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for (len(h.buf) == 0 || h.frozen) && !h.closed {
		h.cond.Wait()
	}
	if len(h.buf) == 0 || h.frozen {
		return 0, io.EOF
	}
	n := copy(p, h.buf)
	h.buf = h.buf[n:]
	return n, nil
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
	h.cond.Broadcast()
}

type pipeConn struct {
	r, w *half
}

// freezeReads makes Read block until the connection is closed, discarding
// anything buffered.
func (c *pipeConn) freezeReads() {
	c.r.mu.Lock()
	defer c.r.mu.Unlock()
	c.r.frozen = true
}

func (c *pipeConn) Read(p []byte) (int, error)  { return c.r.read(p) }
func (c *pipeConn) Write(p []byte) (int, error) { return c.w.write(p) }

func (c *pipeConn) Close() error {
	c.r.close()
	c.w.close()
	return nil
}

func (c *pipeConn) LocalAddr() net.Addr  { return pipeAddr{} }
func (c *pipeConn) RemoteAddr() net.Addr { return pipeAddr{} }

func (c *pipeConn) SetDeadline(time.Time) error      { return os.ErrNoDeadline }
func (c *pipeConn) SetReadDeadline(time.Time) error  { return os.ErrNoDeadline }
func (c *pipeConn) SetWriteDeadline(time.Time) error { return os.ErrNoDeadline }

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "pipe" }

// readNotifyConn closes reading when the first Read starts.
type readNotifyConn struct {
	net.Conn
	once    sync.Once
	reading chan struct{}
}

func (c *readNotifyConn) Read(p []byte) (int, error) {
	c.once.Do(func() { close(c.reading) })
	return c.Conn.Read(p)
}
