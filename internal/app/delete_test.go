package app_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CagoDev/cago/internal/platform"
	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
)

// checkDeleted fails the test unless the virtual machine n is gone.
func checkDeleted(t *testing.T, e *env, n vm.Name) {
	t.Helper()
	infos, _, err := e.svc.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(infos) != 0 {
		t.Errorf("List after Delete = %+v, want none", infos)
	}
	p := e.store.VMPaths(n)
	for _, dir := range []string{p.ConfigDir, p.DataDir} {
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s after Delete: %v, want it gone", dir, err)
		}
	}
}

func TestDeleteRemovesAStoppedVM(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		if err := e.svc.Delete(context.Background(), n); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		checkDeleted(t, e, n)
	})
}

func TestDeleteStopsARunningVMFirst(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.start("work")
		if err := e.svc.Delete(context.Background(), n); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		checkDeleted(t, e, n)
		if err := <-e.agents.last(n).result; err != nil {
			t.Errorf("agent: Run = %v, want nil (stopped cleanly)", err)
		}
	})
}

func TestDeleteKeepsAVMWhoseAgentDoesNotExit(t *testing.T) {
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
		if err := e.svc.Delete(context.Background(), n); err == nil {
			t.Fatal("Delete succeeded while an agent held the lock")
		}
		if _, err := e.store.Load(n); err != nil {
			t.Errorf("Load after the failed Delete: %v, want the VM kept", err)
		}
	})
}

func TestDeleteWaitsForTheLongestStopOfAnAgent(t *testing.T) {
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
		// An agent may take 95 seconds to stop (hooks.md §8) before it
		// exits and releases its lock.
		const agentStop = 95*time.Second + time.Second
		release := sync.OnceFunc(func() { unlock() })
		defer release() // also if the test fails first
		time.AfterFunc(agentStop, release)
		begin := time.Now()
		if err := e.svc.Delete(context.Background(), n); err != nil {
			t.Fatalf("Delete: %v, want it to wait for the agent", err)
		}
		if waited := time.Since(begin); waited < agentStop {
			t.Errorf("Delete returned after %v, before the agent released its lock after %v", waited, agentStop)
		}
		checkDeleted(t, e, n)
	})
}

func TestDeleteOfAMissingVM(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		if err := e.svc.Delete(context.Background(), name(t, "nothing")); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("Delete = %v, want store.ErrNotFound", err)
		}
	})
}
