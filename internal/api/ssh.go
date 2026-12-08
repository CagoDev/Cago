package api

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
)

// sshProtocol is the protocol token of the HTTP Upgrade that turns a request
// to /v1/ssh into a raw byte stream to the guest's SSH port.
const sshProtocol = "cago-ssh"

// serveSSH dials the guest's SSH port through b, switches the connection to
// sshProtocol and copies bytes in both directions until either side closes.
func serveSSH(b Backend) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !hasToken(r.Header, "Connection", "upgrade") || !hasToken(r.Header, "Upgrade", sshProtocol) {
			writeBadRequest(w, "expected Connection: Upgrade and Upgrade: "+sshProtocol)
			return
		}
		guest, err := b.DialSSH(r.Context())
		if err != nil {
			writeError(w, err)
			return
		}
		defer guest.Close()
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			writeError(w, fmt.Errorf("switch protocols: %w", err))
			return
		}
		defer conn.Close()
		_, _ = brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + sshProtocol + "\r\n\r\n")
		if brw.Flush() != nil {
			return
		}
		// brw.Reader may already hold bytes that the client sent after the
		// request.
		bridge(conn, brw.Reader, guest)
	}
}

// bridge copies clientR to guest and guest to client until either direction
// ends, then closes both connections; there is no half-close.
func bridge(client net.Conn, clientR io.Reader, guest net.Conn) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(guest, clientR)
		guest.Close()
		client.Close()
	}()
	_, _ = io.Copy(client, guest)
	client.Close()
	guest.Close()
	<-done
}

// hasToken reports whether the comma-separated values of header key in h
// contain token, compared case-insensitively.
func hasToken(h http.Header, key, token string) bool {
	for _, v := range h.Values(key) {
		for t := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}
	return false
}

// DialSSH returns a connection that is a raw byte stream to the guest's SSH
// port, bridged by the agent. Closing it closes the connection to the agent.
// ctx bounds only establishing the connection.
//
// Either side closing ends both directions: the stream has no half-close,
// which is fine for SSH, whose protocol signals the end of each channel
// itself.
func (c *Client) DialSSH(ctx context.Context) (net.Conn, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return nil, fmt.Errorf("dial ssh: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	uc, err := upgrade(ctx, conn)
	if !stop() {
		err = ctx.Err()
	}
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("dial ssh: %w", err)
	}
	return uc, nil
}

// upgrade sends the upgrade request on conn and reads the response.
func upgrade(ctx context.Context, conn net.Conn) (net.Conn, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, agentURL+"/v1/ssh", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", sshProtocol)
	if err := req.Write(conn); err != nil {
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		return nil, readError(resp)
	}
	if !hasToken(resp.Header, "Upgrade", sshProtocol) {
		return nil, fmt.Errorf("agent switched to protocol %q, want %q", resp.Header.Get("Upgrade"), sshProtocol)
	}
	return &upgradedConn{Conn: conn, r: br}, nil
}

// upgradedConn is a connection after a protocol switch. Reads first return
// the bytes that were buffered while reading the response.
type upgradedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *upgradedConn) Read(p []byte) (int, error) { return c.r.Read(p) }
