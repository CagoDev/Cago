package app

import (
	"time"

	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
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
	ErrBusy = l10n.NewError(msgBusy, nil)
	// ErrNotRunning is returned (wrapped) by Watch when no agent runs the
	// virtual machine.
	ErrNotRunning = l10n.NewError(msgNotRunning, nil)
)

// The messages of the errors that the user sees. A message used with
// l10n.Wrap names only the operation; l10n adds the cause after it.
var (
	msgBusy       = &i18n.Message{ID: "app.busy", Other: "virtual machine is busy"}
	msgNotRunning = &i18n.Message{ID: "app.notRunning", Other: "virtual machine is not running"}

	msgCreateFailed = &i18n.Message{
		ID:          "app.createFailed",
		Description: "Creating the virtual machine Name failed; the reason follows after a colon.",
		Other:       "create {{.Name}}",
	}
	msgCreateDiskFailed = &i18n.Message{
		ID:          "app.createDiskFailed",
		Description: "Creating the disk of a virtual machine failed; the reason follows after a colon.",
		Other:       "create disk",
	}
	msgGenerateHostKey = &i18n.Message{
		ID:          "app.generateHostKey",
		Description: "Generating the SSH host key of a new virtual machine failed; the reason follows after a colon.",
		Other:       "generate host key",
	}
	msgRecordHostKey = &i18n.Message{
		ID:          "app.recordHostKey",
		Description: "Saving the SSH host key of a new virtual machine failed; the reason follows after a colon.",
		Other:       "record host key",
	}
	msgWriteSeed = &i18n.Message{
		ID:          "app.writeSeed",
		Description: "Writing the cloud-init data (the seed) of a new virtual machine failed; the reason follows after a colon.",
		Other:       "write seed",
	}
	msgUpdateFailed = &i18n.Message{
		ID:          "app.updateFailed",
		Description: "Changing the hardware of the virtual machine Name failed; the reason follows after a colon.",
		Other:       "update {{.Name}}",
	}
	msgStartFailed = &i18n.Message{
		ID:          "app.startFailed",
		Description: "Starting the virtual machine Name failed; the reason follows after a colon.",
		Other:       "start {{.Name}}",
	}
	msgLockStillHeld = &i18n.Message{
		ID:          "app.lockStillHeld",
		Description: "Why a start failed. Timeout is a duration such as 1m30s.",
		Other:       "another agent or operation still holds its lock after {{.Timeout}}",
	}
	msgAgentExited = &i18n.Message{
		ID:          "app.agentExited",
		Description: "Why a start failed: the background process that runs the virtual machine (the agent) exited Count times without accepting connections.",
		Other:       "the agent exited without serving, {{.Count}} times",
	}
	msgLaunchAgentFailed = &i18n.Message{
		ID:          "app.launchAgentFailed",
		Description: "Launching the background process that runs the virtual machine failed; the reason follows after a colon.",
		Other:       "launch the agent",
	}
	msgAgentNoResponse = &i18n.Message{
		ID:          "app.agentNoResponse",
		Description: "Why a start failed; the underlying error follows after a colon. Timeout is a duration such as 30s.",
		Other:       "the agent did not respond within {{.Timeout}}",
	}
	msgStoppedBeforeReady = &i18n.Message{
		ID:          "app.stoppedBeforeReady",
		Description: "Why a start failed.",
		Other:       "the virtual machine stopped before it was ready",
	}
	msgStopFailed = &i18n.Message{
		ID:          "app.stopFailed",
		Description: "Stopping the virtual machine Name failed; the reason follows after a colon.",
		Other:       "stop {{.Name}}",
	}
	msgStillRunning = &i18n.Message{
		ID:          "app.stillRunning",
		Description: "Why a stop failed. Timeout is a duration such as 1m30s.",
		Other:       "still running after {{.Timeout}}",
	}
	msgDeleteFailed = &i18n.Message{
		ID:          "app.deleteFailed",
		Description: "Deleting the virtual machine Name failed; the reason follows after a colon.",
		Other:       "delete {{.Name}}",
	}
	msgAgentStillRunning = &i18n.Message{
		ID:          "app.agentStillRunning",
		Description: "Why a delete failed; the underlying error follows after a colon. Timeout is a duration such as 1m30s.",
		Other:       "its agent is still running after {{.Timeout}}",
	}
	msgEnterNeedsTerminal = &i18n.Message{
		ID:          "app.enterNeedsTerminal",
		Description: "\"enter\" is the name of a command and is not translated.",
		Other:       "enter: an interactive shell needs a terminal",
	}
	msgShellFailed = &i18n.Message{
		ID:          "app.shellFailed",
		Description: "The interactive shell in the virtual machine Name failed; the reason follows after a colon.",
		Other:       "shell in {{.Name}}",
	}
	msgNoCommand = &i18n.Message{
		ID:          "app.noCommand",
		Description: "A command was to be run in the virtual machine Name, but none was given.",
		Other:       "run a command in {{.Name}}: no command given",
	}
	msgRunCommandFailed = &i18n.Message{
		ID:          "app.runCommandFailed",
		Description: "Running the command in the virtual machine Name failed; the reason follows after a colon.",
		Other:       "run the command in {{.Name}}",
	}
	msgMountFailed = &i18n.Message{
		ID:          "app.mountFailed",
		Description: "Mounting the host directory Dir in the virtual machine Name failed; the reason follows after a colon.",
		Other:       "mount {{.Dir}} in {{.Name}}",
	}
	msgConnectFailed = &i18n.Message{
		ID:          "app.connectFailed",
		Description: "Connecting to the virtual machine Name failed; the reason follows after a colon.",
		Other:       "connect to {{.Name}}",
	}
	msgUserKey = &i18n.Message{
		ID:          "app.userKey",
		Description: "The user's SSH key could not be used; the reason follows after a colon.",
		Other:       "user SSH key",
	}
	msgUserKeyAt = &i18n.Message{
		ID:          "app.userKeyAt",
		Description: "The user's SSH key in the file Path could not be read; the reason follows after a colon.",
		Other:       "user SSH key {{.Path}}",
	}
	msgRecordedHostKey = &i18n.Message{
		ID:          "app.recordedHostKey",
		Description: "The recorded SSH host key of the virtual machine could not be read; the reason follows after a colon.",
		Other:       "recorded host key",
	}
)

// failed returns err in the context m, which names an operation on the
// virtual machine called name, such as "start {{.Name}}".
func failed(m *i18n.Message, name vm.Name, err error) error {
	return l10n.Wrap(err, m, l10n.Data{"Name": name.String()})
}

// after returns the error with the message m about something that lasted
// longer than timeout, caused by err (which may be nil).
func after(m *i18n.Message, timeout time.Duration, err error) error {
	return l10n.Wrap(err, m, l10n.Data{"Timeout": timeout.String()})
}
