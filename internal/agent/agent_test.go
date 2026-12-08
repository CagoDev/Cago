package agent_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CagoDev/cago/internal/agent"
	"github.com/CagoDev/cago/internal/agent/agenttest"
	"github.com/CagoDev/cago/internal/api"
	"github.com/CagoDev/cago/internal/guestssh"
	"github.com/CagoDev/cago/internal/platform"
	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
)

func TestBootReachesRunning(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.boot()

		got, err := h.client.Status(context.Background())
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if want := (api.Status{State: vm.Running, PID: agentPID}); got != want {
			t.Errorf("Status = %+v, want %+v", got, want)
		}
		if got, want := h.loadState(), (store.State{State: vm.Running, PID: agentPID}); got != want {
			t.Errorf("state.json = %+v, want %+v", got, want)
		}
	})
}

func TestWatcherSeesTheBoot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		release := h.startGated()
		if got, want := h.loadState(), (store.State{State: vm.Starting, PID: agentPID}); got != want {
			t.Errorf("state.json while starting = %+v, want %+v", got, want)
		}
		sub := h.subscribe()
		if sub.State() != vm.Starting {
			t.Errorf("initial state = %v, want %v", sub.State(), vm.Starting)
		}
		release()

		want := []vm.Event{
			vm.Progress{Stage: vm.StageWaitingForSSH},
			vm.Progress{Stage: vm.StageProvisioning},
			vm.StateChanged{From: vm.Starting, To: vm.Running},
		}
		for i, w := range want {
			if got := <-sub.Events(); got != w {
				t.Fatalf("event %d = %#v, want %#v", i, got, w)
			}
		}
	})
}

func TestSecondAgentForTheSameVMFailsWithErrLocked(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.boot()

		second := newListener()
		cfg := h.config()
		cfg.Machine = agenttest.New(agenttest.Config{HostKey: h.keys.host, AuthorizedKey: h.keys.userPub})
		cfg.Listener = second
		err := agent.Run(context.Background(), cfg)
		if !errors.Is(err, platform.ErrLocked) {
			t.Fatalf("second Run = %v, want an error wrapping platform.ErrLocked", err)
		}
		if !second.closed() {
			t.Error("second Run did not close its listener")
		}
		if got, want := h.loadState(), (store.State{State: vm.Running, PID: agentPID}); got != want {
			t.Errorf("state.json = %+v, want %+v (untouched)", got, want)
		}
	})
}

func TestHostKeyMismatchFailsWithoutRetry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		other := newKeys(t)
		h := newHarness(t, func(c *agenttest.Config) { c.HostKey = other.host })
		start := time.Now()
		dials := h.startCounting()

		err := h.wait()
		if d := time.Since(start); d >= time.Second {
			t.Errorf("Run returned after %v, want at once", d)
		}
		if !errors.Is(err, guestssh.ErrHostKeyMismatch) {
			t.Fatalf("Run = %v, want an error wrapping guestssh.ErrHostKeyMismatch", err)
		}
		if n := dials.Load(); n != 1 {
			t.Errorf("DialGuest called %d times, want 1 (no retry)", n)
		}
		if got := h.loadState(); got.State != vm.Stopped || got.PID != 0 || !strings.Contains(got.Error, guestssh.ErrHostKeyMismatch.Error()) {
			t.Errorf("state.json = %+v, want stopped with the failure (%s)", got, guestssh.ErrHostKeyMismatch.Error())
		}
	})
}

func TestSlowBootIsRetried(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, func(c *agenttest.Config) { c.BootDelay = 2 * time.Minute })
		dials := h.startCounting()
		h.waitState(vm.Running)
		if n := dials.Load(); n < 2 {
			t.Errorf("DialGuest called %d times, want retries", n)
		}
	})
}

func TestBootFailsWhenSSHIsNotReadyInTime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, func(c *agenttest.Config) { c.BootDelay = time.Hour })
		cfg := h.config()
		cfg.SSHTimeout = 3 * time.Minute
		start := time.Now()
		h.start(cfg)
		sub := h.subscribe()

		if err := h.wait(); err == nil {
			t.Fatal("Run = nil, want the boot error")
		}
		if d := time.Since(start); d < 3*time.Minute || d >= 3*time.Minute+time.Second {
			t.Errorf("Run returned after %v, want 3m", d)
		}
		var failed *vm.StateChanged
		for _, ev := range collect(sub) {
			if sc, ok := ev.(vm.StateChanged); ok && sc.To == vm.Stopping {
				failed = &sc
			}
		}
		if failed == nil || failed.From != vm.Starting || failed.Error == "" {
			t.Errorf("Starting -> Stopping with an error not seen; got %+v", failed)
		}
		if got := h.loadState(); got.State != vm.Stopped || got.PID != 0 || !strings.Contains(got.Error, "not ready") {
			t.Errorf("state.json = %+v, want stopped with the failure (%s)", got, "not ready")
		}
	})
}

func TestCloudInitFailureFailsTheBoot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, func(c *agenttest.Config) { c.CloudInitResult = agenttest.CloudInitError })
		release := h.startGated()
		sub := h.subscribe()
		start := time.Now()
		release()

		err := h.wait()
		if d := time.Since(start); d >= time.Second {
			t.Errorf("Run returned after %v, want at once", d)
		}
		if err == nil || !strings.Contains(err.Error(), "cloud-init") {
			t.Fatalf("Run = %v, want an error about cloud-init", err)
		}
		var got []vm.StateChanged
		for _, ev := range collect(sub) {
			if sc, ok := ev.(vm.StateChanged); ok {
				got = append(got, sc)
			}
		}
		want := []vm.StateChanged{
			{From: vm.Starting, To: vm.Stopping, Error: err.Error()},
			{From: vm.Stopping, To: vm.Stopped},
		}
		if !slices.Equal(got, want) {
			t.Errorf("state changes = %+v, want %+v", got, want)
		}
	})
}

func TestCloudInitWithRecoverableErrorsIsReady(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, func(c *agenttest.Config) {
			c.CloudInitResult = agenttest.CloudInitDegraded
			c.CloudInitDelay = time.Minute
		})
		h.boot()
		if got, want := h.loadState(), (store.State{State: vm.Running, PID: agentPID}); got != want {
			t.Errorf("state.json = %+v, want %+v", got, want)
		}
	})
}

func TestRunRejectsAnIncompleteConfig(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		for _, tc := range []struct {
			name   string
			change func(*agent.Config)
		}{
			{"no name", func(c *agent.Config) { c.Name = vm.Name{} }},
			{"no store", func(c *agent.Config) { c.Store = nil }},
			{"no machine", func(c *agent.Config) { c.Machine = nil }},
			{"no host key", func(c *agent.Config) { c.HostKey = nil }},
			{"no private key", func(c *agent.Config) { c.PrivateKey = nil }},
		} {
			l := newListener()
			cfg := h.config()
			cfg.Listener = l
			tc.change(&cfg)
			if err := agent.Run(context.Background(), cfg); err == nil {
				t.Errorf("%s: Run = nil, want an error", tc.name)
			}
			if !l.closed() {
				t.Errorf("%s: listener not closed", tc.name)
			}
		}
		cfg := h.config()
		cfg.Listener = nil
		if err := agent.Run(context.Background(), cfg); err == nil {
			t.Error("no listener: Run = nil, want an error")
		}
	})
}

func TestTheAgentHoldsTheVMLock(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.boot()
		if unlock, err := platform.TryLock(h.store.VMPaths(h.name).Lock); !errors.Is(err, platform.ErrLocked) {
			if err == nil {
				unlock()
			}
			t.Errorf("TryLock of the VM's lock while the agent runs = %v, want ErrLocked", err)
		}
	})
}

func TestPrepareRunsUnderTheLockBeforeTheStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		preparing, release := make(chan struct{}), make(chan struct{})
		cfg := h.config()
		cfg.Prepare = func(ctx context.Context) error {
			close(preparing)
			<-release
			return nil
		}
		h.start(cfg)
		<-preparing

		second := h.config()
		second.Listener = newListener()
		second.Machine = agenttest.New(agenttest.Config{HostKey: h.keys.host, AuthorizedKey: h.keys.userPub})
		if err := agent.Run(context.Background(), second); !errors.Is(err, platform.ErrLocked) {
			t.Errorf("second Run during Prepare = %v, want ErrLocked", err)
		}
		if got := h.loadState(); got.State != vm.Stopped {
			t.Errorf("state.json during Prepare = %+v, want the virtual machine not started yet", got)
		}
		close(release)
		h.waitState(vm.Running)
	})
}

func TestPrepareFailure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		failure := errors.New("bundled QEMU is damaged")
		cfg := h.config()
		cfg.Prepare = func(context.Context) error { return failure }

		if err := agent.Run(context.Background(), cfg); !errors.Is(err, failure) {
			t.Errorf("Run = %v, want an error wrapping %v", err, failure)
		}
		if got := h.loadState(); got.State != vm.Stopped || got.PID != 0 || !strings.Contains(got.Error, failure.Error()) {
			t.Errorf("state.json = %+v, want stopped with the failure", got)
		}
		select {
		case <-h.machine.Done():
			t.Error("the machine was started")
		default:
		}
		if !h.l.closed() {
			t.Error("listener not closed")
		}
		unlock, err := platform.TryLock(h.store.VMPaths(h.name).Lock)
		if err != nil {
			t.Fatalf("lock after Run: %v", err)
		}
		unlock()
	})
}
