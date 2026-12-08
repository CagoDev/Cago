package qemu

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestPipeConnCloseDoesNotBlockAndReadEnds(t *testing.T) {
	t.Parallel()

	// On Windows, closing a pipe usually interrupts a pending read, but not
	// always: if Close comes just before the read enters the system call,
	// Close waits until the read returns. So pipeConn.Close must not block,
	// and the read ends at the latest when QEMU's end of the pipe closes,
	// which it does when QEMU exits or is killed.
	//
	// Real pipes block in the operating system, so this test runs outside a
	// synctest bubble, with a deadline that ends a hang.
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdinR.Close()
	conn := pipeConn{r: stdoutR, w: stdinW}

	read := make(chan error, 1)
	go func() {
		_, err := conn.Read(make([]byte, 1))
		read <- err
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	closed := make(chan error, 1)
	go func() { closed <- conn.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Errorf("Close: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("Close blocked")
	}

	_ = stdoutW.Close() // QEMU exits
	select {
	case err := <-read:
		if err == nil {
			t.Error("Read after Close succeeded, want an error")
		}
	case <-ctx.Done():
		t.Fatal("Read still blocked after QEMU's end closed")
	}
}
