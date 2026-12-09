package mount_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/CagoDev/cago/internal/mount"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// guestCommand is what the fake guest does for one exec request: it receives
// the command line and the session channel, and returns the exit status.
type guestCommand func(cmd string, ch ssh.Channel) uint32

// fakeGuest runs an SSH server in process, connected over an in-memory pipe,
// that runs run for every exec request, and returns a client connected to it.
func fakeGuest(t *testing.T, run guestCommand) *ssh.Client {
	t.Helper()
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostKey, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}
	_, userPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	userKey, err := ssh.NewSignerFromKey(userPriv)
	if err != nil {
		t.Fatal(err)
	}

	serverConfig := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if string(key.Marshal()) != string(userKey.PublicKey().Marshal()) {
				return nil, io.ErrUnexpectedEOF
			}
			return nil, nil
		},
	}
	serverConfig.AddHostKey(hostKey)

	serverEnd, clientEnd := bufferedPipe()
	go serveGuest(serverEnd, serverConfig, run)

	conn, chans, reqs, err := ssh.NewClientConn(clientEnd, "guest", &ssh.ClientConfig{
		User:            "cago",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(userKey)},
		HostKeyCallback: ssh.FixedHostKey(hostKey.PublicKey()),
	})
	if err != nil {
		t.Fatalf("ssh handshake: %v", err)
	}
	client := ssh.NewClient(conn, chans, reqs)
	t.Cleanup(func() { client.Close() })
	return client
}

func serveGuest(c net.Conn, config *ssh.ServerConfig, run guestCommand) {
	_, chans, reqs, err := ssh.NewServerConn(c, config)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			nc.Reject(ssh.UnknownChannelType, "only sessions")
			continue
		}
		ch, chReqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go serveSession(ch, chReqs, run)
	}
}

func serveSession(ch ssh.Channel, reqs <-chan *ssh.Request, run guestCommand) {
	defer ch.Close()
	for req := range reqs {
		if req.Type != "exec" {
			req.Reply(false, nil)
			continue
		}
		var payload struct{ Command string }
		if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
			req.Reply(false, nil)
			continue
		}
		req.Reply(true, nil)
		go ssh.DiscardRequests(reqs)
		status := run(payload.Command, ch)
		ch.SendRequest("exit-status", false, binary.BigEndian.AppendUint32(nil, status))
		return
	}
}

// halfCloser ends only the fake sshfs's output when the SFTP client is
// closed, as an exiting process does, and keeps the session channel open so
// that the exit status can still be sent.
type halfCloser struct{ ch ssh.Channel }

func (w halfCloser) Write(p []byte) (int, error) { return w.ch.Write(p) }
func (w halfCloser) Close() error                { return w.ch.CloseWrite() }

// sftpOverChannel acts as sshfs in passive mode does: it speaks SFTP as the
// client over the session's standard input and output.
func sftpOverChannel(t *testing.T, ch ssh.Channel) *sftp.Client {
	c, err := sftp.NewClientPipe(ch, halfCloser{ch})
	if err != nil {
		t.Errorf("fake sshfs: start SFTP client: %v", err)
		return nil
	}
	return c
}

// fakeSshfs is the behaviour of the fake sshfs process. It receives the
// session channel and a function to call once the mount is in place, and
// returns the exit status.
type fakeSshfs func(ch ssh.Channel, mounted func()) uint32

// guestWithSshfs returns a client of a fake guest that expects exactly the
// two commands Start runs: sshfsCmd runs sshfs, and waitCmd, the readiness
// check, succeeds once sshfs reports the mount and fails with status 124 (as
// timeout does) when sshfs exits first.
func guestWithSshfs(t *testing.T, sshfsCmd, waitCmd string, sshfs fakeSshfs) *ssh.Client {
	t.Helper()
	mounted, ended := make(chan struct{}), make(chan struct{})
	var once sync.Once
	return fakeGuest(t, func(cmd string, ch ssh.Channel) uint32 {
		switch cmd {
		case sshfsCmd:
			defer close(ended)
			return sshfs(ch, func() { once.Do(func() { close(mounted) }) })
		case waitCmd:
			select {
			case <-mounted:
				return 0
			case <-ended:
				return 124
			}
		}
		t.Errorf("unexpected guest command %q\nwant %q\n  or %q", cmd, sshfsCmd, waitCmd)
		return 1
	})
}

// Commands Start runs for the mount point /mnt/c/x.
const (
	sshfsCmdX = `fusermount3 -uz -- '/mnt/c/x' 2>/dev/null; ` +
		`sudo mkdir -p -- '/mnt/c/x' && sudo chown "$(id -u):$(id -g)" -- '/mnt/c/x' && ` +
		`exec sshfs -o slave -o idmap=user -o dcache_timeout=1 :/ '/mnt/c/x'`
	waitCmdX = `timeout 10 sh -c 'until mountpoint -q -- "$1"; do sleep 0.1; done' sh '/mnt/c/x'`
)

func TestStartRunsSshfsOverTheSession(t *testing.T) {
	t.Parallel()
	hostDir := t.TempDir()
	writeFile(t, filepath.Join(hostDir, "from-host.txt"), "host")
	const guestDir = "/mnt/e/it's here"
	const sshfsCmd = `fusermount3 -uz -- '/mnt/e/it'\''s here' 2>/dev/null; ` +
		`sudo mkdir -p -- '/mnt/e/it'\''s here' && sudo chown "$(id -u):$(id -g)" -- '/mnt/e/it'\''s here' && ` +
		`exec sshfs -o slave -o idmap=user -o dcache_timeout=1 :/ '/mnt/e/it'\''s here'`
	const waitCmd = `timeout 10 sh -c 'until mountpoint -q -- "$1"; do sleep 0.1; done' sh '/mnt/e/it'\''s here'`

	started := make(chan struct{})
	client := guestWithSshfs(t, sshfsCmd, waitCmd, func(ch ssh.Channel, mounted func()) uint32 {
		c := sftpOverChannel(t, ch)
		if c == nil {
			return 1
		}
		defer c.Close()
		if _, err := c.Stat("/"); err != nil {
			t.Errorf("fake sshfs: Stat(/): %v", err)
			return 1
		}
		mounted()
		<-started
		if got, err := readRemote(t, c, "/from-host.txt"); err != nil || got != "host" {
			t.Errorf("fake sshfs: read /from-host.txt = %q, %v; want %q, nil", got, err, "host")
		}
		f, err := c.Create("/from-guest.txt")
		if err != nil {
			t.Errorf("fake sshfs: Create: %v", err)
			return 1
		}
		f.Write([]byte("guest"))
		f.Close()
		return 0
	})

	m, err := mount.Start(context.Background(), client, hostDir, guestDir)
	close(started)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	<-m.Done()
	if err := m.Err(); err != nil {
		t.Errorf("mount ended with %v, want nil", err)
	}
	if got := readLocal(t, filepath.Join(hostDir, "from-guest.txt")); got != "guest" {
		t.Errorf("from-guest.txt on host = %q, want %q", got, "guest")
	}
}

func TestStartReportsSshfsFailure(t *testing.T) {
	t.Parallel()
	client := guestWithSshfs(t, sshfsCmdX, waitCmdX, func(ch ssh.Channel, _ func()) uint32 {
		io.WriteString(ch.Stderr(), "fuse: device not found, try 'modprobe fuse' first\n")
		return 1
	})

	m, err := mount.Start(context.Background(), client, t.TempDir(), "/mnt/c/x")
	if m != nil {
		t.Errorf("Start returned a mount, want only an error")
	}
	var exitErr *ssh.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitStatus() != 1 {
		t.Errorf("Start error = %v, want an *ssh.ExitError with status 1", err)
	}
	if err == nil || !strings.Contains(err.Error(), "modprobe fuse") {
		t.Errorf("Start error = %v, want it to include the sshfs error output", err)
	}
}

func TestStartReportsMissingSshfs(t *testing.T) {
	t.Parallel()
	client := guestWithSshfs(t, sshfsCmdX, waitCmdX, func(ch ssh.Channel, _ func()) uint32 {
		io.WriteString(ch.Stderr(), "sh: 1: exec: sshfs: not found\n")
		return 127 // the shell's status for a command that is not found
	})

	_, err := mount.Start(context.Background(), client, t.TempDir(), "/mnt/c/x")
	if !errors.Is(err, mount.ErrSSHFSMissing) {
		t.Errorf("Start error = %v, want ErrSSHFSMissing", err)
	}
}

func TestStartReportsSFTPProtocolFailure(t *testing.T) {
	t.Parallel()
	client := guestWithSshfs(t, sshfsCmdX, waitCmdX, func(ch ssh.Channel, _ func()) uint32 {
		// A packet of a type that does not exist, then wait for the server
		// to hang up, as sshfs would see a broken connection.
		ch.Write([]byte{0, 0, 0, 5, 200, 0, 0, 0, 1})
		io.Copy(io.Discard, ch)
		io.WriteString(ch.Stderr(), "remote host has disconnected\n")
		return 1
	})

	_, err := mount.Start(context.Background(), client, t.TempDir(), "/mnt/c/x")
	if err == nil || !strings.Contains(err.Error(), "sftp server:") {
		t.Errorf("Start error = %v, want it to include the SFTP server's error", err)
	}
	if err == nil || !strings.Contains(err.Error(), "remote host has disconnected") {
		t.Errorf("Start error = %v, want it to include the sshfs error output", err)
	}
}

func TestStartFailsWhenTheMountDoesNotAppear(t *testing.T) {
	t.Parallel()
	// sshfs is connected, but the mount point never appears. The readiness
	// check fails only once sshfs has finished the SFTP handshake: otherwise
	// Start could give up and close the session in the middle of it, which
	// the real check, failing only after its timeout, never does.
	connected, sshfsEnded := make(chan struct{}), make(chan struct{})
	client := fakeGuest(t, func(cmd string, ch ssh.Channel) uint32 {
		switch cmd {
		case waitCmdX:
			<-connected
			return 124 // timeout expired
		case sshfsCmdX:
			defer close(sshfsEnded)
			c := sftpOverChannel(t, ch)
			if c == nil {
				close(connected) // the error is reported; let Start go on
				return 1
			}
			close(connected)
			c.Wait() // until the host gives up on the mount
			return 0
		}
		t.Errorf("unexpected guest command %q", cmd)
		return 1
	})

	m, err := mount.Start(context.Background(), client, t.TempDir(), "/mnt/c/x")
	if err == nil || m != nil {
		t.Fatalf("Start = %v, %v; want an error", m, err)
	}
	if !strings.Contains(err.Error(), "did not appear") {
		t.Errorf("Start error = %v, want it to say that the mount did not appear", err)
	}
	<-sshfsEnded // sshfs was stopped
}

func TestCancellingTheContextEndsTheMount(t *testing.T) {
	t.Parallel()
	guestEnded := make(chan struct{})
	client := guestWithSshfs(t, sshfsCmdX, waitCmdX, func(ch ssh.Channel, mounted func()) uint32 {
		defer close(guestEnded)
		c := sftpOverChannel(t, ch)
		if c == nil {
			return 1
		}
		if _, err := c.Stat("/"); err != nil {
			t.Errorf("fake sshfs: Stat(/): %v", err)
		}
		mounted()
		// Like sshfs, keep serving the mount until the connection goes away.
		c.Wait()
		return 0
	})

	ctx, cancel := context.WithCancel(context.Background())
	m, err := mount.Start(ctx, client, t.TempDir(), "/mnt/c/x")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	select {
	case <-m.Done():
		t.Fatalf("mount ended before cancellation: %v", m.Err())
	default:
	}
	if err := m.Err(); err != nil {
		t.Errorf("Err() before the mount ended = %v, want nil", err)
	}
	cancel()
	<-m.Done()
	if err := m.Err(); !errors.Is(err, context.Canceled) {
		t.Errorf("Err() = %v, want context.Canceled", err)
	}
	<-guestEnded
}

func TestStartRejectsBadArguments(t *testing.T) {
	t.Parallel()
	ran := make(chan string, 16)
	client := fakeGuest(t, func(cmd string, _ ssh.Channel) uint32 {
		ran <- cmd
		return 0
	})

	if _, err := mount.Start(context.Background(), client, filepath.Join(t.TempDir(), "missing"), "/mnt/c/x"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Start with a missing host directory: error = %v, want not-exist", err)
	}
	for _, dir := range []string{"mnt/c/x", "/", "/mnt", "/mnt/", "/mnt/c/", "/mnt/../etc", "/mnt/c/../../etc", "/mnt//c", "/home/cago", "/mntx/c"} {
		if _, err := mount.Start(context.Background(), client, t.TempDir(), dir); err == nil {
			t.Errorf("Start with guest mount point %q succeeded, want an error", dir)
		}
	}
	select {
	case cmd := <-ran:
		t.Errorf("a guest command was run: %q", cmd)
	default:
	}
}
