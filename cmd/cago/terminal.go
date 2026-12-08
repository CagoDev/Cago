package main

import (
	"errors"

	"github.com/CagoDev/cago/internal/app"
)

// withVT returns a copy of t whose MakeRaw also calls enableVT, which
// makes the console interpret VT escape sequences, as a terminal in raw
// mode is expected to. Its restore function restores raw mode first and
// the VT setting last, also when restoring raw mode fails. If enableVT
// fails, raw mode is restored at once.
func withVT(t *app.Terminal, enableVT func() (restore func() error, err error)) *app.Terminal {
	wrapped := *t
	wrapped.MakeRaw = func() (func() error, error) {
		restoreRaw, err := t.MakeRaw()
		if err != nil {
			return nil, err
		}
		restoreVT, err := enableVT()
		if err != nil {
			return nil, errors.Join(err, restoreRaw())
		}
		return func() error {
			rawErr := restoreRaw()
			return errors.Join(rawErr, restoreVT())
		}, nil
	}
	return &wrapped
}
