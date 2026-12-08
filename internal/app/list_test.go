package app_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
)

func TestListReportsAVMWhoseAgentDiedAsStopped(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		// The agent recorded a running VM, then died without a trace.
		if err := e.store.SaveState(n, store.State{State: vm.Running, PID: 4242, Error: "earlier failure"}); err != nil {
			t.Fatal(err)
		}
		got := e.info(n)
		if got.State != vm.Stopped || got.Error != "earlier failure" {
			t.Errorf("List entry = %+v, want stopped with the recorded error", got)
		}
	})
}

func TestListPassesProblemsThrough(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		if err := os.MkdirAll(filepath.Join(filepath.Dir(e.store.VMPaths(n).ConfigDir), "Not_A_Name"), 0o755); err != nil {
			t.Fatal(err)
		}
		infos, problems, err := e.svc.List(context.Background())
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(infos) != 1 || infos[0].Name != n {
			t.Errorf("List = %+v, want only %s", infos, n)
		}
		if len(problems) != 1 {
			t.Errorf("problems = %v, want one for the stray directory", problems)
		}
	})
}
