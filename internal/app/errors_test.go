package app_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"testing/synctest"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/image"
	"github.com/CagoDev/cago/internal/vm"
)

func TestErrorsCanBeToldApartWithoutTheStore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		missing := name(t, "nothing")
		if _, err := e.svc.Update(context.Background(), missing, vm.DefaultSpec()); !errors.Is(err, app.ErrNotFound) {
			t.Errorf("Update of a missing VM = %v, want app.ErrNotFound", err)
		}
		n := e.create("work")
		if err := e.svc.Create(context.Background(), n, vm.DefaultSpec(), nil); !errors.Is(err, app.ErrExists) {
			t.Errorf("second Create = %v, want app.ErrExists", err)
		}
	})
}

func TestNewRequiresAnImage(t *testing.T) {
	t.Parallel()
	for _, src := range []image.Source{
		{SHA512: "00"},
		{URL: imageURL},
	} {
		cfg := newEnv(t).cfg
		cfg.Image = src
		if _, err := app.New(cfg); err == nil {
			t.Errorf("New with image %+v succeeded, want an error", src)
		}
	}
}

func TestCreateReportsAnUnreadableConfigurationAsSuch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		if err := os.WriteFile(e.store.VMPaths(n).Config, []byte("version: 1\ncpus: lots\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		err := e.svc.Create(context.Background(), n, vm.DefaultSpec(), nil)
		if err == nil || errors.Is(err, app.ErrExists) {
			t.Errorf("Create over an unreadable configuration = %v, want its read error, not app.ErrExists", err)
		}
	})
}

func TestExecWithoutACommand(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		if _, err := e.svc.Exec(context.Background(), n, nil, app.SessionOptions{}); err == nil {
			t.Error("Exec without a command succeeded")
		}
		if got := e.agents.launches.Load(); got != 0 {
			t.Errorf("agents launched = %d, want 0", got)
		}
	})
}

func TestStopOfAMissingVM(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		if err := e.svc.Stop(context.Background(), name(t, "nothing")); !errors.Is(err, app.ErrNotFound) {
			t.Errorf("Stop = %v, want app.ErrNotFound", err)
		}
	})
}
