package guestssh_test

import (
	"sync"

	"github.com/CagoDev/cago/internal/guestssh"
)

// fakeConsole stands in for the local console. It records raw mode changes
// in log and reports a size the test can change.
type fakeConsole struct {
	log *eventLog

	mu         sync.Mutex
	size       size
	sizeCalls  int
	rawErr     error
	restoreErr error
}

func (f *fakeConsole) setSize(s size) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.size = s
}

func (f *fakeConsole) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sizeCalls
}

func (f *fakeConsole) terminal(termType string) *guestssh.Terminal {
	return &guestssh.Terminal{
		Type: termType,
		MakeRaw: func() (func() error, error) {
			f.mu.Lock()
			err := f.rawErr
			f.mu.Unlock()
			if err != nil {
				return nil, err
			}
			f.log.add("raw")
			return func() error {
				f.log.add("restore")
				f.mu.Lock()
				defer f.mu.Unlock()
				return f.restoreErr
			}, nil
		},
		Size: func() (int, int, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.sizeCalls++
			return f.size.cols, f.size.rows, nil
		},
	}
}
