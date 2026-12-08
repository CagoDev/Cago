package app_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/vm"
)

func TestWatchFollowsTheVMUntilItStops(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.start("work")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		state, events, err := e.svc.Watch(ctx, n)
		if err != nil {
			t.Fatalf("Watch: %v", err)
		}
		if state != vm.Running {
			t.Errorf("Watch state = %v, want running", state)
		}
		stopped := make(chan error, 1)
		go func() { stopped <- e.svc.Stop(context.Background(), n) }()
		var got []vm.Event
		for ev := range events {
			got = append(got, ev)
		}
		want := []vm.Event{
			vm.StateChanged{From: vm.Running, To: vm.Stopping},
			vm.StateChanged{From: vm.Stopping, To: vm.Stopped},
		}
		if !slices.Equal(got, want) {
			t.Errorf("events = %+v, want %+v", got, want)
		}
		if err := <-stopped; err != nil {
			t.Errorf("Stop: %v", err)
		}
	})
}

func TestWatchOfAStoppedVM(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		if _, _, err := e.svc.Watch(context.Background(), n); !errors.Is(err, app.ErrNotRunning) {
			t.Errorf("Watch = %v, want app.ErrNotRunning", err)
		}
	})
}

// foreignCtx is a context that the context package does not know, so that
// everything registered on it waits in a goroutine of its own: a
// registration that is never released leaves a goroutine blocked, which
// synctest reports when the test ends. It is never cancelled.
type foreignCtx struct{ done chan struct{} }

func (foreignCtx) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c foreignCtx) Done() <-chan struct{}     { return c.done }
func (foreignCtx) Err() error                  { return nil }
func (foreignCtx) Value(any) any               { return nil }

func TestWatchReleasesItsContextWhenTheStreamEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.start("work")
		_, events, err := e.svc.Watch(foreignCtx{done: make(chan struct{})}, n)
		if err != nil {
			t.Fatalf("Watch: %v", err)
		}
		if err := e.svc.Stop(context.Background(), n); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		for range events {
		}
	})
}
