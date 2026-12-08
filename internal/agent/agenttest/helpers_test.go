package agenttest_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"strings"
	"testing"

	"github.com/CagoDev/cago/internal/agent/agenttest"
	"github.com/CagoDev/cago/internal/guestssh"
	"golang.org/x/crypto/ssh"
)

// keys are the SSH credentials of one stand-in machine.
type keys struct {
	host    ed25519.PrivateKey
	hostPub ssh.PublicKey
	user    ssh.Signer
	userPEM []byte // user's private key, OpenSSH PEM
}

func newKeys(t *testing.T) keys {
	t.Helper()
	_, host, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(host)
	if err != nil {
		t.Fatal(err)
	}
	_, userPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	user, err := ssh.NewSignerFromKey(userPriv)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(userPriv, "")
	if err != nil {
		t.Fatal(err)
	}
	return keys{host: host, hostPub: hostSigner.PublicKey(), user: user, userPEM: pem.EncodeToMemory(block)}
}

// config returns a stand-in configuration for k.
func (k keys) config() agenttest.Config {
	return agenttest.Config{HostKey: k.host, AuthorizedKey: k.user.PublicKey()}
}

// startMachine starts a stand-in for cfg and stops it when the test ends.
func startMachine(t *testing.T, cfg agenttest.Config) *agenttest.Machine {
	t.Helper()
	m := agenttest.New(cfg)
	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { m.Stop(context.Background()) })
	return m
}

// dialSSH opens an SSH connection to the machine's port 22 as user cago.
func dialSSH(m *agenttest.Machine, k keys, cfg *ssh.ClientConfig) (*ssh.Client, error) {
	conn, err := m.DialGuest(context.Background(), 22)
	if err != nil {
		return nil, err
	}
	if cfg == nil {
		cfg = &ssh.ClientConfig{
			User:            "cago",
			Auth:            []ssh.AuthMethod{ssh.PublicKeys(k.user)},
			HostKeyCallback: ssh.FixedHostKey(k.hostPub),
		}
	}
	c, chans, reqs, err := ssh.NewClientConn(conn, "guest", cfg)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return ssh.NewClient(c, chans, reqs), nil
}

func connect(t *testing.T, m *agenttest.Machine, k keys) *ssh.Client {
	t.Helper()
	c, err := dialSSH(m, k, nil)
	if err != nil {
		t.Fatalf("ssh: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// result is the outcome of one exec request.
type result struct {
	stdout, stderr string
	status         int
	signal         string
}

// run executes command with stdin and returns its outcome.
func run(t *testing.T, c *ssh.Client, command, stdin string) result {
	t.Helper()
	s, err := c.NewSession()
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	defer s.Close()
	var stdout, stderr bytes.Buffer
	s.Stdout, s.Stderr = &stdout, &stderr
	s.Stdin = bytes.NewBufferString(stdin)
	err = s.Run(command)
	r := result{stdout: stdout.String(), stderr: stderr.String()}
	var exitErr *ssh.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		r.status, r.signal = exitErr.ExitStatus(), exitErr.Signal()
	default:
		t.Fatalf("run %q: %v", command, err)
	}
	return r
}

// guestsshClient connects guestssh, as the CLI does, to the machine's SSH
// server.
func guestsshClient(t *testing.T, m *agenttest.Machine, k keys) *guestssh.Client {
	t.Helper()
	conn, err := m.DialGuest(context.Background(), 22)
	if err != nil {
		t.Fatal(err)
	}
	c, err := guestssh.Connect(context.Background(), conn, guestssh.Config{
		PrivateKey:   k.userPEM,
		KnownHostKey: ssh.MarshalAuthorizedKey(k.hostPub),
	})
	if err != nil {
		t.Fatalf("guestssh.Connect: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// matches reports whether r has want's standard output, status and signal,
// and an error output that contains want's (or none if want has none).
// Error messages are compared by substring, since a real guest's wording
// may vary.
func (r result) matches(want result) bool {
	if r.stdout != want.stdout || r.status != want.status || r.signal != want.signal {
		return false
	}
	if want.stderr == "" {
		return r.stderr == ""
	}
	return strings.Contains(r.stderr, want.stderr)
}
