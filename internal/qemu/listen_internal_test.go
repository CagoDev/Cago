package qemu

import (
	"context"
	"errors"
	"net"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// pipeListener is an in-memory net.Listener whose connections are net.Pipe
// pairs created by dial.
type pipeListener struct {
	conns     chan net.Conn
	closed    chan struct{}
	closeOnce sync.Once
	pids      sync.Map // accepted net.Conn -> PID of the dialing process
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}
}

// dial connects to the listener and returns the client end, or an error
// once the listener is closed.
func (l *pipeListener) dial(ctx context.Context) (net.Conn, error) {
	return l.dialAs(ctx, qemuPID)
}

// dialAs connects to the listener as the process pid; peerPID reports it
// for the accepted end. A negative pid makes the lookup fail.
func (l *pipeListener) dialAs(ctx context.Context, pid int) (net.Conn, error) {
	client, server := net.Pipe()
	l.pids.Store(server, pid)
	select {
	case l.conns <- server:
		return client, nil
	case <-l.closed:
		return nil, errors.New("connection refused")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// peerPID is platform.LoopbackPeerPID for connections accepted from l.
func (l *pipeListener) peerPID(conn net.Conn) (int, error) {
	pid, ok := l.pids.Load(conn)
	if !ok || pid.(int) < 0 {
		return 0, errors.New("no such connection")
	}
	return pid.(int), nil
}

// The PIDs of the simulated processes.
const (
	qemuPID     = 4242
	intruderPID = 666
	unknownPID  = -1 // the lookup fails
)

// isClosed reports whether the peer has closed the pipe conn.
func isClosed(conn net.Conn) bool {
	_, err := conn.Read(make([]byte, 1))
	return err != nil
}

func TestAcceptFromEndsWithContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ln := newPipeListener()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if conn, err := acceptFrom(ctx, ln, qemuPID, ln.peerPID); !errors.Is(err, context.DeadlineExceeded) {
			if conn != nil {
				_ = conn.Close()
			}
			t.Fatalf("acceptFrom error %v, want %v", err, context.DeadlineExceeded)
		}
		if c, err := ln.dial(t.Context()); err == nil {
			_ = c.Close()
			t.Error("dial after acceptFrom returned succeeded, want the connection refused")
		}
	})
}

func TestAcceptFromTakesQEMUsConnectionAndClosesListener(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ln := newPipeListener()
		go func() {
			c, err := ln.dial(t.Context())
			if err != nil {
				t.Errorf("dial: %v", err)
				return
			}
			_ = c.Close()
		}()
		conn, err := acceptFrom(t.Context(), ln, qemuPID, ln.peerPID)
		if err != nil {
			t.Fatalf("acceptFrom: %v", err)
		}
		_ = conn.Close()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if c, err := ln.dial(ctx); err == nil || errors.Is(err, context.DeadlineExceeded) {
			if c != nil {
				_ = c.Close()
			}
			t.Errorf("dial after QEMU's connection: error %v, want the connection refused", err)
		}
	})
}

func TestAcceptFromRejectsOtherProcesses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		before []int // PIDs that connect before QEMU
	}{
		{"intruder first", []int{intruderPID}},
		{"intruder flood", slices.Repeat([]int{intruderPID}, 100)},
		// A connection whose owner cannot be found is not trusted either.
		{"lookup fails", []int{unknownPID, intruderPID, unknownPID}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ln := newPipeListener()
				type dialed struct {
					conn net.Conn
					qemu bool
				}
				clients := make(chan dialed, len(tt.before)+1)
				go func() {
					defer close(clients)
					for _, pid := range append(slices.Clone(tt.before), qemuPID) {
						c, err := ln.dialAs(t.Context(), pid)
						if err != nil {
							t.Errorf("dial as %d: %v", pid, err)
							return
						}
						clients <- dialed{c, pid == qemuPID}
					}
				}()
				conn, err := acceptFrom(t.Context(), ln, qemuPID, ln.peerPID)
				if err != nil {
					t.Fatalf("acceptFrom: %v", err)
				}
				defer conn.Close()
				if pid, _ := ln.peerPID(conn); pid != qemuPID {
					t.Errorf("accepted the connection of %d, want QEMU's (%d)", pid, qemuPID)
				}
				rejected := 0
				for c := range clients {
					if !c.qemu {
						if !isClosed(c.conn) {
							t.Error("another process's connection is still open")
						}
						rejected++
					}
					_ = c.conn.Close()
				}
				if rejected != len(tt.before) {
					t.Errorf("%d connections rejected, want %d", rejected, len(tt.before))
				}
			})
		})
	}
}
