package agenttest_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CagoDev/cago/internal/mount"
	"golang.org/x/crypto/ssh"
)

// closed reports whether ch is closed, without waiting.
func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func TestGracefulShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newKeys(t)
		cfg := k.config()
		cfg.ShutdownDelay = 5 * time.Second
		m := startMachine(t, cfg)
		c := connect(t, m, k)
		command := startSession(t, c, false, "bash -lc 'cat'")
		shell := startSession(t, c, true, "")
		synctest.Wait()

		start := time.Now()
		stopped := make(chan error, 1)
		go func() { stopped <- m.Stop(context.Background()) }()

		// The guest's processes get SIGTERM at once: a command ends, an
		// interactive shell ignores it.
		if _, sig := command.end(t); sig != "TERM" {
			t.Errorf("command ended with signal %q, want TERM", sig)
		}
		if closed(m.Done()) {
			t.Error("Done closed before the shutdown was over")
		}
		if !shell.running() {
			t.Error("the interactive shell ended at once")
		}
		if _, err := m.DialGuest(context.Background(), 22); err == nil {
			t.Error("DialGuest succeeded during the shutdown")
		}

		if err := <-stopped; err != nil {
			t.Errorf("Stop = %v", err)
		}
		if d := time.Since(start); d != cfg.ShutdownDelay {
			t.Errorf("Stop took %v, want %v", d, cfg.ShutdownDelay)
		}
		// The remaining connection drops with the machine.
		var exitErr *ssh.ExitError
		if err := <-shell.ended; errors.As(err, &exitErr) {
			t.Errorf("the shell reported %v, want the connection dropped", err)
		}
		if err := m.Wait(); err != nil {
			t.Errorf("Wait = %v, want nil", err)
		}
	})
}

func TestStopHonoursItsContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := newKeys(t).config()
		cfg.ShutdownDelay = 5 * time.Second
		m := startMachine(t, cfg)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		start := time.Now()
		if err := m.Stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Stop with a 1s context = %v, want the context's error", err)
		}
		if d := time.Since(start); d != time.Second {
			t.Errorf("Stop returned after %v, want 1s", d)
		}
		if closed(m.Done()) {
			t.Error("Done closed before the shutdown was over")
		}
		// The shutdown goes on; a later Stop waits for it.
		if err := m.Stop(context.Background()); err != nil {
			t.Errorf("second Stop = %v", err)
		}
		if d := time.Since(start); d != cfg.ShutdownDelay {
			t.Errorf("machine exited after %v, want %v", d, cfg.ShutdownDelay)
		}
		if err := m.Wait(); err != nil {
			t.Errorf("Wait = %v, want nil", err)
		}
	})
}

func TestPowerOffTakesTheShutdownDelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newKeys(t)
		cfg := k.config()
		cfg.ShutdownDelay = 5 * time.Second
		m := startMachine(t, cfg)
		start := time.Now()
		startSession(t, connect(t, m, k), false, "sudo poweroff")
		<-m.Done()
		if d := time.Since(start); d != cfg.ShutdownDelay {
			t.Errorf("machine exited after %v, want %v", d, cfg.ShutdownDelay)
		}
		if err := m.Wait(); err != nil {
			t.Errorf("Wait = %v, want nil", err)
		}
	})
}

func TestCrashDuringShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := newKeys(t).config()
		cfg.ShutdownDelay = 5 * time.Second
		m := startMachine(t, cfg)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		m.Stop(ctx)
		cause := errors.New("power cut")
		m.Crash(cause)
		if err := m.Wait(); !errors.Is(err, cause) {
			t.Errorf("Wait = %v, want %v", err, cause)
		}
	})
}

func TestReboot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newKeys(t)
		cfg := k.config()
		cfg.BootDelay = 10 * time.Second
		cfg.CloudInitDelay = 5 * time.Second
		cfg.ShutdownDelay = 2 * time.Second
		m := startMachine(t, cfg)
		<-time.After(cfg.BootDelay + cfg.CloudInitDelay)
		e := mountEnv{m: m, ssh: connect(t, m, k), shell: guestsshClient(t, m, k)}
		mnt, _ := e.startMount(t, t.TempDir(), "/mnt/c/x")
		run(t, e.ssh, "tee /tmp/f", "x")

		startSession(t, e.ssh, false, "sudo reboot")
		start := time.Now()
		waitDropped(t, e.ssh)
		if d := time.Since(start); d != cfg.ShutdownDelay {
			t.Errorf("connection dropped after %v, want %v", d, cfg.ShutdownDelay)
		}
		<-mnt.Done()
		if closed(m.Done()) {
			t.Fatal("Done closed by a reboot")
		}
		if got := m.Mounts(); len(got) != 0 {
			t.Errorf("Mounts() = %q after the reboot, want none", got)
		}

		// The guest boots again; cloud-init has nothing left to do.
		if _, err := m.DialGuest(context.Background(), 22); err == nil {
			t.Error("DialGuest succeeded right after the reboot")
		}
		<-time.After(cfg.BootDelay - time.Since(start) + cfg.ShutdownDelay)
		c := connect(t, m, k)
		if r := run(t, c, "cloud-init status --wait", ""); !r.matches(result{stdout: "\nstatus: done\n"}) {
			t.Errorf("cloud-init after the reboot: %+v", r)
		}
		if r := run(t, c, "cat /tmp/f", ""); r.status != 1 {
			t.Errorf("/tmp survived the reboot: %+v", r)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if _, err := mount.Start(ctx, c, t.TempDir(), "/mnt/c/x"); err != nil {
			t.Errorf("mount after the reboot: %v", err)
		}
	})
}
