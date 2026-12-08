package qemu

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// greeting is a QMP greeting as QEMU 11 sends it (qmp-spec.html, "Server
// Greeting").
const greeting = `{"QMP": {"version": {"qemu": {"micro": 93, "minor": 1, "major": 11}, "package": " (cago-whpx-nested)"}, "capabilities": ["oob"]}}`

// fakeQMP is the server end of a QMP connection, driven by a test.
type fakeQMP struct {
	t    *testing.T
	conn net.Conn
	r    *bufio.Reader
}

// qmpRequest is a command as the server receives it.
type qmpRequest struct {
	Execute   string          `json:"execute"`
	Arguments json.RawMessage `json:"arguments"`
	ID        json.RawMessage `json:"id"`
}

// newFakeQMP returns a connected client connection and the fake server.
func newFakeQMP(t *testing.T) (net.Conn, *fakeQMP) {
	t.Helper()
	client, server := net.Pipe()
	return client, fakeQMPOn(t, server)
}

// fakeQMPOn returns a fake server on conn, which it closes at the end of the
// test.
func fakeQMPOn(t *testing.T, conn net.Conn) *fakeQMP {
	t.Cleanup(func() { _ = conn.Close() })
	return &fakeQMP{t: t, conn: conn, r: bufio.NewReader(conn)}
}

// send writes one line. QEMU terminates its messages with CRLF.
func (s *fakeQMP) send(line string) {
	s.t.Helper()
	if _, err := s.conn.Write([]byte(line + "\r\n")); err != nil {
		s.t.Errorf("fake QMP: send %s: %v", line, err)
	}
}

// recv reads one command.
func (s *fakeQMP) recv() qmpRequest {
	s.t.Helper()
	line, err := s.r.ReadBytes('\n')
	if err != nil {
		s.t.Errorf("fake QMP: receive: %v", err)
		return qmpRequest{}
	}
	var req qmpRequest
	if err := json.Unmarshal(line, &req); err != nil {
		s.t.Errorf("fake QMP: decode %q: %v", line, err)
	}
	return req
}

// reply answers req with a successful result.
func (s *fakeQMP) reply(req qmpRequest, result string) {
	s.t.Helper()
	s.send(`{"return": ` + result + `, "id": ` + string(req.ID) + `}`)
}

// negotiate plays the server side of the handshake.
func (s *fakeQMP) negotiate() {
	s.t.Helper()
	s.send(greeting)
	req := s.recv()
	if req.Execute != "qmp_capabilities" {
		s.t.Errorf("first command %q, want qmp_capabilities", req.Execute)
	}
	s.reply(req, "{}")
}

func TestQMPHandshake(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		conn, srv := newFakeQMP(t)
		go srv.negotiate()
		c, err := newQMPClient(t.Context(), conn)
		if err != nil {
			t.Fatalf("newQMPClient: %v", err)
		}
		if err := c.close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
}

// connectQMP returns a client that has completed the handshake with srv.
func connectQMP(t *testing.T) (*qmpClient, *fakeQMP) {
	t.Helper()
	conn, srv := newFakeQMP(t)
	go srv.negotiate()
	c, err := newQMPClient(t.Context(), conn)
	if err != nil {
		t.Fatalf("newQMPClient: %v", err)
	}
	t.Cleanup(func() { _ = c.close() })
	return c, srv
}

func TestQMPExecuteDecodesResult(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c, srv := connectQMP(t)
		go func() {
			req := srv.recv()
			if req.Execute != "query-accelerators" {
				t.Errorf("command %q, want query-accelerators", req.Execute)
			}
			srv.reply(req, `{"enabled": "whpx", "present": ["qtest", "tcg", "whpx"]}`)
		}()
		var got struct {
			Enabled string   `json:"enabled"`
			Present []string `json:"present"`
		}
		if err := c.execute(t.Context(), "query-accelerators", nil, &got); err != nil {
			t.Fatalf("execute: %v", err)
		}
		if got.Enabled != "whpx" || len(got.Present) != 3 {
			t.Errorf("result %+v, want whpx enabled and three present", got)
		}
	})
}

func TestQMPExecuteSendsArguments(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c, srv := connectQMP(t)
		go func() {
			req := srv.recv()
			if string(req.Arguments) != `{"device":"seed0"}` {
				t.Errorf("arguments %s, want {\"device\":\"seed0\"}", req.Arguments)
			}
			srv.reply(req, "{}")
		}()
		args := map[string]string{"device": "seed0"}
		if err := c.execute(t.Context(), "eject", args, nil); err != nil {
			t.Fatalf("execute: %v", err)
		}
	})
}

func TestQMPExecuteReturnsServerError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c, srv := connectQMP(t)
		go func() {
			req := srv.recv()
			srv.send(`{"error": {"class": "CommandNotFound", "desc": "The command query-accelerators has not been found"}, "id": ` + string(req.ID) + `}`)
		}()
		err := c.execute(t.Context(), "query-accelerators", nil, nil)
		var qerr *qmpError
		if !errors.As(err, &qerr) || qerr.Class != "CommandNotFound" {
			t.Errorf("execute error %v, want a CommandNotFound QMP error", err)
		}
	})
}

func TestQMPSendsOneCommandAtATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// Without out-of-band execution, QEMU's monitor stops reading while
		// it runs a command, and QEMU's Windows stdio chardev drops the
		// bytes that arrive meanwhile (chardev/char-win-stdio.c). The next
		// command may only be written after the reply.
		c, srv := connectQMP(t)
		go func() {
			first := srv.recv()
			next := make(chan qmpRequest, 1)
			go func() { next <- srv.recv() }()
			synctest.Wait()
			select {
			case r := <-next:
				t.Errorf("%s written before the reply to %s", r.Execute, first.Execute)
				srv.reply(r, `"`+r.Execute+`"`)
			default:
			}
			// Events and a response to an unknown id do not end the wait.
			srv.send(`{"event": "RTC_CHANGE", "data": {"offset": 0}, "timestamp": {"seconds": 1, "microseconds": 2}}`)
			srv.send(`{"return": "stray", "id": 999}`)
			srv.send(`{"timestamp": {"seconds": 1, "microseconds": 3}, "event": "SHUTDOWN", "data": {"guest": true, "reason": "guest-shutdown"}}`)
			srv.reply(first, `"`+first.Execute+`"`)
			if r, ok := <-next; ok {
				srv.reply(r, `"`+r.Execute+`"`)
			}
		}()
		var wg sync.WaitGroup
		for _, command := range []string{"command-a", "command-b"} {
			wg.Go(func() {
				var got string
				if err := c.execute(t.Context(), command, nil, &got); err != nil {
					t.Errorf("execute %s: %v", command, err)
				}
				if got != command {
					t.Errorf("execute %s returned the result of %s", command, got)
				}
			})
		}
		wg.Wait()
	})
}

func TestQMPExecuteStopsWaitingWhenContextEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c, srv := connectQMP(t)
		late := make(chan qmpRequest)
		go func() { late <- srv.recv() }()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := c.execute(ctx, "system_powerdown", nil, nil); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("execute error %v, want %v", err, context.DeadlineExceeded)
		}

		// The next command is written only after the late reply, which is
		// discarded; the next command gets its own.
		req := <-late
		result := make(chan string, 1)
		go func() {
			var got string
			if err := c.execute(t.Context(), "query-status", nil, &got); err != nil {
				t.Errorf("execute after timeout: %v", err)
			}
			result <- got
		}()
		next := make(chan qmpRequest, 1)
		go func() { next <- srv.recv() }()
		synctest.Wait()
		select {
		case r := <-next:
			t.Fatalf("%s written before the late reply to %s", r.Execute, req.Execute)
		default:
		}
		srv.reply(req, `"late"`)
		srv.reply(<-next, `"current"`)
		if got := <-result; got != "current" {
			t.Errorf("result %q, want current", got)
		}
	})
}

func TestQMPExecuteStopsWritingWhenContextEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c, _ := connectQMP(t) // the server no longer reads

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := c.execute(ctx, "system_powerdown", nil, nil); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("execute error %v, want %v", err, context.DeadlineExceeded)
		}
		// A command may have been written in part, so the connection is
		// unusable.
		if err := c.execute(t.Context(), "quit", nil, nil); err == nil {
			t.Error("execute after an interrupted write succeeded, want an error")
		}
	})
}

func TestQMPErrorWithoutIDEndsTheCommandInFlight(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// QEMU answers a request it cannot parse with an error that has no
		// id. Only one command is in flight, so the error is its reply.
		c, srv := connectQMP(t)
		go func() {
			srv.recv()
			srv.send(`{"error": {"class": "GenericError", "desc": "JSON parse error, invalid keyword 'x'"}}`)
			srv.reply(srv.recv(), `"next"`)
		}()
		var qerr *qmpError
		if err := c.execute(t.Context(), "query-status", nil, nil); !errors.As(err, &qerr) || qerr.Class != "GenericError" {
			t.Fatalf("execute error %v, want the GenericError", err)
		}
		var got string
		if err := c.execute(t.Context(), "query-status", nil, &got); err != nil || got != "next" {
			t.Errorf("next execute = %q, %v; want next", got, err)
		}
	})
}

func TestQMPConnectionLostWhileWaiting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c, srv := connectQMP(t)
		go func() {
			srv.recv()
			_ = srv.conn.Close()
		}()
		if err := c.execute(t.Context(), "query-status", nil, nil); err == nil {
			t.Error("execute succeeded after the connection was lost, want an error")
		}
		if err := c.execute(t.Context(), "query-status", nil, nil); err == nil {
			t.Error("execute succeeded on a lost connection, want an error")
		}
	})
}

func TestQMPHandshakeEndsWithContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		conn, _ := newFakeQMP(t) // the server never greets
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		c, err := newQMPClient(ctx, conn)
		if !errors.Is(err, context.DeadlineExceeded) {
			if c != nil {
				_ = c.close()
			}
			t.Fatalf("newQMPClient error %v, want %v", err, context.DeadlineExceeded)
		}
	})
}

func TestQMPHandshakeFailsWhenCapabilitiesAreRefused(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		conn, srv := newFakeQMP(t)
		go func() {
			srv.send(greeting)
			req := srv.recv()
			srv.send(`{"error": {"class": "GenericError", "desc": "Capabilities negotiation is already complete"}, "id": ` + string(req.ID) + `}`)
		}()
		if c, err := newQMPClient(t.Context(), conn); err == nil {
			_ = c.close()
			t.Fatal("newQMPClient succeeded, want an error")
		}
	})
}

func TestQMPExecuteAfterClose(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c, _ := connectQMP(t)
		if err := c.close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		if err := c.execute(t.Context(), "quit", nil, nil); err == nil {
			t.Error("execute after close succeeded, want an error")
		}
		if err := c.close(); err != nil {
			t.Errorf("second close: %v", err)
		}
	})
}

func TestQMPHandshakeSkipsTextBeforeGreeting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		conn, srv := newFakeQMP(t)
		go func() {
			srv.send("qemu-system-x86_64: warning: host doesn't support requested feature")
			srv.send("")
			srv.negotiate()
		}()
		c, err := newQMPClient(t.Context(), conn)
		if err != nil {
			t.Fatalf("newQMPClient: %v", err)
		}
		_ = c.close()
	})
}

func TestQMPHandshakeRejectsOtherServers(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, line string }{
		{"JSON without greeting", `{"return": {}}`},
		{"greeting without capabilities", `{"QMP": {"version": {}}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				conn, srv := newFakeQMP(t)
				go srv.send(tt.line)
				if c, err := newQMPClient(t.Context(), conn); err == nil {
					_ = c.close()
					t.Fatal("newQMPClient succeeded, want an error")
				}
			})
		})
	}
}
