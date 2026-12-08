package platform_test

import (
	"context"
	"io"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/CagoDev/cago/internal/platform"
	"golang.org/x/sys/windows"
)

// networkSID is the well-known SID of users logged on over the network.
const networkSID = "S-1-5-2"

// testPipeName returns a pipe name that no other test uses.
func testPipeName(t *testing.T) string {
	t.Helper()
	return platform.PipeName(t.TempDir(), "test")
}

func listenPipe(t *testing.T, name string) net.Listener {
	t.Helper()
	l, err := platform.ListenPipe(name)
	if err != nil {
		t.Fatalf("ListenPipe(%q): %v", name, err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func TestPipeRoundTrip(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	name := testPipeName(t)
	l := listenPipe(t, name)

	// The server echoes one message back in upper case.
	served := make(chan error, 1)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			served <- err
			return
		}
		defer conn.Close()
		buf := make([]byte, 5)
		if _, err := io.ReadFull(conn, buf); err != nil {
			served <- err
			return
		}
		for i, b := range buf {
			buf[i] = b - 'a' + 'A'
		}
		_, err = conn.Write(buf)
		served <- err
	}()

	conn, err := platform.DialPipe(ctx, name)
	if err != nil {
		t.Fatalf("DialPipe: %v", err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("hello")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	got := make([]byte, 5)
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatalf("Read: %v", err)
	}
	if string(got) != "HELLO" {
		t.Errorf("got %q, want %q", got, "HELLO")
	}
	if err := <-served; err != nil {
		t.Errorf("server: %v", err)
	}
}

func TestListenPipeFailsWhenPipeExists(t *testing.T) {
	t.Parallel()

	name := testPipeName(t)
	listenPipe(t, name)

	l, err := platform.ListenPipe(name)
	if err == nil {
		l.Close()
		t.Fatal("second ListenPipe on the same name succeeded, want error")
	}
}

func TestListenPipeGrantsAccessToCurrentUserOnly(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	name := testPipeName(t)
	l := listenPipe(t, name)
	go func() {
		if conn, err := l.Accept(); err == nil {
			conn.Close()
		}
	}()
	conn, err := platform.DialPipe(ctx, name)
	if err != nil {
		t.Fatalf("DialPipe: %v", err)
	}
	defer conn.Close()
	f, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		t.Fatalf("connection %T has no handle", conn)
	}

	aces, protected := securityOfHandle(t, windows.Handle(f.Fd()))
	want := []ace{
		{typ: windows.ACCESS_DENIED_ACE_TYPE, mask: fileAllAccess, sid: networkSID},
		{typ: windows.ACCESS_ALLOWED_ACE_TYPE, mask: fileAllAccess, sid: currentUserSID(t)},
	}
	if !slices.Equal(aces, want) {
		t.Errorf("pipe DACL = %+v, want %+v", aces, want)
	}
	if !protected {
		t.Error("pipe DACL is not protected")
	}
}
