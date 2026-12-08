package app

import (
	"errors"

	"github.com/CagoDev/cago/internal/store"
)

// Errors that callers can match with errors.Is. Invalid input is reported
// with the errors of package vm: vm.ErrInvalidName, vm.ErrInvalidSpec,
// vm.ErrDiskShrink and vm.ErrUnsupportedPath.
var (
	// ErrNotFound is returned (wrapped) when the virtual machine does not
	// exist. It is store.ErrNotFound.
	ErrNotFound = store.ErrNotFound
	// ErrExists is returned (wrapped) by Create when the virtual machine
	// exists already. It is store.ErrExists.
	ErrExists = store.ErrExists
	// ErrBusy is returned (wrapped) by Create when another operation, such
	// as another Create of the same name, holds the virtual machine's lock.
	ErrBusy = errors.New("virtual machine is busy")
	// ErrNotRunning is returned (wrapped) by Watch when no agent runs the
	// virtual machine.
	ErrNotRunning = errors.New("virtual machine is not running")
)
