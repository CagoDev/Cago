package app_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/vm"
)

func TestExecReturnsTheExitCodeOfTheCommand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		argv []string
		want int
	}{
		{[]string{"true"}, 0},
		{[]string{"false"}, 1},
		{[]string{"bash", "-c", "exit 3"}, 3},
		{[]string{"no-such-command"}, 127},
	} {
		t.Run(strings.Join(tc.argv, " "), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := newEnv(t)
				n := e.create("work")
				res, err := e.svc.Exec(context.Background(), n, tc.argv, app.SessionOptions{})
				if err != nil {
					t.Fatalf("Exec: %v", err)
				}
				if res.ExitCode != tc.want {
					t.Errorf("exit code = %d, want %d", res.ExitCode, tc.want)
				}
			})
		})
	}
}

func TestExecPassesArgumentsAndStreams(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.start("work")
		var out, errOut strings.Builder
		opts := app.SessionOptions{Stdout: &out, Stderr: &errOut}
		if _, err := e.svc.Exec(context.Background(), n, []string{"echo", "it's", "a  b;", "$HOME"}, opts); err != nil {
			t.Fatalf("Exec echo: %v", err)
		}
		if want := "it's a  b; $HOME\n"; out.String() != want {
			t.Errorf("echo printed %q, want %q", out.String(), want)
		}
		out.Reset()
		opts.Stdin = strings.NewReader("from stdin")
		if _, err := e.svc.Exec(context.Background(), n, []string{"cat"}, opts); err != nil {
			t.Fatalf("Exec cat: %v", err)
		}
		if out.String() != "from stdin" {
			t.Errorf("cat printed %q, want %q", out.String(), "from stdin")
		}
		out.Reset()
		if _, err := e.svc.Exec(context.Background(), n, []string{"bash", "-c", "echo oops >&2"}, app.SessionOptions{Stdout: &out, Stderr: &errOut}); err != nil {
			t.Fatalf("Exec: %v", err)
		}
		if out.String() != "" || errOut.String() != "oops\n" {
			t.Errorf("stdout %q, stderr %q, want only %q on stderr", out.String(), errOut.String(), "oops\n")
		}
	})
}

func TestExecMountsTheHostDirectoryAndRunsInIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		hostDir := t.TempDir()
		guestDir, err := vm.GuestPath(hostDir)
		if err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		res, err := e.svc.Exec(context.Background(), n, []string{"pwd"}, app.SessionOptions{HostDir: hostDir, Stdout: &out})
		if err != nil || res.ExitCode != 0 {
			t.Fatalf("Exec pwd = %+v, %v", res, err)
		}
		if out.String() != guestDir+"\n" {
			t.Errorf("pwd printed %q, want %q", out.String(), guestDir+"\n")
		}
		opts := app.SessionOptions{HostDir: hostDir, Stdin: strings.NewReader("written in the guest\n")}
		if res, err := e.svc.Exec(context.Background(), n, []string{"tee", "out.txt"}, opts); err != nil || res.ExitCode != 0 {
			t.Fatalf("Exec tee = %+v, %v", res, err)
		}
		got, err := os.ReadFile(filepath.Join(hostDir, "out.txt"))
		if err != nil {
			t.Fatalf("file written in the guest: %v", err)
		}
		if string(got) != "written in the guest\n" {
			t.Errorf("out.txt on the host = %q, want %q", got, "written in the guest\n")
		}
	})
}

// uncPath is a network path, which cannot be mounted.
const uncPath = `\\server\share\project`

func TestExecRefusesANetworkPath(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		var out strings.Builder
		_, err := e.svc.Exec(context.Background(), n, []string{"echo", "ran"}, app.SessionOptions{HostDir: uncPath, Stdout: &out})
		if !errors.Is(err, vm.ErrUnsupportedPath) {
			t.Fatalf("Exec = %v, want vm.ErrUnsupportedPath", err)
		}
		if out.String() != "" {
			t.Errorf("the command ran elsewhere: printed %q", out.String())
		}
	})
}

// terminal is a console for sessions with a PTY.
func terminal() *app.Terminal {
	return &app.Terminal{
		Type:    "xterm-256color",
		MakeRaw: func() (func() error, error) { return func() error { return nil }, nil },
		Size:    func() (int, int, error) { return 80, 24, nil },
	}
}

func TestEnterOpensAShellInTheHomeDirectory(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		var out strings.Builder
		res, err := e.svc.Enter(context.Background(), n, app.SessionOptions{
			Stdin: strings.NewReader("pwd\rexit 7\r"), Stdout: &out, Terminal: terminal(),
		})
		if err != nil {
			t.Fatalf("Enter: %v", err)
		}
		if res.ExitCode != 7 {
			t.Errorf("exit code = %d, want 7", res.ExitCode)
		}
		if res.Notice != "" {
			t.Errorf("notice = %q, want none", res.Notice)
		}
		if !strings.Contains(out.String(), "/home/cago\r\n") {
			t.Errorf("shell output %q does not show the home directory", out.String())
		}
	})
}

func TestEnterOpensTheShellInTheMountedDirectory(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		hostDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(hostDir, "notes.txt"), []byte("host notes"), 0o644); err != nil {
			t.Fatal(err)
		}
		guestDir, err := vm.GuestPath(hostDir)
		if err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		res, err := e.svc.Enter(context.Background(), n, app.SessionOptions{
			HostDir: hostDir, Stdin: strings.NewReader("pwd\rcat notes.txt\rexit\r"), Stdout: &out, Terminal: terminal(),
		})
		if err != nil || res.ExitCode != 0 || res.Notice != "" {
			t.Fatalf("Enter = %+v, %v; want exit code 0 without notice", res, err)
		}
		if !strings.Contains(out.String(), guestDir+"\r\n") || !strings.Contains(out.String(), "host notes") {
			t.Errorf("shell output %q does not show %s and the host file", out.String(), guestDir)
		}
	})
}

func TestEnterFallsBackToTheHomeDirectoryOnANetworkPath(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		var out strings.Builder
		res, err := e.svc.Enter(context.Background(), n, app.SessionOptions{
			HostDir: uncPath, Stdin: strings.NewReader("pwd\rexit\r"), Stdout: &out, Terminal: terminal(),
		})
		if err != nil {
			t.Fatalf("Enter: %v", err)
		}
		if !strings.Contains(res.Notice, uncPath) || !strings.Contains(res.Notice, "cannot be mounted") {
			t.Errorf("notice = %q, want one saying that %s cannot be mounted", res.Notice, uncPath)
		}
		if !strings.Contains(out.String(), "/home/cago\r\n") {
			t.Errorf("shell output %q does not show the home directory", out.String())
		}
	})
}

func TestExecReportsASignalAs128PlusItsNumber(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.start("work")
		// Ctrl-C on the PTY interrupts cat with SIGINT (2).
		res, err := e.svc.Exec(context.Background(), n, []string{"cat"}, app.SessionOptions{
			Stdin: strings.NewReader("\x03"), Terminal: terminal(),
		})
		if err != nil {
			t.Fatalf("Exec: %v", err)
		}
		if res.ExitCode != 128+2 {
			t.Errorf("exit code = %d, want %d", res.ExitCode, 128+2)
		}
	})
}

func TestCancellationEndsTheOperation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		desc string
		run  func(ctx context.Context, e *env, n vm.Name, stdin io.Reader) error
		boot bool // whether the VM is started first
	}{
		{"start", func(ctx context.Context, e *env, n vm.Name, _ io.Reader) error {
			return e.svc.Start(ctx, n, nil)
		}, false},
		{"exec", func(ctx context.Context, e *env, n vm.Name, stdin io.Reader) error {
			_, err := e.svc.Exec(ctx, n, []string{"cat"}, app.SessionOptions{Stdin: stdin})
			return err
		}, true},
		{"enter", func(ctx context.Context, e *env, n vm.Name, stdin io.Reader) error {
			_, err := e.svc.Enter(ctx, n, app.SessionOptions{Stdin: stdin, Terminal: terminal()})
			return err
		}, true},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := newEnv(t)
				n := e.create("work")
				if tc.boot {
					if err := e.svc.Start(context.Background(), n, nil); err != nil {
						t.Fatal(err)
					}
				}
				stdin, w := io.Pipe() // input that never ends
				defer w.Close()
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan error, 1)
				go func() { done <- tc.run(ctx, e, n, stdin) }()
				synctest.Wait()
				select {
				case err := <-done:
					t.Fatalf("returned %v before the cancellation", err)
				default:
				}
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Errorf("after cancellation: %v, want context.Canceled", err)
				}
			})
		})
	}
}
