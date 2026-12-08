package guestssh_test

import (
	"errors"
	"sync"
)

var errReadCanceled = errors.New("read canceled")

// cancelableStdin stands in for a console input that can be canceled, like
// cancelreader.CancelReader. Read returns the queued chunks and then blocks
// until Cancel is called.
type cancelableStdin struct {
	chunks   chan []byte
	canceled chan struct{}
	once     sync.Once
	// cancelFails makes Cancel report failure and leave a pending Read
	// blocked, as cancelreader does on Windows; release unblocks it.
	cancelFails bool

	mu      sync.Mutex
	pending bool
}

func newCancelableStdin(chunks ...string) *cancelableStdin {
	r := &cancelableStdin{chunks: make(chan []byte, len(chunks)), canceled: make(chan struct{})}
	for _, c := range chunks {
		r.chunks <- []byte(c)
	}
	return r
}

func (r *cancelableStdin) Read(p []byte) (int, error) {
	r.setPending(true)
	defer r.setPending(false)
	select {
	case <-r.canceled:
		return 0, errReadCanceled
	default:
	}
	select {
	case b := <-r.chunks:
		return copy(p, b), nil
	case <-r.canceled:
		return 0, errReadCanceled
	}
}

func (r *cancelableStdin) Cancel() bool {
	if r.cancelFails {
		return false
	}
	r.release()
	return true
}

// release ends any pending and future Read.
func (r *cancelableStdin) release() {
	r.once.Do(func() { close(r.canceled) })
}

func (r *cancelableStdin) setPending(v bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pending = v
}

func (r *cancelableStdin) readPending() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pending
}
