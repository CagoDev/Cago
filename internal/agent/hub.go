package agent

import (
	"context"
	"sync"

	"github.com/CagoDev/cago/internal/vm"
)

// hub fans events out to any number of watchers without ever blocking the
// publisher: each watcher has a buffer of a fixed size, and a watcher whose
// buffer is full when an event arrives is ended by closing its channel.
type hub struct {
	size int

	mu       sync.Mutex
	watchers map[*watcher]struct{}
	closed   bool
}

// watcher is one subscription of a hub.
type watcher struct {
	ch   chan vm.Event
	stop func() bool // deregisters the context callback
}

// newHub returns a hub whose watchers buffer size events each.
func newHub(size int) *hub {
	return &hub{size: size, watchers: make(map[*watcher]struct{})}
}

// subscribe returns a channel that receives every event published from now
// on. The channel is closed when ctx is done, when the watcher falls behind
// by more than the buffer size, or when the hub is closed.
func (h *hub) subscribe(ctx context.Context) <-chan vm.Event {
	h.mu.Lock()
	defer h.mu.Unlock()
	w := &watcher{ch: make(chan vm.Event, h.size)}
	if h.closed {
		close(w.ch)
		return w.ch
	}
	h.watchers[w] = struct{}{}
	w.stop = context.AfterFunc(ctx, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.endLocked(w)
	})
	return w.ch
}

// publish sends events to every watcher, ending those that cannot take them.
func (h *hub) publish(events ...vm.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ev := range events {
		for w := range h.watchers {
			select {
			case w.ch <- ev:
			default:
				h.endLocked(w)
			}
		}
	}
}

// close ends every watcher. Later subscriptions get a closed channel.
func (h *hub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for w := range h.watchers {
		h.endLocked(w)
	}
}

// endLocked ends w if it has not ended yet. h.mu must be held.
func (h *hub) endLocked(w *watcher) {
	if _, ok := h.watchers[w]; !ok {
		return
	}
	delete(h.watchers, w)
	w.stop()
	close(w.ch)
}
