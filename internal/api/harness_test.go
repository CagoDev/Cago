package api_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/CagoDev/cago/internal/api"
	"github.com/CagoDev/cago/internal/vm"
)

// backend is a test double for api.Backend. Unset functions fail the call.
type backend struct {
	status      api.Status
	ensureMount func(ctx context.Context, hostDir string) (string, error)
	stop        func(ctx context.Context) error
	dialSSH     func(ctx context.Context) (net.Conn, error)
	watch       func(ctx context.Context) (vm.State, <-chan vm.Event)
}

var errNotImplemented = errors.New("not implemented by the test backend")

func (b *backend) Status() api.Status { return b.status }

func (b *backend) EnsureMount(ctx context.Context, hostDir string) (string, error) {
	if b.ensureMount == nil {
		return "", errNotImplemented
	}
	return b.ensureMount(ctx, hostDir)
}

func (b *backend) Stop(ctx context.Context) error {
	if b.stop == nil {
		return errNotImplemented
	}
	return b.stop(ctx)
}

func (b *backend) DialSSH(ctx context.Context) (net.Conn, error) {
	if b.dialSSH == nil {
		return nil, errNotImplemented
	}
	return b.dialSSH(ctx)
}

func (b *backend) Watch(ctx context.Context) (vm.State, <-chan vm.Event) {
	if b.watch == nil {
		ch := make(chan vm.Event)
		close(ch)
		return vm.Stopped, ch
	}
	return b.watch(ctx)
}

// serve runs api.NewHandler(b) on an in-memory listener and returns a client
// connected to it. The server is shut down when the test ends.
func serve(t *testing.T, b api.Backend) *api.Client {
	t.Helper()
	return serveOn(t, b, newListener())
}

// serveOn is serve with a given listener.
func serveOn(t *testing.T, b api.Backend, l *listener) *api.Client {
	t.Helper()
	return serveHandlerOn(t, api.NewHandler(b), l)
}

// serveHandler is serve with a handler of the test's own in place of the
// api's, for example one that answers as an agent of an earlier version.
func serveHandler(t *testing.T, h http.Handler) *api.Client {
	t.Helper()
	return serveHandlerOn(t, h, newListener())
}

// serveHandlerOn serves h on l and returns a client connected to it.
func serveHandlerOn(t *testing.T, h http.Handler, l *listener) *api.Client {
	t.Helper()
	srv := &http.Server{Handler: h}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(l)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		<-done
	})
	return api.NewClient(l.dial)
}

// listener is an in-memory net.Listener. Each dial creates a new connection
// pair; Accept returns the server end.
type listener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once

	// pipe creates the connection pair; the first value is the client end.
	pipe func() (net.Conn, net.Conn)
}

func newListener() *listener {
	return &listener{
		conns: make(chan net.Conn),
		done:  make(chan struct{}),
		pipe:  bufferedPipe,
	}
}

func (l *listener) dial(ctx context.Context) (net.Conn, error) {
	c, s := l.pipe()
	select {
	case l.conns <- s:
		return c, nil
	case <-l.done:
		return nil, errors.New("listener closed")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (l *listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *listener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *listener) Addr() net.Addr { return pipeAddr{} }

// bufferedPipe returns two connected in-memory net.Conns whose writes are
// buffered, so that a single Read can return several earlier Writes, as on a
// real byte stream. Blocking uses sync.Cond, so the pipe works inside a
// synctest bubble.
func bufferedPipe() (net.Conn, net.Conn) {
	ab, ba := newHalf(), newHalf()
	return &pipeConn{r: ba, w: ab}, &pipeConn{r: ab, w: ba}
}

// half is one direction of a bufferedPipe. Its read deadline is the read
// deadline of the connection that reads from it; net/http relies on read
// deadlines to abort a pending read when a connection is hijacked.
type half struct {
	mu       sync.Mutex
	cond     *sync.Cond
	buf      []byte
	closed   bool
	deadline time.Time
	timer    *time.Timer
}

func newHalf() *half {
	h := &half{}
	h.cond = sync.NewCond(&h.mu)
	return h
}

func (h *half) expired() bool {
	return !h.deadline.IsZero() && !time.Now().Before(h.deadline)
}

func (h *half) setReadDeadline(t time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.timer != nil {
		h.timer.Stop()
		h.timer = nil
	}
	h.deadline = t
	if !t.IsZero() {
		h.timer = time.AfterFunc(time.Until(t), func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.cond.Broadcast()
		})
	}
	h.cond.Broadcast()
}

func (h *half) read(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for len(h.buf) == 0 && !h.closed && !h.expired() {
		h.cond.Wait()
	}
	if len(h.buf) == 0 {
		if h.closed {
			return 0, io.EOF
		}
		return 0, os.ErrDeadlineExceeded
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
	if h.timer != nil {
		h.timer.Stop()
	}
	h.cond.Broadcast()
}

type pipeConn struct {
	r, w *half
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

// SetDeadline sets the read deadline; writes never block.
func (c *pipeConn) SetDeadline(t time.Time) error { return c.SetReadDeadline(t) }

func (c *pipeConn) SetReadDeadline(t time.Time) error {
	c.r.setReadDeadline(t)
	return nil
}

// SetWriteDeadline does nothing: writes never block.
func (c *pipeConn) SetWriteDeadline(time.Time) error { return nil }

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "pipe" }
