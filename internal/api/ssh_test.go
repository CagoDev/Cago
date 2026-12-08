package api_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"

	"github.com/CagoDev/cago/internal/api"
)

// echoGuest returns a DialSSH function whose guest connections echo every byte
// back, after first writing greeting. guestDone is closed when the guest side
// of the first connection has been closed.
func echoGuest(greeting string) (dial func(context.Context) (net.Conn, error), guestDone <-chan struct{}) {
	done := make(chan struct{})
	return func(context.Context) (net.Conn, error) {
		agentEnd, guestEnd := bufferedPipe()
		go func() {
			defer close(done)
			defer guestEnd.Close()
			if _, err := io.WriteString(guestEnd, greeting); err != nil {
				return
			}
			_, _ = io.Copy(guestEnd, guestEnd)
		}()
		return agentEnd, nil
	}, done
}

// gatedConn blocks reads until gate is closed.
type gatedConn struct {
	net.Conn
	gate <-chan struct{}
}

func (c *gatedConn) Read(p []byte) (int, error) {
	<-c.gate
	return c.Conn.Read(p)
}

func TestDialSSHDeliversBytesThatArrivedWithTheResponse(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// The client may not read until the agent has written both the
		// response and the guest's greeting, so that both arrive in one read
		// and the greeting ends up in the client's response buffer.
		gate := make(chan struct{})
		l := newListener()
		l.pipe = func() (net.Conn, net.Conn) {
			c, s := bufferedPipe()
			return &gatedConn{Conn: c, gate: gate}, s
		}
		dial, _ := echoGuest("SSH-2.0-guest\r\n")
		c := serveOn(t, &backend{dialSSH: dial}, l)

		type result struct {
			conn net.Conn
			err  error
		}
		res := make(chan result, 1)
		go func() {
			conn, err := c.DialSSH(context.Background())
			res <- result{conn, err}
		}()
		synctest.Wait()
		close(gate)
		r := <-res
		if r.err != nil {
			t.Fatalf("DialSSH: %v", r.err)
		}
		defer r.conn.Close()

		buf := make([]byte, len("SSH-2.0-guest\r\n"))
		if _, err := io.ReadFull(r.conn, buf); err != nil {
			t.Fatalf("Read: %v", err)
		}
		if string(buf) != "SSH-2.0-guest\r\n" {
			t.Errorf("read %q, want the guest's greeting", buf)
		}
	})
}

func TestGuestClosingEndsTheClientStream(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := serve(t, &backend{dialSSH: func(context.Context) (net.Conn, error) {
			agentEnd, guestEnd := bufferedPipe()
			_, _ = io.WriteString(guestEnd, "bye")
			guestEnd.Close()
			return agentEnd, nil
		}})

		conn, err := c.DialSSH(context.Background())
		if err != nil {
			t.Fatalf("DialSSH: %v", err)
		}
		defer conn.Close()
		got, err := io.ReadAll(conn)
		if err != nil {
			t.Errorf("ReadAll: %v", err)
		}
		if string(got) != "bye" {
			t.Errorf("read %q, want %q", got, "bye")
		}
	})
}

func TestHandlerRejectsSSHRequestWithoutUpgrade(t *testing.T) {
	t.Parallel()
	dialed := false
	h := api.NewHandler(&backend{dialSSH: func(context.Context) (net.Conn, error) {
		dialed = true
		return nil, errors.New("unexpected")
	}})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/ssh", nil))

	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
	if dialed {
		t.Error("backend dialed the guest for a request without upgrade")
	}
}

func TestBytesPipelinedWithTheUpgradeRequestReachTheGuest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := newListener()
		dial, _ := echoGuest("")
		serveOn(t, &backend{dialSSH: dial}, l)

		conn, err := l.dial(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		// One write, so the agent reads the bytes after the request into its
		// request buffer together with the request.
		req := "GET /v1/ssh HTTP/1.1\r\nHost: agent\r\nConnection: Upgrade\r\nUpgrade: cago-ssh\r\n\r\n"
		if _, err := io.WriteString(conn, req+"SSH-2.0-client\r\n"); err != nil {
			t.Fatal(err)
		}
		br := bufio.NewReader(conn)
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("ReadResponse: %v", err)
		}
		if resp.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("status = %d, want 101", resp.StatusCode)
		}
		buf := make([]byte, len("SSH-2.0-client\r\n"))
		if _, err := io.ReadFull(br, buf); err != nil {
			t.Fatalf("Read: %v", err)
		}
		if string(buf) != "SSH-2.0-client\r\n" {
			t.Errorf("guest echoed %q, want the pipelined bytes", buf)
		}
	})
}

func TestCancellingDialSSHCancelsTheBackendDial(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		entered := make(chan struct{})
		backendDone := make(chan error, 1)
		c := serve(t, &backend{dialSSH: func(ctx context.Context) (net.Conn, error) {
			close(entered)
			<-ctx.Done()
			backendDone <- ctx.Err()
			return nil, ctx.Err()
		}})
		ctx, cancel := context.WithCancel(context.Background())
		res := make(chan error, 1)
		go func() {
			conn, err := c.DialSSH(ctx)
			if conn != nil {
				conn.Close()
			}
			res <- err
		}()

		<-entered
		cancel()
		if err := <-res; !errors.Is(err, context.Canceled) {
			t.Errorf("DialSSH error = %v, want context.Canceled", err)
		}
		if err := <-backendDone; err == nil {
			t.Error("backend ctx was not cancelled")
		}
	})
}

func TestDialSSHNotRunning(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		backendErr := fmt.Errorf("dial guest: %w", api.ErrNotRunning)
		c := serve(t, &backend{dialSSH: func(context.Context) (net.Conn, error) { return nil, backendErr }})

		conn, err := c.DialSSH(context.Background())
		if conn != nil {
			conn.Close()
			t.Error("DialSSH returned a connection with an error")
		}
		checkRemoteError(t, err, api.ErrNotRunning, backendErr.Error())
	})
}

func TestDialSSHCarriesBytesBothWays(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dial, guestDone := echoGuest("")
		c := serve(t, &backend{dialSSH: dial})

		conn, err := c.DialSSH(context.Background())
		if err != nil {
			t.Fatalf("DialSSH: %v", err)
		}
		if _, err := io.WriteString(conn, "ping"); err != nil {
			t.Fatalf("Write: %v", err)
		}
		buf := make([]byte, 4)
		if _, err := io.ReadFull(conn, buf); err != nil {
			t.Fatalf("Read: %v", err)
		}
		if string(buf) != "ping" {
			t.Errorf("read %q, want %q", buf, "ping")
		}

		if err := conn.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		<-guestDone
	})
}
