package app_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CagoDev/cago/internal/vm"
)

func TestStopStopsARunningVM(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.start("work")
		if err := e.svc.Stop(context.Background(), n); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if got := e.info(n); got.State != vm.Stopped || got.Error != "" {
			t.Errorf("List entry after Stop = %+v, want stopped without error", got)
		}
		if err := <-e.agents.last(n).result; err != nil {
			t.Errorf("agent: Run = %v, want nil", err)
		}
	})
}

func TestStopOfAStoppedVMDoesNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		if err := e.svc.Stop(context.Background(), n); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if got := e.agents.launches.Load(); got != 0 {
			t.Errorf("agents launched = %d, want 0", got)
		}
	})
}

func TestStartRightAfterStop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.start("work")
		if err := e.svc.Stop(context.Background(), n); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		// The agent may still be exiting and hold the lock.
		if err := e.svc.Start(context.Background(), n, nil); err != nil {
			t.Fatalf("Start after Stop: %v", err)
		}
		if got := e.info(n).State; got != vm.Running {
			t.Errorf("state = %v, want running", got)
		}
		if got := e.agents.launches.Load(); got != 2 {
			t.Errorf("agents launched = %d, want 2", got)
		}
	})
}

func TestStopWaitsForAnAgentThatDoesNotServeYet(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		e.agents.serveDelay = 5 * time.Second
		r, err := e.agents.startAgent(n)
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait() // the agent holds its lock but cannot be reached
		if err := e.svc.Stop(context.Background(), n); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		synctest.Sleep(10 * time.Second) // for the agent to finish exiting
		select {
		case err := <-r.result:
			if err != nil {
				t.Errorf("agent: Run = %v, want nil", err)
			}
		default:
			t.Fatal("Stop returned while the agent still ran")
		}
	})
}

func TestStopWhileStarting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		started := make(chan error, 1)
		go func() { started <- e.svc.Start(context.Background(), n, nil) }()
		synctest.Wait()
		if got := e.info(n).State; got != vm.Starting {
			t.Fatalf("state = %v, want starting", got)
		}
		if err := e.svc.Stop(context.Background(), n); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if got := e.info(n).State; got != vm.Stopped {
			t.Errorf("state after Stop = %v, want stopped", got)
		}
		if err := <-started; err == nil {
			t.Error("Start succeeded although the VM was stopped while starting")
		}
	})
}
