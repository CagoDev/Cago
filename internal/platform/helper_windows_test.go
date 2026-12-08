package platform_test

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/CagoDev/cago/internal/platform"
)

// helperArg as the first argument makes the test binary act as a helper
// process instead of running tests.
const helperArg = "platform-helper"

func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == helperArg {
		os.Exit(runHelper(os.Args[2], os.Args[3:]))
	}
	os.Exit(m.Run())
}

// runHelper runs the helper behaviour mode with its arguments args and
// returns the exit code.
func runHelper(mode string, args []string) int {
	switch mode {
	case "block":
		// Block until the test closes standard input.
		_, _ = io.Copy(io.Discard, os.Stdin)
		return 0
	case "spawn":
		// Wait for the go-ahead, start a blocking grandchild that shares
		// standard input, report its pid, then block.
		if _, err := os.Stdin.Read(make([]byte, 1)); err != nil {
			return 1
		}
		p, err := platform.SpawnDetached(os.Args[0], []string{os.Args[0], helperArg, "block"},
			&os.ProcAttr{Files: []*os.File{os.Stdin, nil, os.Stderr}})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println(p.Pid)
		_, _ = io.Copy(io.Discard, os.Stdin)
		return 0
	case "self-job":
		// Put this process into a new job, start a blocking grandchild
		// without any job handling, report its pid, then block.
		job, err := platform.NewJob()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer job.Close()
		if err := job.AssignCurrentProcess(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		cmd := exec.Command(os.Args[0], helperArg, "block")
		cmd.Stdin = os.Stdin
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println(cmd.Process.Pid)
		_, _ = io.Copy(io.Discard, os.Stdin)
		return 0
	case "lock":
		// Lock the file args[0], report it, then block without unlocking.
		if _, err := platform.TryLock(args[0]); err != nil {
			fmt.Println(err)
			return 1
		}
		fmt.Println("locked")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return 0
	case "vt":
		if err := checkVirtualTerminalOutput(); err != nil {
			fmt.Println(err)
			return 1
		}
		fmt.Println("ok")
		return 0
	default:
		return 2
	}
}

// helper is a running helper process.
type helper struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.Reader
	exited chan struct{} // closed once the process has exited
}

// startHelper starts the test binary as a helper process running mode with
// arguments args. The process blocks at least until its standard input is
// closed; it is killed and waited for when the test ends.
func startHelper(t *testing.T, mode string, args ...string) *helper {
	t.Helper()
	// Plain OS pipes instead of StdinPipe/StdoutPipe: Wait runs concurrently
	// and must not close them while the test still uses them.
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], append([]string{helperArg, mode}, args...)...)
	cmd.Stdin = stdinR
	cmd.Stdout = stdoutW
	cmd.Stderr = os.Stderr
	err = cmd.Start()
	stdinR.Close()
	stdoutW.Close()
	if err != nil {
		stdinW.Close()
		stdoutR.Close()
		t.Fatalf("start helper: %v", err)
	}
	h := &helper{cmd: cmd, stdin: stdinW, stdout: stdoutR, exited: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(h.exited)
	}()
	t.Cleanup(func() {
		// Closing standard input also ends any process the helper passed it
		// on to.
		stdinW.Close()
		_ = cmd.Process.Kill()
		<-h.exited
		stdoutR.Close()
	})
	return h
}

// waitExited fails the test unless the helper exits before ctx is done.
func (h *helper) waitExited(t *testing.T, ctx context.Context) {
	t.Helper()
	select {
	case <-h.exited:
	case <-ctx.Done():
		t.Fatal("helper process did not exit")
	}
}

// testContext returns a context whose deadline guards against a test
// hanging. It never expires in a passing test.
func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}
