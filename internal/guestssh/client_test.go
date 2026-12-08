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

// mustConnect is connect for tests that expect the connection to succeed.
func mustConnect(t *testing.T, h handler) (*guestssh.Client, *testServer) {
	t.Helper()
	c, srv, err := connect(t, h, nil)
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

func TestConnectWithoutKnownHostKeyReportsPresentedKey(t *testing.T) {
	t.Parallel()
	c, srv := mustConnect(t, exitWith(0))
	if got, want := string(c.HostKey()), string(srv.hostKey()); got != want {
		t.Errorf("HostKey() = %q, want %q", got, want)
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
	c, err := dial(t, srv, keys, srv.hostKey())
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if got, want := string(c.HostKey()), string(srv.hostKey()); got != want {
		t.Errorf("HostKey() = %q, want %q", got, want)
	}
}

func TestConnectStopsWhenContextIsCanceled(t *testing.T) {
	t.Parallel()
	clientEnd, silentEnd := bufferedPipe() // the peer never sends its banner
	defer silentEnd.Close()
	conn := &readNotifyConn{Conn: clientEnd, reading: make(chan struct{})}
	key := mustGenerateKey(t).PrivateKey
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() {
		_, err := guestssh.Connect(ctx, conn, guestssh.Config{PrivateKey: key})
		done <- err
	}()
	<-conn.reading // the handshake waits for the peer's banner
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Connect error = %v, want context.Canceled", err)
	}
}

func TestConnectOnFirstUseRecordsEd25519HostKey(t *testing.T) {
	t.Parallel()
	keys := mustGenerateKey(t)
	srv := newTestServer(t, keys.AuthorizedKey, exitWith(0))
	srv.addECDSAHostKey(t)
	c, err := dial(t, srv, keys, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if got, want := string(c.HostKey()), string(srv.hostKey()); got != want {
		t.Errorf("HostKey() = %q, want the ed25519 key %q", got, want)
	}
}

func TestConnectVerifiesKnownHostKeyOfAnotherType(t *testing.T) {
	t.Parallel()
	keys := mustGenerateKey(t)
	srv := newTestServer(t, keys.AuthorizedKey, exitWith(0))
	ecdsaKey := srv.addECDSAHostKey(t)
	c, err := dial(t, srv, keys, ecdsaKey)
	if err != nil {
		t.Fatalf("Connect with recorded ECDSA key: %v", err)
	}
	if got := string(c.HostKey()); got != string(ecdsaKey) {
		t.Errorf("HostKey() = %q, want %q", got, ecdsaKey)
	}
}
