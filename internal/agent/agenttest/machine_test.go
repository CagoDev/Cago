package agenttest_test

import (
	"context"
	"errors"
	"net"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CagoDev/cago/internal/agent/agenttest"
	"golang.org/x/crypto/ssh"
)

func TestExecReturnsExitStatus(t *testing.T) {
	t.Parallel()
	k := newKeys(t)
	m := startMachine(t, k.config())
	c := connect(t, m, k)
	if r := run(t, c, "exit 3", ""); r.status != 3 {
		t.Errorf("exit 3: status %d, want 3", r.status)
	}
}

func TestPresentsOnlyTheConfiguredHostKey(t *testing.T) {
	t.Parallel()
	k := newKeys(t)
	m := startMachine(t, k.config())
	var offered []string
	_, err := dialSSH(m, k, &ssh.ClientConfig{
		User: "cago",
		Auth: []ssh.AuthMethod{ssh.PublicKeys(k.user)},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			offered = append(offered, string(key.Marshal()))
			return errors.New("stop")
		},
		HostKeyAlgorithms: []string{ssh.KeyAlgoECDSA256, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoED25519},
	})
	if err == nil {
		t.Fatal("handshake succeeded although the host key was rejected")
	}
	if len(offered) != 1 || offered[0] != string(k.hostPub.Marshal()) {
		t.Errorf("offered host keys %d, want exactly the configured key", len(offered))
	}
	_, err = dialSSH(m, k, &ssh.ClientConfig{
		User:              "cago",
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(k.user)},
		HostKeyCallback:   ssh.InsecureIgnoreHostKey(),
		HostKeyAlgorithms: []string{ssh.KeyAlgoECDSA256, ssh.KeyAlgoRSASHA256},
	})
	if err == nil {
		t.Error("handshake without ed25519 host key algorithm succeeded")
	}
}

func TestRejectsOtherUsersAndKeys(t *testing.T) {
	t.Parallel()
	k := newKeys(t)
	m := startMachine(t, k.config())
	other := newKeys(t)
	for _, tc := range []struct {
		name string
		user string
		key  ssh.Signer
	}{
		{"other key", "cago", other.user},
		{"other user", "root", k.user},
	} {
		c, err := dialSSH(m, k, &ssh.ClientConfig{
			User:            tc.user,
			Auth:            []ssh.AuthMethod{ssh.PublicKeys(tc.key)},
			HostKeyCallback: ssh.FixedHostKey(k.hostPub),
		})
		if err == nil {
			c.Close()
			t.Errorf("%s: login succeeded", tc.name)
		}
	}
}

func TestFailingStart(t *testing.T) {
	t.Parallel()
	cfg := newKeys(t).config()
	cfg.StartError = errors.New("no accelerator")
	m := agenttest.New(cfg)
	if err := m.Start(context.Background()); !errors.Is(err, cfg.StartError) {
		t.Fatalf("Start = %v, want %v", err, cfg.StartError)
	}
	select {
	case <-m.Done():
	default:
		t.Error("Done not closed after a failed start")
	}
	if err := m.Wait(); !errors.Is(err, cfg.StartError) {
		t.Errorf("Wait = %v, want %v", err, cfg.StartError)
	}
	if err := m.Stop(context.Background()); err != nil {
		t.Errorf("Stop = %v", err)
	}
	if _, err := m.DialGuest(context.Background(), 22); err == nil {
		t.Error("DialGuest after a failed start succeeded")
	}
}

func TestStartTwiceFails(t *testing.T) {
	t.Parallel()
	m := startMachine(t, newKeys(t).config())
	if err := m.Start(context.Background()); err == nil {
		t.Error("second Start succeeded")
	}
}

func TestBeforeStart(t *testing.T) {
	t.Parallel()
	m := agenttest.New(newKeys(t).config())
	if err := m.Wait(); err == nil {
		t.Error("Wait before Start returned nil")
	}
	if err := m.Stop(context.Background()); err != nil {
		t.Errorf("Stop before Start = %v", err)
	}
	if _, err := m.DialGuest(context.Background(), 22); err == nil {
		t.Error("DialGuest before Start succeeded")
	}
}

// waitDropped fails the test unless the SSH connection c ends.
func waitDropped(t *testing.T, c *ssh.Client) {
	t.Helper()
	dropped := make(chan struct{})
	go func() {
		c.Wait()
		close(dropped)
	}()
	select {
	case <-dropped:
	case <-time.After(time.Minute):
		t.Error("SSH connection still open")
	}
}

func TestStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newKeys(t)
		m := startMachine(t, k.config())
		c := connect(t, m, k)
		if err := m.Stop(context.Background()); err != nil {
			t.Fatalf("Stop = %v", err)
		}
		select {
		case <-m.Done():
		default:
			t.Error("Done not closed after Stop")
		}
		if err := m.Wait(); err != nil {
			t.Errorf("Wait after Stop = %v, want nil", err)
		}
		waitDropped(t, c)
		if err := m.Stop(context.Background()); err != nil {
			t.Errorf("second Stop = %v", err)
		}
		if _, err := m.DialGuest(context.Background(), 22); err == nil {
			t.Error("DialGuest after Stop succeeded")
		}
	})
}

func TestCrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newKeys(t)
		m := startMachine(t, k.config())
		c := connect(t, m, k)
		cause := errors.New("triple fault")
		m.Crash(cause)
		select {
		case <-m.Done():
		default:
			t.Error("Done not closed after Crash")
		}
		if err := m.Wait(); !errors.Is(err, cause) {
			t.Errorf("Wait after Crash = %v, want %v", err, cause)
		}
		waitDropped(t, c)
		if err := m.Stop(context.Background()); err != nil {
			t.Errorf("Stop after Crash = %v", err)
		}
		if err := m.Wait(); !errors.Is(err, cause) {
			t.Errorf("Wait after Crash and Stop = %v, want %v", err, cause)
		}
	})
}

func TestPowerOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newKeys(t)
		m := startMachine(t, k.config())
		c := connect(t, m, k)
		other := connect(t, m, k)
		s, err := c.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Start("sudo poweroff"); err != nil {
			t.Fatal(err)
		}
		<-m.Done()
		if err := m.Wait(); err != nil {
			t.Errorf("Wait after the guest powered off = %v, want nil (a clean shutdown)", err)
		}
		waitDropped(t, other)
		if err := m.Stop(context.Background()); err != nil {
			t.Errorf("Stop after power off = %v", err)
		}
	})
}

func TestGuestConnectionReadDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := startMachine(t, newKeys(t).config())
		conn, err := m.DialGuest(context.Background(), 22)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		start := time.Now()
		if err := conn.SetReadDeadline(start.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		// The server sends its banner and key exchange offer, then waits
		// for the client's banner, which never comes.
		buf := make([]byte, 4096)
		for err == nil {
			_, err = conn.Read(buf)
		}
		if !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(start) != time.Second {
			t.Errorf("Read = %v after %v, want deadline exceeded after 1s", err, time.Since(start))
		}
		if err := conn.SetReadDeadline(time.Time{}); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Write([]byte("SSH-2.0-test\r\n")); err != nil {
			t.Fatal(err)
		}
	})
}

// dialTime dials port and returns the error and how long the dial took.
func dialTime(m *agenttest.Machine, ctx context.Context, port uint16) (time.Duration, error) {
	start := time.Now()
	conn, err := m.DialGuest(ctx, port)
	if err == nil {
		conn.Close()
	}
	return time.Since(start), err
}

func TestDialGuestRefusesOtherPorts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := startMachine(t, newKeys(t).config())
		if d, err := dialTime(m, context.Background(), 80); err == nil || d != 0 {
			t.Errorf("DialGuest(80) = %v after %v, want an immediate error (port closed)", err, d)
		}
	})
}

func TestDialGuestWhileBooting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newKeys(t)
		cfg := k.config()
		cfg.BootDelay = 30 * time.Second
		m := startMachine(t, cfg)
		booted := time.Now()
		ctx := context.Background()

		// Before the guest's network is up, a dial fails like one to an
		// unreachable host: after a while, or when ctx ends.
		if d, err := dialTime(m, ctx, 22); err == nil || d != 3*time.Second {
			t.Errorf("DialGuest at boot = %v after %v, want an error after 3s", err, d)
		}
		short, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		if d, err := dialTime(m, short, 22); !errors.Is(err, context.DeadlineExceeded) || d != time.Second {
			t.Errorf("DialGuest at boot with a 1s context = %v after %v, want the deadline after 1s", err, d)
		}

		// Then the port is closed until sshd runs: the dial fails at once.
		<-time.After(16*time.Second - time.Since(booted))
		if d, err := dialTime(m, ctx, 22); err == nil || d != 0 {
			t.Errorf("DialGuest later in the boot = %v after %v, want an immediate error", err, d)
		}

		<-time.After(14 * time.Second)
		c := connect(t, m, k)
		if r := run(t, c, "exit 0", ""); r.status != 0 {
			t.Errorf("status %d after boot, want 0", r.status)
		}
	})
}
