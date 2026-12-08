package app_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/platform"
	"github.com/CagoDev/cago/internal/vm"
)

// checkText reports an error unless err reads want, both as its Error
// method returns it and as an English Localizer renders it.
func checkText(t *testing.T, what string, err error, want string) {
	t.Helper()
	if err == nil {
		t.Errorf("%s = nil, want %q", what, want)
		return
	}
	if got := err.Error(); got != want {
		t.Errorf("%s = %q, want %q", what, got, want)
	}
	if got := l10n.New().Error(err); got != want {
		t.Errorf("Localizer.Error(%s) = %q, want %q", what, got, want)
	}
}

// messageIDs returns the IDs of the l10n messages in err, in the order in
// which its encoded form lists them.
func messageIDs(err error) []string {
	var ids []string
	var walk func(e *l10n.Encoded)
	walk = func(e *l10n.Encoded) {
		if e == nil {
			return
		}
		if e.ID != "" {
			ids = append(ids, e.ID)
		}
		for _, j := range e.Join {
			walk(j)
		}
		walk(e.Cause)
	}
	walk(l10n.Encode(err))
	return ids
}

func TestSentinelTexts(t *testing.T) {
	t.Parallel()
	checkText(t, "ErrBusy", app.ErrBusy, "virtual machine is busy")
	checkText(t, "ErrNotRunning", app.ErrNotRunning, "virtual machine is not running")
}

func TestSessionErrorTexts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		_, err := e.svc.Exec(context.Background(), n, nil, app.SessionOptions{})
		checkText(t, "Exec without a command", err, "run a command in work: no command given")
		_, err = e.svc.Enter(context.Background(), n, app.SessionOptions{})
		checkText(t, "Enter without a terminal", err, "enter: an interactive shell needs a terminal")
	})
}

func TestCreateErrorTexts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := name(t, "work")
		bad := vm.DefaultSpec()
		bad.CPUs = 0
		err := e.svc.Create(context.Background(), n, bad, nil)
		checkText(t, "Create with 0 CPUs", err, "create work: CPUs must be between 1 and 128, got 0")

		if err := os.MkdirAll(filepath.Dir(e.lockPath(n)), 0o755); err != nil {
			t.Fatal(err)
		}
		unlock, err := platform.TryLock(e.lockPath(n))
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		err = e.svc.Create(context.Background(), n, vm.DefaultSpec(), nil)
		checkText(t, "Create while its lock is held", err, "create work: virtual machine is busy")
	})
}

func TestStartErrorTextWhenTheAgentNeverServes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t, func(c *app.Config) {
			c.LaunchAgent = func(context.Context, vm.Name) error { return nil }
		})
		n := e.create("work")
		err := e.svc.Start(context.Background(), n, nil)
		checkText(t, "Start", err, "start work: the agent exited without serving, 3 times")
	})
}

func TestUpdateErrorText(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		smaller := vm.DefaultSpec()
		smaller.Disk = 10 * vm.GiB
		_, err := e.svc.Update(context.Background(), n, smaller)
		checkText(t, "Update", err, "update work: disk size cannot be reduced: from 20GiB to 10GiB")
	})
}
