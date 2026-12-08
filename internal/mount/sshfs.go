package mount

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"sync"

	"github.com/CagoDev/cago/internal/vm"
	"golang.org/x/crypto/ssh"
)

// ErrSSHFSMissing reports that sshfs is not installed in the guest.
var ErrSSHFSMissing = errors.New("sshfs is not installed in the guest")

// errStopped is the internal result of a mount that Start stopped because
// the mount point did not appear.
var errStopped = errors.New("mount stopped")

// mountTimeout is how long, in seconds, Start waits in the guest for the
// mount point to appear after starting sshfs.
const mountTimeout = 10

// Mount is a host directory mounted in the guest with reverse sshfs. It stays
// mounted until the context passed to Start is cancelled or sshfs exits.
type Mount struct {
	done chan struct{}
	err  error
	stop context.CancelFunc
}

// Start mounts hostDir at guestDir, which must be a clean absolute path below
// /mnt. It runs sshfs in the guest over a new session of client, in passive
// mode, so that sshfs uses the session's standard input and output as its
// SFTP connection, and serves hostDir to it with Serve.
//
// Start returns once the mount point is mounted in the guest, or with an
// error if sshfs fails or the mount does not appear within 10 seconds. The
// returned Mount reports when the mount ends.
func Start(ctx context.Context, client *ssh.Client, hostDir, guestDir string) (*Mount, error) {
	if path.Clean(guestDir) != guestDir || !strings.HasPrefix(guestDir, "/mnt/") {
		return nil, fmt.Errorf("guest mount point %q is not a clean path below /mnt", guestDir)
	}
	h, err := newHandler(hostDir)
	if err != nil {
		return nil, err
	}
	m, err := start(ctx, client, h, guestDir)
	if err != nil {
		h.root.Close()
		return nil, err
	}
	if err := m.waitMounted(ctx, client, guestDir); err != nil {
		return nil, err
	}
	return m, nil
}

func start(ctx context.Context, client *ssh.Client, h *handler, guestDir string) (*Mount, error) {
	session, err := client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("open ssh session: %w", err)
	}
	stdin, err := session.StdinPipe()
	if err != nil {
		session.Close()
		return nil, fmt.Errorf("ssh session stdin: %w", err)
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		session.Close()
		return nil, fmt.Errorf("ssh session stdout: %w", err)
	}
	stderr := &tailBuffer{max: 4096}
	session.Stderr = stderr
	if err := session.Start(sshfsCommand(guestDir)); err != nil {
		session.Close()
		return nil, fmt.Errorf("start sshfs in the guest: %w", err)
	}

	mountCtx, stop := context.WithCancel(ctx)
	m := &Mount{done: make(chan struct{}), stop: stop}
	go func() {
		defer close(m.done)
		defer h.root.Close()
		defer stop()
		closeSession := context.AfterFunc(mountCtx, func() { session.Close() })
		defer closeSession()

		served := make(chan error, 1)
		go func() {
			served <- h.serve(context.Background(), sessionConn{Reader: stdout, WriteCloser: stdin})
		}()

		// When the session ends, its standard output reaches EOF, so the
		// server stops as well.
		waitErr := session.Wait()
		serveErr := <-served
		var exitErr *ssh.ExitError
		switch {
		case ctx.Err() != nil:
			m.err = ctx.Err()
		case mountCtx.Err() != nil && !errors.As(waitErr, &exitErr) && serveErr == nil:
			m.err = errStopped
		default:
			m.err = sshfsError(waitErr, serveErr, strings.TrimSpace(stderr.String()))
		}
	}()
	return m, nil
}

// waitMounted waits until guestDir is a mount point in the guest. If that
// fails, it stops the mount and returns why.
func (m *Mount) waitMounted(ctx context.Context, client *ssh.Client, guestDir string) error {
	session, err := client.NewSession()
	if err != nil {
		m.stop()
		<-m.done
		return fmt.Errorf("open ssh session: %w", err)
	}
	defer session.Close()
	ready := make(chan error, 1)
	go func() { ready <- session.Run(waitCommand(guestDir)) }()

	select {
	case err := <-ready:
		if err == nil {
			return nil
		}
		m.stop()
		<-m.done
		if m.err != nil && m.err != errStopped && !errors.Is(m.err, context.Canceled) {
			return m.err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("mount point %s did not appear in the guest: %w", guestDir, err)
	case <-m.done:
		if m.err != nil {
			return m.err
		}
		return errors.New("sshfs exited before the mount was ready")
	}
}

// sshfsError describes why sshfs ended, from the session result, the SFTP
// server's result and the end of sshfs's error output.
func sshfsError(waitErr, serveErr error, stderr string) error {
	var err error
	if waitErr != nil {
		err = fmt.Errorf("sshfs: %w", waitErr)
		if stderr != "" {
			err = fmt.Errorf("%w: %s", err, stderr)
		}
		var exitErr *ssh.ExitError
		if errors.As(waitErr, &exitErr) && exitErr.ExitStatus() == 127 {
			// The shell's status for a command it cannot find.
			err = fmt.Errorf("%w: %w", ErrSSHFSMissing, err)
		}
	}
	if serveErr != nil {
		if err == nil {
			return serveErr
		}
		return fmt.Errorf("%w; %w", err, serveErr)
	}
	return err
}

// sshfsCommand returns the guest command line that mounts the SFTP server at
// guestDir. It first lazily unmounts a stale mount left there by an earlier
// sshfs, creates the mount point (/mnt belongs to root) and gives it to the
// login user, then runs sshfs as that user:
//
//   - slave: passive mode, SFTP over standard input and output (the option
//     is also called passive since sshfs 3.7.0; both names are accepted).
//   - idmap=user: files owned by the server's user (all of them, see
//     fileInfo) appear to belong to the login user.
//   - dcache_timeout=1: cache attributes, names and link targets for one
//     second instead of twenty, so that changes made on the host show up
//     quickly.
//
// The mount is made without allow_other, so only the login user can use it;
// other users, root included, cannot access it.
//
// The remote path ":/" is the root of the SFTP server, the host directory.
func sshfsCommand(guestDir string) string {
	dir := vm.ShellQuote([]string{guestDir})
	return "fusermount3 -uz -- " + dir + " 2>/dev/null; " +
		"sudo mkdir -p -- " + dir + ` && sudo chown "$(id -u):$(id -g)" -- ` + dir + " && " +
		"exec sshfs -o slave -o idmap=user -o dcache_timeout=1 :/ " + dir
}

// waitCommand returns the guest command line that waits, for at most
// mountTimeout seconds, until guestDir is a mount point.
func waitCommand(guestDir string) string {
	return fmt.Sprintf("timeout %d sh -c %s sh %s", mountTimeout,
		vm.ShellQuote([]string{`until mountpoint -q -- "$1"; do sleep 0.1; done`}),
		vm.ShellQuote([]string{guestDir}))
}

// Done returns a channel that is closed when the mount has ended.
func (m *Mount) Done() <-chan struct{} { return m.done }

// Err returns nil until Done is closed. Afterwards it returns why the mount
// ended: nil if sshfs exited successfully, the context's error if the
// context was cancelled, or an error describing how sshfs or the session
// failed.
func (m *Mount) Err() error {
	select {
	case <-m.done:
		return m.err
	default:
		return nil
	}
}

// sessionConn joins the standard output (read) and standard input (write) of
// an SSH session into the connection the SFTP server uses.
type sessionConn struct {
	io.Reader
	io.WriteCloser
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if over := len(b.buf) - b.max; over > 0 {
		b.buf = b.buf[over:]
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}
