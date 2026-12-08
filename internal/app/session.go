package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/CagoDev/cago/internal/guestssh"
	"github.com/CagoDev/cago/internal/vm"
)

// Terminal is the local console a session with a PTY is attached to; see
// Console.
type Terminal = guestssh.Terminal

// Console returns a Terminal backed by the process console: in is put into
// raw mode while the session runs, and the size of out is reported to the
// virtual machine. termType is the terminal type, such as "xterm-256color".
// in and out must be the console files themselves (os.Stdin and
// os.Stdout, or the console files that the TUI hands over), because raw
// mode and the size are properties of the console handles. Callers that
// need another console build a Terminal themselves.
func Console(in, out *os.File, termType string) *Terminal {
	return guestssh.Console(in, out, termType)
}

// SessionOptions describes the local side of Enter and Exec.
type SessionOptions struct {
	// HostDir, if not empty, is the absolute path of a host directory to
	// mount in the virtual machine (architecture §2.4); the session starts
	// in its path there. Otherwise the session starts in the home
	// directory.
	HostDir string
	// Stdin is forwarded to the program in the virtual machine; nil means
	// empty input. Stdout and Stderr receive its output; nil discards it.
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	// Terminal, if not nil, attaches the session to a PTY. It is required by
	// Enter. Without it, the output streams stay separate.
	Terminal *Terminal
	// Progress, if not nil, receives the boot stages if the virtual machine
	// has to be started first.
	Progress func(vm.Progress)
}

// SessionResult is how a session ended.
type SessionResult struct {
	// ExitCode is the exit code for the cago process: the program's exit
	// status, or 128 plus the number of the signal that ended it
	// (architecture §2.5).
	ExitCode int
	// Notice, if not empty, is a message for the user about how the session
	// differs from what was asked, for example that a network path was not
	// mounted and the shell opened in the home directory instead.
	Notice string
}

// Enter opens an interactive login shell in the virtual machine called
// name, attached to opts.Terminal, starting the virtual machine first if
// needed, and waits for the shell to end. The shell starts in the guest
// path of opts.HostDir, which is mounted, or else in the home directory.
//
// A host directory that cannot be mounted, such as a network (UNC) path, is
// not mounted: the shell opens in the home directory and the result carries
// a notice saying so (architecture §2.4). An error is returned only if Cago
// itself fails.
func (s *Service) Enter(ctx context.Context, name vm.Name, opts SessionOptions) (SessionResult, error) {
	if opts.Terminal == nil {
		return SessionResult{}, errors.New("enter: an interactive shell needs a terminal")
	}
	if err := s.Start(ctx, name, opts.Progress); err != nil {
		return SessionResult{}, err
	}
	var res SessionResult
	dir, err := s.mount(ctx, name, opts.HostDir)
	if errors.Is(err, vm.ErrUnsupportedPath) {
		res.Notice = fmt.Sprintf("%s cannot be mounted (network and device paths are not supported); the shell opens in the home directory", opts.HostDir)
		err = nil
	}
	if err != nil {
		return SessionResult{}, err
	}
	client, err := s.connect(ctx, name)
	if err != nil {
		return SessionResult{}, err
	}
	defer client.Close()
	status, err := client.Shell(ctx, guestOptions(opts, dir))
	if err != nil {
		return SessionResult{}, fmt.Errorf("shell in %s: %w", name, err)
	}
	res.ExitCode = status.Code
	return res, nil
}

// Exec runs the command argv in the virtual machine called name, starting
// the virtual machine first if needed, and waits for it to end. Every
// argument is passed to the command literally. An error is returned only if
// Cago itself fails; the command's own failure is its exit code.
func (s *Service) Exec(ctx context.Context, name vm.Name, argv []string, opts SessionOptions) (SessionResult, error) {
	if len(argv) == 0 {
		return SessionResult{}, fmt.Errorf("run a command in %s: no command given", name)
	}
	if err := s.Start(ctx, name, opts.Progress); err != nil {
		return SessionResult{}, err
	}
	dir, err := s.mount(ctx, name, opts.HostDir)
	if err != nil {
		return SessionResult{}, err
	}
	client, err := s.connect(ctx, name)
	if err != nil {
		return SessionResult{}, err
	}
	defer client.Close()
	status, err := client.Exec(ctx, vm.ShellQuote(argv), guestOptions(opts, dir))
	if err != nil {
		return SessionResult{}, fmt.Errorf("run the command in %s: %w", name, err)
	}
	return SessionResult{ExitCode: status.Code}, nil
}

// mount makes the host directory hostDir reachable in the running virtual
// machine called name and returns its path there; an empty hostDir yields
// an empty path. A host directory that cannot be mounted, such as a network
// path, yields an error wrapping vm.ErrUnsupportedPath.
func (s *Service) mount(ctx context.Context, name vm.Name, hostDir string) (string, error) {
	if hostDir == "" {
		return "", nil
	}
	dir, err := s.client(name).EnsureMount(ctx, hostDir)
	if err != nil {
		return "", fmt.Errorf("mount %s in %s: %w", hostDir, name, err)
	}
	return dir, nil
}

// connect connects to the SSH server of the running virtual machine called
// name, verifying its recorded host key.
func (s *Service) connect(ctx context.Context, name vm.Name) (*guestssh.Client, error) {
	private, err := os.ReadFile(s.userKeyPath())
	if err != nil {
		return nil, fmt.Errorf("connect to %s: user SSH key: %w", name, err)
	}
	known, err := os.ReadFile(s.cfg.Store.VMPaths(name).KnownHosts)
	if err != nil {
		return nil, fmt.Errorf("connect to %s: recorded host key: %w", name, err)
	}
	conn, err := s.client(name).DialSSH(ctx)
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", name, err)
	}
	client, err := guestssh.Connect(ctx, conn, guestssh.Config{PrivateKey: private, KnownHostKey: known})
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", name, err)
	}
	return client, nil
}

// guestOptions returns the guestssh options for opts with the working
// directory dir.
func guestOptions(opts SessionOptions, dir string) guestssh.Options {
	return guestssh.Options{Dir: dir, Stdin: opts.Stdin, Stdout: opts.Stdout, Stderr: opts.Stderr, Terminal: opts.Terminal}
}
