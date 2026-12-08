package agent_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CagoDev/cago/internal/agent/agenttest"
	"github.com/CagoDev/cago/internal/api"
	"github.com/CagoDev/cago/internal/guestssh"
	"github.com/CagoDev/cago/internal/vm"
)

func TestEnsureMountAndDialSSHNeedARunningVM(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		release := h.startGated()
		defer release()

		if _, err := h.client.EnsureMount(context.Background(), t.TempDir()); !errors.Is(err, api.ErrNotRunning) {
			t.Errorf("EnsureMount while starting = %v, want ErrNotRunning", err)
		}
		if conn, err := h.client.DialSSH(context.Background()); !errors.Is(err, api.ErrNotRunning) {
			if conn != nil {
				conn.Close()
			}
			t.Errorf("DialSSH while starting = %v, want ErrNotRunning", err)
		}
	})
}

func TestEnsureMountMountsTheDirectory(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.boot()
		hostDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(hostDir, "hello.txt"), []byte("from the host"), 0o644); err != nil {
			t.Fatal(err)
		}
		want, err := vm.GuestPath(hostDir)
		if err != nil {
			t.Fatal(err)
		}

		guestDir, err := h.client.EnsureMount(context.Background(), hostDir)
		if err != nil {
			t.Fatalf("EnsureMount: %v", err)
		}
		if guestDir != want {
			t.Errorf("EnsureMount = %q, want %q", guestDir, want)
		}
		if got := h.machine.Mounts(); !slices.Equal(got, []string{want}) {
			t.Errorf("guest mounts = %q, want [%q]", got, want)
		}
		var out strings.Builder
		if _, err := h.guestShell().Exec(context.Background(), "cat hello.txt", guestssh.Options{Dir: guestDir, Stdout: &out}); err != nil {
			t.Fatalf("Exec: %v", err)
		}
		if out.String() != "from the host" {
			t.Errorf("cat hello.txt in the guest = %q, want %q", out.String(), "from the host")
		}
	})
}

// sshfsSessions counts the sessions in which the guest ran sshfs.
func sshfsSessions(h *harness) int {
	n := 0
	for _, s := range h.machine.Sessions() {
		if strings.Contains(s.Command, "sshfs") {
			n++
		}
	}
	return n
}

func TestEnsureMountReusesAMountThatContainsTheDirectory(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.boot()
		hostDir := t.TempDir()
		if err := os.Mkdir(filepath.Join(hostDir, "Sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		root, err := vm.GuestPath(hostDir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.client.EnsureMount(context.Background(), hostDir); err != nil {
			t.Fatalf("EnsureMount: %v", err)
		}

		for _, tc := range []struct{ hostDir, want string }{
			{hostDir, root},
			{hostDir + `\`, root},
			{filepath.Join(hostDir, "Sub"), root + "/Sub"},
			// The mount's own spelling is kept, the rest as written.
			{strings.ToUpper(hostDir) + `\Sub`, root + "/Sub"},
			{strings.ToLower(hostDir), root},
		} {
			got, err := h.client.EnsureMount(context.Background(), tc.hostDir)
			if err != nil {
				t.Errorf("EnsureMount(%q): %v", tc.hostDir, err)
				continue
			}
			if got != tc.want {
				t.Errorf("EnsureMount(%q) = %q, want %q", tc.hostDir, got, tc.want)
			}
		}
		if n := sshfsSessions(h); n != 1 {
			t.Errorf("sshfs ran %d times, want 1", n)
		}
		if got := h.machine.Mounts(); !slices.Equal(got, []string{root}) {
			t.Errorf("guest mounts = %q, want [%q]", got, root)
		}
	})
}

func TestEnsureMountRemountsAfterTheMountEnded(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.boot()
		hostDir := t.TempDir()
		guestDir, err := h.client.EnsureMount(context.Background(), hostDir)
		if err != nil {
			t.Fatalf("EnsureMount: %v", err)
		}
		status, err := h.guestShell().Exec(context.Background(), "fusermount3 -uz -- "+vm.ShellQuote([]string{guestDir}), guestssh.Options{})
		if err != nil || status.Code != 0 {
			t.Fatalf("fusermount3: status %d, %v", status.Code, err)
		}
		synctest.Wait()

		if _, err := h.client.EnsureMount(context.Background(), hostDir); err != nil {
			t.Fatalf("EnsureMount after the mount ended: %v", err)
		}
		if n := sshfsSessions(h); n != 2 {
			t.Errorf("sshfs ran %d times, want 2", n)
		}
		if got := h.machine.Mounts(); !slices.Equal(got, []string{guestDir}) {
			t.Errorf("guest mounts = %q, want [%q]", got, guestDir)
		}
	})
}

func TestEnsureMountRejectsNetworkPaths(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.boot()
		if _, err := h.client.EnsureMount(context.Background(), `\\server\share`); !errors.Is(err, vm.ErrUnsupportedPath) {
			t.Errorf("EnsureMount of a UNC path = %v, want vm.ErrUnsupportedPath", err)
		}
	})
}

func TestConcurrentEnsureMountsAreCoalesced(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.boot()
		hostDir := t.TempDir()
		want, err := vm.GuestPath(hostDir)
		if err != nil {
			t.Fatal(err)
		}

		// The same directory, also spelt differently, from several clients
		// at once.
		dirs := []string{hostDir, hostDir, strings.ToUpper(hostDir), hostDir + `\`, strings.ToLower(hostDir)}
		got := make([]string, len(dirs))
		errs := make([]error, len(dirs))
		var wg sync.WaitGroup
		for i, dir := range dirs {
			wg.Go(func() { got[i], errs[i] = h.client.EnsureMount(context.Background(), dir) })
		}
		wg.Wait()

		for i := range dirs {
			if errs[i] != nil {
				t.Errorf("EnsureMount(%q): %v", dirs[i], errs[i])
			} else if !strings.EqualFold(got[i], want) {
				t.Errorf("EnsureMount(%q) = %q, want %q", dirs[i], got[i], want)
			}
		}
		if n := sshfsSessions(h); n != 1 {
			t.Errorf("sshfs ran %d times, want 1", n)
		}
		if mounts := h.machine.Mounts(); len(mounts) != 1 {
			t.Errorf("guest mounts = %q, want one", mounts)
		}
	})
}

func TestEnsureMountReconnectsAfterTheGuestRebooted(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, func(c *agenttest.Config) { c.BootDelay = 20 * time.Second })
		h.start(h.config())
		h.waitState(vm.Running)
		hostDir := t.TempDir()
		guestDir, err := h.client.EnsureMount(context.Background(), hostDir)
		if err != nil {
			t.Fatalf("EnsureMount: %v", err)
		}

		// The guest may drop the connection before it reports a status.
		_, _ = h.guestShell().Exec(context.Background(), "sudo reboot", guestssh.Options{})
		<-time.After(time.Minute) // the guest is up again

		got, err := h.client.EnsureMount(context.Background(), hostDir)
		if err != nil {
			t.Fatalf("EnsureMount after the reboot: %v", err)
		}
		if got != guestDir {
			t.Errorf("EnsureMount after the reboot = %q, want %q", got, guestDir)
		}
		if mounts := h.machine.Mounts(); !slices.Equal(mounts, []string{guestDir}) {
			t.Errorf("guest mounts = %q, want [%q]", mounts, guestDir)
		}
	})
}

func TestNoNewWorkWhileTearingDownAfterPowerOff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, func(c *agenttest.Config) { c.ShutdownDelay = 10 * time.Second })
		var gate mountGate // ignores the context: teardown waits for it
		held := t.TempDir()
		release := gate.hold(held)
		h.start(withMountGate(h.config(), &gate))
		h.waitState(vm.Running)
		pending := make(chan error, 1)
		go func() {
			_, err := h.client.EnsureMount(context.Background(), held)
			pending <- err
		}()
		synctest.Wait()

		_, _ = h.guestShell().Exec(context.Background(), "sudo poweroff", guestssh.Options{})
		<-h.machine.Done()
		synctest.Wait() // teardown waits for the held mount start

		if s, err := h.client.Status(context.Background()); err != nil || s.State != vm.Stopped {
			t.Errorf("Status during teardown = %+v, %v; want stopped", s, err)
		}
		if _, err := h.client.EnsureMount(context.Background(), t.TempDir()); !errors.Is(err, api.ErrNotRunning) {
			t.Errorf("EnsureMount during teardown = %v, want ErrNotRunning", err)
		}
		if conn, err := h.client.DialSSH(context.Background()); !errors.Is(err, api.ErrNotRunning) {
			if conn != nil {
				conn.Close()
			}
			t.Errorf("DialSSH during teardown = %v, want ErrNotRunning", err)
		}
		release()
		if err := <-pending; err == nil {
			t.Error("the held EnsureMount succeeded on a machine that has exited")
		}
		if err := h.wait(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
	})
}

func TestHungMountStartTimesOutAndALaterRequestRetries(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		gate := mountGate{honourCtx: true}
		hostDir := t.TempDir()
		release := gate.hold(hostDir)
		h.start(withMountGate(h.config(), &gate))
		h.waitState(vm.Running)

		start := time.Now()
		if _, err := h.client.EnsureMount(context.Background(), hostDir); err == nil {
			t.Fatal("EnsureMount of a hung mount start succeeded")
		}
		if d := time.Since(start); d < 10*time.Second || d > 2*time.Minute {
			t.Errorf("EnsureMount failed after %v, want it to time out after some seconds", d)
		}

		release()
		guestDir, err := h.client.EnsureMount(context.Background(), hostDir)
		if err != nil {
			t.Fatalf("EnsureMount after the failure: %v", err)
		}
		if mounts := h.machine.Mounts(); !slices.Equal(mounts, []string{guestDir}) {
			t.Errorf("guest mounts = %q, want [%q]", mounts, guestDir)
		}
	})
}

func TestFailedMountFallsBackToAnOuterMountThatWonTheRace(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		outer := t.TempDir()
		inner := filepath.Join(outer, "p")
		child := filepath.Join(inner, "c")
		if err := os.MkdirAll(child, 0o755); err != nil {
			t.Fatal(err)
		}
		root, err := vm.GuestPath(outer)
		if err != nil {
			t.Fatal(err)
		}
		var gate mountGate
		release := gate.hold(inner)
		h.start(withMountGate(h.config(), &gate))
		h.waitState(vm.Running)

		// inner is being mounted, and child waits for that mount.
		dirs := []string{inner, child}
		got := make([]string, len(dirs))
		errs := make([]error, len(dirs))
		var wg sync.WaitGroup
		for i, dir := range dirs {
			wg.Go(func() { got[i], errs[i] = h.client.EnsureMount(context.Background(), dir) })
			synctest.Wait()
		}
		// Meanwhile outer is mounted; then mounting inner fails, as a mount
		// inside a mount does.
		if _, err := h.client.EnsureMount(context.Background(), outer); err != nil {
			t.Fatalf("EnsureMount(outer): %v", err)
		}
		release()
		wg.Wait()

		for i, want := range []string{root + "/p", root + "/p/c"} {
			if errs[i] != nil || got[i] != want {
				t.Errorf("EnsureMount(%q) = %q, %v; want %q through the outer mount", dirs[i], got[i], errs[i], want)
			}
		}
		if mounts := h.machine.Mounts(); !slices.Equal(mounts, []string{root}) {
			t.Errorf("guest mounts = %q, want [%q]", mounts, root)
		}
	})
}

func TestCancelledEnsureMountLeavesTheMountGoing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		gate := mountGate{honourCtx: true}
		hostDir := t.TempDir()
		release := gate.hold(hostDir)
		h.start(withMountGate(h.config(), &gate))
		h.waitState(vm.Running)

		ctx, cancel := context.WithCancel(context.Background())
		result := make(chan error, 1)
		go func() {
			_, err := h.client.EnsureMount(ctx, hostDir)
			result <- err
		}()
		synctest.Wait()
		cancel()
		if err := <-result; err == nil {
			t.Fatal("cancelled EnsureMount succeeded")
		}
		release()
		synctest.Wait()

		guestDir, err := h.client.EnsureMount(context.Background(), hostDir)
		if err != nil {
			t.Fatalf("EnsureMount: %v", err)
		}
		if n := sshfsSessions(h); n != 1 {
			t.Errorf("sshfs ran %d times, want 1 (the mount the cancelled request started)", n)
		}
		if mounts := h.machine.Mounts(); !slices.Equal(mounts, []string{guestDir}) {
			t.Errorf("guest mounts = %q, want [%q]", mounts, guestDir)
		}
	})
}

func TestVMEndingWhileAMountIsPending(t *testing.T) {
	t.Parallel()
	crash := errors.New("triple fault")
	for _, tc := range []struct {
		name    string
		end     func(*harness)
		wantErr error // of Run
	}{
		{"stop", func(h *harness) {
			if err := h.client.Stop(context.Background()); err != nil {
				h.t.Errorf("Stop: %v", err)
			}
		}, nil},
		{"crash", func(h *harness) { h.machine.Crash(crash) }, crash},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, nil)
				gate := mountGate{honourCtx: true}
				hostDir := t.TempDir()
				gate.hold(hostDir) // never released
				h.start(withMountGate(h.config(), &gate))
				h.waitState(vm.Running)
				result := make(chan error, 1)
				go func() {
					_, err := h.client.EnsureMount(context.Background(), hostDir)
					result <- err
				}()
				synctest.Wait()

				tc.end(h)
				if err := <-result; !errors.Is(err, api.ErrNotRunning) {
					t.Errorf("pending EnsureMount = %v, want ErrNotRunning", err)
				}
				if err := h.wait(); !errors.Is(err, tc.wantErr) || (tc.wantErr == nil) != (err == nil) {
					t.Errorf("Run = %v, want %v", err, tc.wantErr)
				}
			})
		})
	}
}

func TestHungSSHConnectionIsDetectedAndReplaced(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		f := h.startFreezing()
		h.waitState(vm.Running)
		hostDir := t.TempDir()
		guestDir, err := h.client.EnsureMount(context.Background(), hostDir)
		if err != nil {
			t.Fatalf("EnsureMount: %v", err)
		}

		f.freeze() // the agent's connection stops answering
		<-time.After(2 * time.Minute)
		if mounts := h.machine.Mounts(); len(mounts) != 0 {
			t.Errorf("guest mounts = %q, want none: the agent should have closed the hung connection", mounts)
		}
		got, err := h.client.EnsureMount(context.Background(), hostDir)
		if err != nil {
			t.Fatalf("EnsureMount after the hang: %v", err)
		}
		if got != guestDir {
			t.Errorf("EnsureMount after the hang = %q, want %q", got, guestDir)
		}
		if mounts := h.machine.Mounts(); !slices.Equal(mounts, []string{guestDir}) {
			t.Errorf("guest mounts = %q, want [%q]", mounts, guestDir)
		}
	})
}

func TestMountOnAHungConnectionIsRetriedOnAFreshOne(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		f := h.startFreezing()
		h.waitState(vm.Running)
		f.freeze() // the agent's connection stops answering

		guestDir, err := h.client.EnsureMount(context.Background(), t.TempDir())
		if err != nil {
			t.Fatalf("EnsureMount: %v", err)
		}
		if mounts := h.machine.Mounts(); !slices.Equal(mounts, []string{guestDir}) {
			t.Errorf("guest mounts = %q, want [%q]", mounts, guestDir)
		}
	})
}
