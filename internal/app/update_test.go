package app_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
)

func TestUpdateChangesTheSpecOfAStoppedVM(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		next := vm.Spec{CPUs: 1, Memory: 2 * vm.GiB, Disk: vm.DefaultSpec().Disk + 10*vm.GiB}
		running, err := e.svc.Update(context.Background(), n, next)
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
		if running {
			t.Error("Update reported a stopped VM as running")
		}
		if got := e.info(n).Spec; got != next {
			t.Errorf("spec after Update = %+v, want %+v", got, next)
		}
	})
}

func TestUpdateRejectsAShrinkingDisk(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		next := vm.DefaultSpec()
		next.Disk -= vm.GiB
		if _, err := e.svc.Update(context.Background(), n, next); !errors.Is(err, vm.ErrDiskShrink) {
			t.Errorf("Update = %v, want vm.ErrDiskShrink", err)
		}
		if got := e.info(n).Spec; got != vm.DefaultSpec() {
			t.Errorf("spec after the rejected Update = %+v, want it unchanged", got)
		}
	})
}

func TestUpdateOfARunningVMSaysSo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.start("work")
		next := vm.DefaultSpec()
		next.CPUs = 8
		running, err := e.svc.Update(context.Background(), n, next)
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
		if !running {
			t.Error("Update reported a running VM as not running")
		}
		if got := e.info(n).Spec; got != next {
			t.Errorf("spec after Update = %+v, want %+v", got, next)
		}
	})
}

func TestUpdateOfAMissingVM(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		if _, err := e.svc.Update(context.Background(), name(t, "nothing"), vm.DefaultSpec()); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("Update = %v, want store.ErrNotFound", err)
		}
	})
}
