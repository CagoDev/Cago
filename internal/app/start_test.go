package app_test

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CagoDev/cago/internal/agent/agenttest"
	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/platform"
	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
)

func TestStartBootsACreatedVMAndReportsProgress(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		var stages []vm.Stage
		progress := func(p vm.Progress) { stages = append(stages, p.Stage) }
		if err := e.svc.Start(context.Background(), n, progress); err != nil {
			t.Fatalf("Start: %v", err)
		}
		// Stages that pass before the agent can be reached are not seen,
		// but the boot is reported from its first stage to its last, in
		// order.
		if len(stages) < 2 || stages[0] != vm.StageStartingVM || stages[len(stages)-1] != vm.StageProvisioning ||
			!slices.IsSortedFunc(stages, func(a, b vm.Stage) int { return int(a - b) }) || len(slices.Compact(slices.Clone(stages))) != len(stages) {
			t.Errorf("progress = %v, want strictly increasing stages from %v to %v", stages, vm.StageStartingVM, vm.StageProvisioning)
		}
		if got := e.info(n); got.State != vm.Running {
			t.Errorf("List state = %v, want running", got.State)
		}
	})
}

func TestStartOfARunningVMReturnsAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.start("work")
		var stages []vm.Stage
		if err := e.svc.Start(context.Background(), n, func(p vm.Progress) { stages = append(stages, p.Stage) }); err != nil {
			t.Fatalf("second Start: %v", err)
		}
		if got := e.agents.launches.Load(); got != 1 {
			t.Errorf("agents launched = %d, want 1", got)
		}
		if len(stages) != 0 {
			t.Errorf("progress of a running VM = %v, want none", stages)
		}
	})
}

func TestStartWhileStartingWaitsForThatStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		first := make(chan error, 1)
		go func() { first <- e.svc.Start(context.Background(), n, nil) }()
		synctest.Wait() // the agent is booting
		if got := e.info(n).State; got != vm.Starting {
			t.Fatalf("state while booting = %v, want starting", got)
		}
		if err := e.svc.Start(context.Background(), n, nil); err != nil {
			t.Fatalf("second Start: %v", err)
		}
		if got := e.info(n).State; got != vm.Running {
			t.Errorf("state after the second Start = %v, want running", got)
		}
		if err := <-first; err != nil {
			t.Errorf("first Start: %v", err)
		}
		if got := e.agents.launches.Load(); got != 1 {
			t.Errorf("agents launched = %d, want 1", got)
		}
	})
}

func TestStartReturnsWhyTheBootFailed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		desc    string
		machine func(*agenttest.Config)
		want    string
	}{
		{"machine does not start", func(c *agenttest.Config) { c.StartError = errors.New("whpx is broken") }, "whpx is broken"},
		{"cloud-init fails", func(c *agenttest.Config) { c.CloudInitResult = agenttest.CloudInitError }, "cloud-init failed"},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := newEnv(t)
				e.agents.machine = tc.machine
				n := e.create("work")
				err := e.svc.Start(context.Background(), n, nil)
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("Start = %v, want an error containing %q", err, tc.want)
				}
				got := e.info(n)
				if got.State != vm.Stopped || got.Err == nil || !strings.Contains(got.Err.Error(), tc.want) {
					t.Errorf("List entry = %+v, want stopped with an error containing %q", got, tc.want)
				}
				if got := e.agents.launches.Load(); got != 1 {
					t.Errorf("agents launched = %d, want 1", got)
				}
			})
		})
	}
}

func TestStartFailureIsTranslatable(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		e.agents.machine = func(c *agenttest.Config) { c.CloudInitResult = agenttest.CloudInitError }
		n := e.create("work")
		err := e.svc.Start(context.Background(), n, nil)
		// The agent's failure, recorded in state.json and sent to the
		// client, keeps its message after the start's own.
		want := "start work: cloud-init failed with exit status 1: "
		if got := l10n.New().Error(err); !strings.HasPrefix(got, want) || got != err.Error() {
			t.Errorf("Localizer.Error(Start) = %q, want %q followed by the output", got, want)
		}
		if ids := messageIDs(err); !slices.Contains(ids, "agent.cloudInitFailed") {
			t.Errorf("Start error has the messages %q, want agent.cloudInitFailed among them", ids)
		}
		if ids := messageIDs(e.info(n).Err); !slices.Equal(ids, []string{"agent.cloudInitFailed"}) {
			t.Errorf("List entry error has the messages %q, want [agent.cloudInitFailed]", ids)
		}
	})
}

func TestStartAfterAnEarlierFailureWaitsForTheNewAgent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		// An earlier start failed; the new agent takes a while to serve.
		if err := e.store.SaveState(n, store.State{State: vm.Stopped, Err: errors.New("an earlier failure")}); err != nil {
			t.Fatal(err)
		}
		e.agents.serveDelay = 3 * time.Second
		if err := e.svc.Start(context.Background(), n, nil); err != nil {
			t.Errorf("Start = %v, want it to wait for the new agent", err)
		}
	})
}

func TestStartWaitsUntilThePreviousAgentHasExited(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		if err := os.MkdirAll(e.store.RunDir(), 0o755); err != nil {
			t.Fatal(err)
		}
		// An agent that is exiting still holds the lock.
		unlock, err := platform.TryLock(e.lockPath(n))
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- e.svc.Start(context.Background(), n, nil) }()
		synctest.Sleep(5 * time.Second)
		select {
		case err := <-done:
			t.Fatalf("Start returned %v while the previous agent held the lock", err)
		default:
		}
		if got := e.agents.launches.Load(); got != 0 {
			t.Errorf("agents launched while the lock was held = %d, want 0", got)
		}
		if err := unlock(); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatalf("Start: %v", err)
		}
		if got := e.info(n).State; got != vm.Running {
			t.Errorf("state = %v, want running", got)
		}
	})
}

func TestStartGivesUpOnAnAgentThatDoesNotExit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		if err := os.MkdirAll(e.store.RunDir(), 0o755); err != nil {
			t.Fatal(err)
		}
		unlock, err := platform.TryLock(e.lockPath(n))
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		if err := e.svc.Start(context.Background(), n, nil); err == nil {
			t.Fatal("Start succeeded while another process held the lock")
		}
		if got := e.agents.launches.Load(); got != 0 {
			t.Errorf("agents launched = %d, want 0", got)
		}
	})
}

func TestStartRelaunchesAnAgentThatFoundTheLockTaken(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var e *env
		first := true
		e = newEnv(t, func(c *app.Config) {
			c.LaunchAgent = func(ctx context.Context, n vm.Name) error {
				if !first {
					return e.agents.launch(ctx, n)
				}
				first = false
				// The previous agent releases the lock only just after
				// the new one tried to take it.
				unlock, err := platform.TryLock(e.lockPath(n))
				if err != nil {
					return err
				}
				defer unlock()
				r, err := e.agents.startAgent(n)
				if err != nil {
					return err
				}
				if err := <-r.result; !errors.Is(err, platform.ErrLocked) {
					t.Errorf("first agent: Run = %v, want platform.ErrLocked", err)
				}
				return nil
			}
		})
		n := e.create("work")
		if err := e.svc.Start(context.Background(), n, nil); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if got := e.agents.launches.Load(); got != 2 {
			t.Errorf("agents launched = %d, want 2", got)
		}
		if got := e.info(n).State; got != vm.Running {
			t.Errorf("state = %v, want running", got)
		}
	})
}

func TestStartOfAMissingVM(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		if err := e.svc.Start(context.Background(), name(t, "nothing"), nil); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("Start = %v, want store.ErrNotFound", err)
		}
		if _, err := e.svc.Exec(context.Background(), name(t, "nothing"), []string{"true"}, app.SessionOptions{}); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("Exec = %v, want store.ErrNotFound", err)
		}
		if got := e.agents.launches.Load(); got != 0 {
			t.Errorf("agents launched = %d, want 0", got)
		}
	})
}

func TestStartLaunchesASlowAgentOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		e.agents.serveDelay = 5 * time.Second
		if err := e.svc.Start(context.Background(), n, nil); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if got := e.agents.launches.Load(); got != 1 {
			t.Errorf("agents launched = %d, want 1", got)
		}
	})
}

func TestStartGivesUpOnAnAgentThatNeverServes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var launches atomic.Int32
		e := newEnv(t, func(c *app.Config) {
			// The agent process exits at once without serving.
			c.LaunchAgent = func(context.Context, vm.Name) error { launches.Add(1); return nil }
		})
		n := e.create("work")
		err := e.svc.Start(context.Background(), n, nil)
		if err == nil || !strings.Contains(err.Error(), "agent") {
			t.Fatalf("Start = %v, want an error about the agent", err)
		}
		if got := launches.Load(); got < 2 || got > 5 {
			t.Errorf("agents launched = %d, want a few relaunches", got)
		}
	})
}

func TestConcurrentStartsLaunchOneAgent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		const starts = 3
		errs := make(chan error, starts)
		for range starts {
			go func() { errs <- e.svc.Start(context.Background(), n, nil) }()
		}
		for range starts {
			if err := <-errs; err != nil {
				t.Errorf("Start: %v", err)
			}
		}
		if got := e.agents.launches.Load(); got != 1 {
			t.Errorf("agents launched = %d, want 1", got)
		}
	})
}

func TestStartRacingDelete(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		if err := os.MkdirAll(e.store.RunDir(), 0o755); err != nil {
			t.Fatal(err)
		}
		// Delete holds the agent lock while it removes the files.
		unlock, err := platform.TryLock(e.lockPath(n))
		if err != nil {
			t.Fatal(err)
		}
		started := make(chan error, 1)
		go func() { started <- e.svc.Start(context.Background(), n, nil) }()
		synctest.Sleep(time.Second)
		if err := e.store.Delete(n); err != nil {
			t.Fatal(err)
		}
		if err := unlock(); err != nil {
			t.Fatal(err)
		}
		if err := <-started; !errors.Is(err, app.ErrNotFound) {
			t.Errorf("Start = %v, want app.ErrNotFound", err)
		}
		if got := e.agents.launches.Load(); got != 0 {
			t.Errorf("agents launched = %d, want 0", got)
		}
	})
}
