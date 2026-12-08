package agent

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/CagoDev/cago/internal/vm"
)

// The fan-out is tested here directly: a lifecycle produces fewer events than
// a watcher buffers, so a watcher cannot fall behind through the api alone.

// drain returns the events buffered in ch and whether ch has been closed.
func drain(ch <-chan vm.Event) (evs []vm.Event, closed bool) {
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				return evs, true
			}
			evs = append(evs, ev)
		default:
			return evs, false
		}
	}
}

func progress(n int) []vm.Event {
	evs := make([]vm.Event, n)
	for i := range evs {
		evs[i] = vm.Progress{Stage: vm.StageWaitingForSSH}
	}
	return evs
}

func TestHubEndsAWatcherThatFallsBehind(t *testing.T) {
	t.Parallel()
	h := newHub(2)
	slow := h.subscribe(context.Background())
	fast := h.subscribe(context.Background())

	h.publish(progress(2)...)
	if evs, closed := drain(fast); len(evs) != 2 || closed {
		t.Fatalf("fast watcher got %d events, closed %v; want 2, open", len(evs), closed)
	}
	h.publish(progress(1)...) // a third event for slow, which holds two

	if evs, closed := drain(slow); len(evs) != 2 || !closed {
		t.Errorf("slow watcher: %d events, closed %v; want the 2 it had room for, then closed", len(evs), closed)
	}
	if evs, closed := drain(fast); len(evs) != 1 || closed {
		t.Errorf("fast watcher: %d events, closed %v; want 1, open", len(evs), closed)
	}
	h.publish(progress(1)...) // nothing is sent to an ended watcher
}

func TestHubEndsAWatcherWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHub(2)
		ctx, cancel := context.WithCancel(context.Background())
		ch := h.subscribe(ctx)
		cancel()
		synctest.Wait()
		if _, closed := drain(ch); !closed {
			t.Error("channel open after the watcher's context ended")
		}
		h.publish(progress(1)...)
	})
}

func TestHubCloseEndsAllWatchers(t *testing.T) {
	t.Parallel()
	h := newHub(2)
	a, b := h.subscribe(context.Background()), h.subscribe(context.Background())
	h.publish(progress(1)...)
	h.close()
	for _, ch := range []<-chan vm.Event{a, b} {
		if evs, closed := drain(ch); len(evs) != 1 || !closed {
			t.Errorf("watcher: %d events, closed %v; want 1, then closed", len(evs), closed)
		}
	}
	if _, closed := drain(h.subscribe(context.Background())); !closed {
		t.Error("subscription after close is open")
	}
}
