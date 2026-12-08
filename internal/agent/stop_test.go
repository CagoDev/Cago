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

	"github.com/CagoDev/cago/internal/guestssh"
	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
)

// stateChanges returns the StateChanged events of evs.
func stateChanges(evs []vm.Event) []vm.StateChanged {
	var out []vm.StateChanged
	for _, ev := range evs {
		if sc, ok := ev.(vm.StateChanged); ok {
			out = append(out, sc)
		}
	}
	return out
}

func TestStop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.boot()
		sub := h.subscribe()

		if err := h.client.Stop(context.Background()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if err := h.wait(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		got := stateChanges(collect(sub))
		want := []vm.StateChanged{{From: vm.Running, To: vm.Stopping}, {From: vm.Stopping, To: vm.Stopped}}
		if !slices.Equal(got, want) {
			t.Errorf("state changes = %+v, want %+v", got, want)
		}
		if err := sub.Err(); err != nil {
			t.Errorf("event stream ended with %v, want a clean end", err)
		}
		if got, want := h.loadState(), (store.State{State: vm.Stopped}); got != want {
			t.Errorf("state.json = %+v, want %+v", got, want)
		}
		select {
		case <-h.machine.Done():
		default:
			t.Error("machine still running")
		}
		if !h.l.closed() {
			t.Error("listener not closed")
		}
	})
}

func TestStopWhileWaitingForSSH(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, func(c *agenttest.Config) { c.BootDelay = time.Hour })
		h.start(h.config())
		synctest.Wait() // the agent waits for the guest's SSH server
		sub := h.subscribe()
		if sub.State() != vm.Starting {
			t.Fatalf("state = %v, want %v", sub.State(), vm.Starting)
		}
		start := time.Now()

		if err := h.client.Stop(context.Background()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if err := h.wait(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		if d := time.Since(start); d > time.Minute {
			t.Errorf("Run returned %v after Stop", d)
		}
		got := stateChanges(collect(sub))
		want := []vm.StateChanged{{From: vm.Starting, To: vm.Stopping}, {From: vm.Stopping, To: vm.Stopped}}
		if !slices.Equal(got, want) {
			t.Errorf("state changes = %+v, want %+v", got, want)
		}
	})
}

func TestStopWhileStopping(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, func(c *agenttest.Config) { c.ShutdownDelay = 30 * time.Second })
		h.boot()
		sub := h.subscribe()
		if err := h.client.Stop(context.Background()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		synctest.Wait() // the machine takes 30 s to shut down
		if s, err := h.client.Status(context.Background()); err != nil || s.State != vm.Stopping {
			t.Fatalf("Status after Stop = %+v, %v; want stopping", s, err)
		}

		if err := h.client.Stop(context.Background()); err != nil {
			t.Errorf("second Stop = %v, want nil", err)
		}
		if err := h.wait(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		got := stateChanges(collect(sub))
		want := []vm.StateChanged{{From: vm.Running, To: vm.Stopping}, {From: vm.Stopping, To: vm.Stopped}}
		if !slices.Equal(got, want) {
			t.Errorf("state changes = %+v, want %+v", got, want)
		}
	})
}

func TestCancellingRunStopsTheVM(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		ctx, cancel := context.WithCancel(context.Background())
		result := make(chan error, 1)
		go func() { result <- agent.Run(ctx, h.config()) }()
		h.waitState(vm.Running)
		sub := h.subscribe()

		cancel()
		if err := <-result; err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		got := stateChanges(collect(sub))
		want := []vm.StateChanged{{From: vm.Running, To: vm.Stopping}, {From: vm.Stopping, To: vm.Stopped}}
		if !slices.Equal(got, want) {
			t.Errorf("state changes = %+v, want %+v", got, want)
		}
		if got, want := h.loadState(), (store.State{State: vm.Stopped}); got != want {
			t.Errorf("state.json = %+v, want %+v", got, want)
		}
	})
}

func TestGuestCrash(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.boot()
		sub := h.subscribe()

		crash := errors.New("triple fault")
		h.machine.Crash(crash)
		err := h.wait()
		if !errors.Is(err, crash) {
			t.Errorf("Run = %v, want an error wrapping %v", err, crash)
		}
		got := stateChanges(collect(sub))
		if len(got) != 2 || got[0].From != vm.Running || got[0].To != vm.Stopping ||
			!strings.Contains(errText(got[0].Err), crash.Error()) || got[1] != (vm.StateChanged{From: vm.Stopping, To: vm.Stopped}) {
			t.Errorf("state changes = %+v, want running -> stopping (with the crash) -> stopped", got)
		}
		if got := h.loadState(); got.State != vm.Stopped || got.PID != 0 || !strings.Contains(errText(got.Err), crash.Error()) {
			t.Errorf("state.json = %+v, want stopped with the failure (%s)", got, crash.Error())
		}
	})
}

func TestGuestPowerOff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.boot()
		sub := h.subscribe()

		// The guest may drop the connection before it reports a status.
		_, _ = h.guestShell().Exec(context.Background(), "sudo poweroff", guestssh.Options{})
		if err := h.wait(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		got := stateChanges(collect(sub))
		want := []vm.StateChanged{{From: vm.Running, To: vm.Stopped}}
		if !slices.Equal(got, want) {
			t.Errorf("state changes = %+v, want %+v", got, want)
		}
		if got, want := h.loadState(), (store.State{State: vm.Stopped}); got != want {
			t.Errorf("state.json = %+v, want %+v", got, want)
		}
	})
}

func TestMachineFailingToStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		startErr := errors.New("WHPX unavailable")
		h := newHarness(t, func(c *agenttest.Config) { c.StartError = startErr })
		release := h.startGated()
		sub := h.subscribe()
		release()

		if err := h.wait(); !errors.Is(err, startErr) {
			t.Errorf("Run = %v, want an error wrapping %v", err, startErr)
		}
		got := stateChanges(collect(sub))
		if len(got) != 2 || got[0].To != vm.Stopping || !strings.Contains(errText(got[0].Err), startErr.Error()) || got[1].To != vm.Stopped {
			t.Errorf("state changes = %+v, want starting -> stopping (with the error) -> stopped", got)
		}
	})
}

func TestStopTimeoutBoundsTheShutdown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, func(c *agenttest.Config) { c.ShutdownDelay = time.Hour })
		cfg := h.config()
		cfg.StopTimeout = time.Minute
		h.start(cfg)
		h.waitState(vm.Running)
		sub := h.subscribe()

		start := time.Now()
		if err := h.client.Stop(context.Background()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if err := h.wait(); err == nil {
			t.Error("Run = nil, want the error of the shutdown that timed out")
		}
		got := stateChanges(collect(sub))
		if len(got) == 0 || got[len(got)-1].To != vm.Stopped || !strings.Contains(errText(got[len(got)-1].Err), "stop the virtual machine") {
			t.Errorf("state changes = %+v, want the last one to stopped with the stop error", got)
		}
		if d := time.Since(start); d < time.Minute || d > time.Minute+10*time.Second {
			t.Errorf("Run returned %v after Stop, want about 1m", d)
		}
		if got := h.loadState(); got.State != vm.Stopped || got.PID != 0 || !strings.Contains(errText(got.Err), "stop the virtual machine") {
			t.Errorf("state.json = %+v, want stopped with the failure (%s)", got, "stop the virtual machine")
		}
		<-h.machine.Done() // the stand-in's shutdown goes on
	})
}

// checkCleanStop checks the state changes of a stop requested while the
// virtual machine was starting: no failure, and nothing after Stopping but
// the final Stopped.
func checkCleanStop(t *testing.T, evs []vm.Event) {
	t.Helper()
	want := []vm.Event{
		vm.StateChanged{From: vm.Starting, To: vm.Stopping},
		vm.StateChanged{From: vm.Stopping, To: vm.Stopped},
	}
	i := slices.Index(evs, want[0])
	if i < 0 || !slices.Equal(evs[i:], want) {
		t.Errorf("events = %+v, want them to end with %+v", evs, want)
	}
}

func TestStopDuringMachineStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.startGated() // never released: the stop cancels the start
		sub := h.subscribe()

		if err := h.client.Stop(context.Background()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if err := h.wait(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		checkCleanStop(t, collect(sub))
		if got, want := h.loadState(), (store.State{State: vm.Stopped}); got != want {
			t.Errorf("state.json = %+v, want %+v", got, want)
		}
	})
}

func TestRunWithCancelledContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := agent.Run(ctx, h.config()); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		if got, want := h.loadState(), (store.State{State: vm.Stopped}); got != want {
			t.Errorf("state.json = %+v, want %+v", got, want)
		}
	})
}

func TestGuestEndingDuringBoot(t *testing.T) {
	t.Parallel()
	crash := errors.New("triple fault")
	for _, tc := range []struct {
		name    string
		cfg     agenttest.Config // delays that keep the boot at its stage
		stage   vm.Stage         // the stage the boot is at
		end     func(*agenttest.Machine)
		wantErr string
	}{
		{"shutdown while waiting for SSH", agenttest.Config{BootDelay: time.Hour}, vm.StageWaitingForSSH,
			func(m *agenttest.Machine) { _ = m.Stop(context.Background()) }, "shut down during boot"},
		{"shutdown during cloud-init", agenttest.Config{CloudInitDelay: time.Hour}, vm.StageProvisioning,
			func(m *agenttest.Machine) { _ = m.Stop(context.Background()) }, "shut down during boot"},
		{"crash while waiting for SSH", agenttest.Config{BootDelay: time.Hour}, vm.StageWaitingForSSH,
			func(m *agenttest.Machine) { m.Crash(crash) }, crash.Error()},
		{"crash during cloud-init", agenttest.Config{CloudInitDelay: time.Hour}, vm.StageProvisioning,
			func(m *agenttest.Machine) { m.Crash(crash) }, crash.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, func(c *agenttest.Config) {
					c.BootDelay, c.CloudInitDelay = tc.cfg.BootDelay, tc.cfg.CloudInitDelay
				})
				release := h.startGated()
				sub := h.subscribe()
				release()
				for ev := range sub.Events() {
					if ev == (vm.Progress{Stage: tc.stage}) {
						break
					}
				}
				synctest.Wait() // the boot waits at that stage
				tc.end(h.machine)

				err := h.wait()
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("Run = %v, want an error containing %q", err, tc.wantErr)
				}
				got := stateChanges(collect(sub))
				if len(got) != 2 || got[0].From != vm.Starting || got[0].To != vm.Stopping ||
					!strings.Contains(errText(got[0].Err), tc.wantErr) || got[1] != (vm.StateChanged{From: vm.Stopping, To: vm.Stopped}) {
					t.Errorf("state changes = %+v, want starting -> stopping (%q) -> stopped", got, tc.wantErr)
				}
			})
		})
	}
}

func TestTheFailureIsKeptUntilTheNextStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, func(c *agenttest.Config) {
			c.CloudInitResult = agenttest.CloudInitError
			c.ShutdownDelay = 30 * time.Second
		})
		h.start(h.config())
		h.waitState(vm.Stopping)
		synctest.Wait() // the machine takes 30 s to shut down
		if s, err := h.client.Status(context.Background()); err != nil || !strings.Contains(errText(s.Err), "cloud-init") {
			t.Errorf("Status while stopping = %+v, %v; want the cloud-init failure", s, err)
		}
		if err := h.wait(); err == nil {
			t.Fatal("Run = nil, want the cloud-init failure")
		}
		if s := h.loadState(); s.State != vm.Stopped || !strings.Contains(errText(s.Err), "cloud-init") {
			t.Errorf("state.json after Run = %+v, want stopped with the cloud-init failure", s)
		}

	})
}

func TestStopAfterTheBootFailedKeepsTheFailure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, func(c *agenttest.Config) { c.CloudInitDelay = time.Hour })
		f := h.startFreezing()
		synctest.Wait() // the agent waits for cloud-init
		sub := h.subscribe()
		f.drop()        // the connection breaks; the machine keeps running
		synctest.Wait() // the agent waits to see whether the machine exits

		if err := h.client.Stop(context.Background()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		err := h.wait()
		if err == nil || !strings.Contains(err.Error(), "cloud-init") {
			t.Errorf("Run = %v, want the boot failure", err)
		}
		if s := h.loadState(); s.State != vm.Stopped || !strings.Contains(errText(s.Err), "cloud-init") {
			t.Errorf("state.json = %+v, want stopped with the boot failure", s)
		}
		got := stateChanges(collect(sub))
		if len(got) == 0 || got[len(got)-1].To != vm.Stopped || !strings.Contains(errText(got[len(got)-1].Err), "cloud-init") {
			t.Errorf("state changes = %+v, want the last one to stopped with the boot failure", got)
		}
	})
}

func TestStuckMountDoesNotKeepTheGuestRunning(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		var gate mountGate // ignores the context: stuck until the test ends
		held := t.TempDir()
		release := gate.hold(held)
		defer release()
		cfg := withMountGate(h.config(), &gate)
		cfg.StopTimeout = time.Minute
		h.start(cfg)
		h.waitState(vm.Running)
		go func() { _, _ = h.client.EnsureMount(context.Background(), held) }()
		synctest.Wait()

		start := time.Now()
		if err := h.client.Stop(context.Background()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		_ = h.wait()
		if d := time.Since(start); d > time.Minute+10*time.Second {
			t.Errorf("Run returned %v after Stop, want at most the stop timeout and the server's grace", d)
		}
		select {
		case <-h.machine.Done():
		default:
			t.Error("the machine still runs after Run returned")
		}
	})
}

func TestStateFileKeepsTheAgentUntilItHasLetGo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, func(c *agenttest.Config) { c.ShutdownDelay = 30 * time.Second })
		h.boot()
		if err := h.client.Stop(context.Background()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		synctest.Wait() // the machine takes 30 s to shut down
		if got, want := h.loadState(), (store.State{State: vm.Stopping, PID: agentPID}); got != want {
			t.Errorf("state.json while stopping = %+v, want %+v", got, want)
		}
		if err := h.wait(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		if got, want := h.loadState(), (store.State{State: vm.Stopped}); got != want {
			t.Errorf("state.json after Run = %+v, want %+v", got, want)
		}
	})
}

func TestTheNextStartClearsTheRecordedFailure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		if err := h.store.SaveState(h.name, store.State{State: vm.Stopped, Err: errors.New("an earlier failure")}); err != nil {
			t.Fatal(err)
		}
		h.startGated()
		if got, want := h.loadState(), (store.State{State: vm.Starting, PID: agentPID}); got != want {
			t.Errorf("state.json once started = %+v, want %+v", got, want)
		}
		if s, err := h.client.Status(context.Background()); err != nil || s.Err != nil {
			t.Errorf("Status once started = %+v, %v; want no error", s, err)
		}
	})
}
