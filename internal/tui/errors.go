package tui

import (
	"context"
	"errors"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/vm"
)

// failure describes for the status line that doing verb (such as "start")
// to the virtual machine called name failed with err.
func failure(verb string, name vm.Name, err error) string {
	return "Could not " + verb + " " + name.String() + ": " + reason(err)
}

// reason explains err in words for the user. The errors that app documents
// get a fixed text; others are shown as they are.
func reason(err error) string {
	switch {
	case errors.Is(err, app.ErrNotFound):
		return "it does not exist any more"
	case errors.Is(err, app.ErrExists):
		return "a virtual machine with this name exists already"
	case errors.Is(err, app.ErrBusy):
		return "another operation is using it; try again later"
	case errors.Is(err, app.ErrNotRunning):
		return "it is not running"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	}
	return err.Error()
}
