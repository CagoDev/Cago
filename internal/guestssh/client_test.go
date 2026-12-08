package guestssh_test

import (
	"context"
	"errors"
	"testing"

	"github.com/CagoDev/cago/internal/guestssh"
	"golang.org/x/crypto/ssh"
)

// connect generates a client key pair, starts an in-process server running h
// that authorizes that key, and connects to it with knownHostKey.
func connect(t *testing.T, h handler, knownHostKey []byte) (*guestssh.Client, *testServer, error) {
	t.Helper()
	keys := mustGenerateKey(t)
	srv := newTestServer(t, keys.AuthorizedKey, h)
	c, err := dial(t, srv, keys, knownHostKey)
	return c, srv, err
}

// dial connects to srv over an in-memory connection. The connection and the
// server are shut down when the test ends.
func dial(t *testing.T, srv *testServer, keys guestssh.KeyPair, knownHostKey []byte) (*guestssh.Client, error) {
	t.Helper()
	clientEnd, serverEnd := bufferedPipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.serve(serverEnd)
	}()
	c, err := guestssh.Connect(context.Background(), clientEnd, guestssh.Config{
		PrivateKey:   keys.PrivateKey,
		KnownHostKey: knownHostKey,
	})
	t.Cleanup(func() {
		if c != nil {
			c.Close()
		}
		clientEnd.Close()
		<-done
	})
	return c, err
}

// mustConnect connects to a new server running h, which presents the
// recorded host key, and fails the test if that does not succeed.
func mustConnect(t *testing.T, h handler) (*guestssh.Client, *testServer) {
	t.Helper()
	keys := mustGenerateKey(t)
	srv := newTestServer(t, keys.AuthorizedKey, h)
	c, err := dial(t, srv, keys, srv.hostKey())
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	return c, srv
}

func mustGenerateKey(t *testing.T) guestssh.KeyPair {
	t.Helper()
	k, err := guestssh.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	return k
}

func exitWith(status int) handler {
	return func(ssh.Channel) exit { return exit{status: status} }
}

func TestConnectAuthenticatesAsCagoWithGeneratedKey(t *testing.T) {
	t.Parallel()
	_, srv := mustConnect(t, exitWith(0))
	if got := srv.loggedUser(); got != "cago" {
		t.Errorf("user = %q, want %q", got, "cago")
	}
}

func TestConnectRequiresKnownHostKey(t *testing.T) {
	t.Parallel()
	_, srv, err := connect(t, exitWith(0), nil)
	if !errors.Is(err, guestssh.ErrNoKnownHostKey) {
		t.Fatalf("Connect error = %v, want ErrNoKnownHostKey", err)
	}
	if user := srv.loggedUser(); user != "" {
		t.Errorf("server authenticated user %q, want no handshake", user)
	}
}

func TestConnectWithDifferentKnownHostKeyFails(t *testing.T) {
	t.Parallel()
	other := newTestServer(t, mustGenerateKey(t).AuthorizedKey, exitWith(0))
	_, _, err := connect(t, exitWith(0), other.hostKey())
	if !errors.Is(err, guestssh.ErrHostKeyMismatch) {
		t.Fatalf("Connect error = %v, want ErrHostKeyMismatch", err)
	}
}

func TestConnectWithMatchingKnownHostKeySucceeds(t *testing.T) {
	t.Parallel()
	keys := mustGenerateKey(t)
	srv := newTestServer(t, keys.AuthorizedKey, exitWith(0))
	if _, err := dial(t, srv, keys, srv.hostKey()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
}

func TestConnectStopsWhenContextIsCanceled(t *testing.T) {
	t.Parallel()
	clientEnd, silentEnd := bufferedPipe() // the peer never sends its banner
	defer silentEnd.Close()
	conn := &readNotifyConn{Conn: clientEnd, reading: make(chan struct{})}
	key := mustGenerateKey(t).PrivateKey
	hostKey := mustGenerateKey(t).AuthorizedKey // any key: the peer never gets that far
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() {
		_, err := guestssh.Connect(ctx, conn, guestssh.Config{PrivateKey: key, KnownHostKey: hostKey})
		done <- err
	}()
	<-conn.reading // the handshake waits for the peer's banner
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Connect error = %v, want context.Canceled", err)
	}
}

func TestConnectAsksForTheRecordedKeyType(t *testing.T) {
	t.Parallel()
	for _, recorded := range []string{"ed25519", "ecdsa"} {
		t.Run(recorded, func(t *testing.T) {
			t.Parallel()
			keys := mustGenerateKey(t)
			srv := newTestServer(t, keys.AuthorizedKey, exitWith(0))
			known := srv.hostKey()
			ecdsaKey := srv.addECDSAHostKey(t) // preferred by x/crypto unless pinned
			if recorded == "ecdsa" {
				known = ecdsaKey
			}
			if _, err := dial(t, srv, keys, known); err != nil {
				t.Fatalf("Connect with recorded %s key: %v", recorded, err)
			}
		})
	}
}

func TestSSHClientSharesTheConnection(t *testing.T) {
	t.Parallel()
	c, srv := mustConnect(t, exitWith(0))
	s, err := c.SSHClient().NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	defer s.Close()
	if err := s.Run("sshfs"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := srv.session(0).command; got != "sshfs" {
		t.Errorf("exec command = %q, want %q", got, "sshfs")
	}
	c.Close()
	if _, err := c.SSHClient().NewSession(); err == nil {
		t.Error("NewSession after Client.Close succeeded, want an error")
	}
}
