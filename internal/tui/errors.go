package tui

import (
	"context"
	"errors"

	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

// The reasons that reason gives for the errors that app documents. They
// take the place of {{.Reason}} in the failure messages.
var (
	msgReasonNotFound = &i18n.Message{
		ID:          "tui.reasonNotFound",
		Description: "Why an operation on a virtual machine failed; follows \"Could not start dev: \" and similar.",
		Other:       "it does not exist any more",
	}
	msgReasonExists = &i18n.Message{
		ID:          "tui.reasonExists",
		Description: "Why an operation on a virtual machine failed; follows \"Could not create dev: \" and similar.",
		Other:       "a virtual machine with this name exists already",
	}
	msgReasonBusy = &i18n.Message{
		ID:          "tui.reasonBusy",
		Description: "Why an operation on a virtual machine failed; follows \"Could not start dev: \" and similar.",
		Other:       "another operation is using it; try again later",
	}
	msgReasonNotRunning = &i18n.Message{
		ID:          "tui.reasonNotRunning",
		Description: "Why an operation on a virtual machine failed; follows \"Could not enter dev: \" and similar.",
		Other:       "it is not running",
	}
	msgReasonCancelled = &i18n.Message{
		ID:          "tui.reasonCancelled",
		Description: "Why an operation on a virtual machine failed: the user cancelled it.",
		Other:       "cancelled",
	}
)

// The failure messages, one for each operation. Reason is the text of
// reason.
var (
	msgStartFailed = &i18n.Message{
		ID:          "tui.startFailed",
		Description: "Status line and error dialog. Name is a virtual machine, Reason why the start failed.",
		Other:       "Could not start {{.Name}}: {{.Reason}}",
	}
	msgStopFailed = &i18n.Message{
		ID:          "tui.stopFailed",
		Description: "Status line and error dialog. Name is a virtual machine, Reason why the stop failed.",
		Other:       "Could not stop {{.Name}}: {{.Reason}}",
	}
	msgDeleteFailed = &i18n.Message{
		ID:          "tui.deleteFailed",
		Description: "Status line and error dialog. Name is a virtual machine, Reason why the deletion failed.",
		Other:       "Could not delete {{.Name}}: {{.Reason}}",
	}
	msgSaveFailed = &i18n.Message{
		ID:          "tui.saveFailed",
		Description: "Status line and error dialog. Name is a virtual machine whose hardware could not be saved, Reason why.",
		Other:       "Could not save {{.Name}}: {{.Reason}}",
	}
	msgCreateFailed = &i18n.Message{
		ID:          "tui.createFailed",
		Description: "Status line and error dialog. Name is a virtual machine, Reason why its creation failed.",
		Other:       "Could not create {{.Name}}: {{.Reason}}",
	}
	msgEnterFailed = &i18n.Message{
		ID:          "tui.enterFailed",
		Description: "Status line and error dialog. Name is a virtual machine whose shell could not be entered, Reason why.",
		Other:       "Could not enter {{.Name}}: {{.Reason}}",
	}
)

// failure describes for the status line that the operation whose failure
// message is m failed on the virtual machine called name with err.
func failure(loc *l10n.Localizer, m *i18n.Message, name vm.Name, err error) string {
	return loc.Text(m, l10n.Data{"Name": name.String(), "Reason": reason(loc, err)})
}

// reason explains err in words for the user. The errors that app documents
// get a fixed text; others are shown as they are, translated as far as they
// can be.
func reason(loc *l10n.Localizer, err error) string {
	switch {
	case errors.Is(err, app.ErrNotFound):
		return loc.Text(msgReasonNotFound, nil)
	case errors.Is(err, app.ErrExists):
		return loc.Text(msgReasonExists, nil)
	case errors.Is(err, app.ErrBusy):
		return loc.Text(msgReasonBusy, nil)
	case errors.Is(err, app.ErrNotRunning):
		return loc.Text(msgReasonNotRunning, nil)
	case errors.Is(err, context.Canceled):
		return loc.Text(msgReasonCancelled, nil)
	}
	return loc.Error(err)
}
