package app_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
)

func TestListReportsAVMWhoseAgentDiedAsStopped(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		// The agent recorded a running VM, then died without a trace.
		if err := e.store.SaveState(n, store.State{State: vm.Running, PID: 4242, Err: errors.New("earlier failure")}); err != nil {
			t.Fatal(err)
		}
		got := e.info(n)
		if got.State != vm.Stopped || got.Err == nil || got.Err.Error() != "earlier failure" {
			t.Errorf("List entry = %+v, want stopped with the recorded error", got)
		}
	})
}

func TestListKeepsTheRecordedErrorTranslatable(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		failure := fmt.Errorf("boot: %w", vm.ErrUnsupportedPath)
		if err := e.store.SaveState(n, store.State{State: vm.Stopped, Err: failure}); err != nil {
			t.Fatal(err)
		}
		got := e.info(n).Err
		if s, want := l10n.New().Error(got), "boot: unsupported host path"; s != want {
			t.Errorf("Localizer.Error(List entry error) = %q, want %q", s, want)
		}
		if enc := l10n.Encode(got); enc == nil || enc.Cause == nil || enc.Cause.ID != "vm.unsupportedPath" {
			t.Errorf("List entry error encodes as %+v, want the message vm.unsupportedPath", enc)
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
