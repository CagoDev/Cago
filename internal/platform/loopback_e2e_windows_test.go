//go:build e2e && windows

package platform_test

// This test needs real loopback sockets, which fast tests must not open, so
// it only runs in the end-to-end suite (go test -tags e2e).

import (
	"net"
	"os"
	"testing"

	"github.com/CagoDev/cago/internal/platform"
)

func TestLoopbackPeerPID(t *testing.T) {
	t.Parallel()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			close(accepted)
			return
		}
		accepted <- conn
	}()
	client, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, ok := <-accepted
	if !ok {
		t.Fatal("accept failed")
	}
	defer server.Close()

	// Both ends belong to this process. Telling the two rows apart is
	// covered by the table parsing tests.
	for name, conn := range map[string]net.Conn{"server": server, "client": client} {
		pid, err := platform.LoopbackPeerPID(conn)
		if err != nil {
			t.Fatalf("%s: LoopbackPeerPID: %v", name, err)
		}
		if pid != os.Getpid() {
			t.Errorf("%s: LoopbackPeerPID = %d, want %d", name, pid, os.Getpid())
		}
	}
}
