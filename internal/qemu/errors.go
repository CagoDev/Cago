package qemu

import (
	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/l10n"
)

// The messages of the errors that the user sees when a virtual machine does
// not start or stop, or its disk cannot be created or resized. A message used
// with l10n.Wrap names only the operation; l10n adds the cause after it.
// Errors that only programming mistakes cause, such as an invalid command
// line, stay in English.
var (
	msgExitedWhileStarting = &i18n.Message{
		ID:          "qemu.exitedWhileStarting",
		Description: "Why a virtual machine did not start: QEMU, the program that runs it, exited during the start. The \"qemu: \" prefix names the component; a translation may drop it.",
		Other:       "qemu: exited while starting",
	}
	msgExitedWhileStartingStatus = &i18n.Message{
		ID:          "qemu.exitedWhileStartingStatus",
		Description: "Why a virtual machine did not start: QEMU, the program that runs it, exited during the start. Status is how it ended, such as \"exit status 1\", and is not translated; Log is the path of QEMU's error log. The \"qemu: \" prefix names the component; a translation may drop it.",
		Other:       "qemu: exited while starting: {{.Status}} (see {{.Log}})",
	}
	msgExitedUnexpectedly = &i18n.Message{
		ID:          "qemu.exitedUnexpectedly",
		Description: "Why a running virtual machine ended: QEMU, the program that runs it, exited although nobody stopped it. Status is how it ended, such as \"exit status 1\", and is not translated; Log is the path of QEMU's error log. The \"qemu: \" prefix names the component; a translation may drop it.",
		Other:       "qemu: exited unexpectedly: {{.Status}} (see {{.Log}})",
	}
	msgStoppedWhileStarting = &i18n.Message{
		ID:          "qemu.stoppedWhileStarting",
		Description: "Why a virtual machine did not start: it was stopped during the start. The \"qemu: \" prefix names the component; a translation may drop it.",
		Other:       "qemu: stopped while starting",
	}
	msgTimedOut = &i18n.Message{
		ID:          "qemu.timedOut",
		Description: "Why the start of a virtual machine failed: a step of the start took too long. Shown on its own only rarely; the errors that name the step have messages of their own.",
		Other:       "timed out",
	}
	msgNoQMPGreeting = &i18n.Message{
		ID:          "qemu.noQMPGreeting",
		Description: "Why the start of a virtual machine failed: a step of the start took too long. QMP is QEMU's control protocol. Timeout is a duration such as 1m0s. The \"qemu: \" prefix names the component; a translation may drop it.",
		Other:       "qemu: start: QEMU sent no QMP greeting within {{.Timeout}}: timed out",
	}
	msgNoNetworkConnection = &i18n.Message{
		ID:          "qemu.noNetworkConnection",
		Description: "Why the start of a virtual machine failed: a step of the start took too long. Timeout is a duration such as 1m0s. The \"qemu: \" prefix names the component; a translation may drop it.",
		Other:       "qemu: start: QEMU did not connect its network card within {{.Timeout}}: timed out",
	}
	msgNoAcceleratorAnswer = &i18n.Message{
		ID:          "qemu.noAcceleratorAnswer",
		Description: "Why the start of a virtual machine failed: a step of the start took too long. query-accelerators is the name of a QEMU command and is not translated. Timeout is a duration such as 1m0s. The \"qemu: \" prefix names the component; a translation may drop it.",
		Other:       "qemu: start: QEMU did not answer query-accelerators within {{.Timeout}}: timed out",
	}
	msgStart = &i18n.Message{
		ID:          "qemu.start",
		Description: "Starting QEMU, the program that runs a virtual machine, failed; the reason follows after a colon. The \"qemu: \" prefix names the component; a translation may drop it.",
		Other:       "qemu: start",
	}
	msgConnectNetwork = &i18n.Message{
		ID:          "qemu.connectNetwork",
		Description: "Connecting the network card of a virtual machine that is starting failed; the reason follows after a colon. The \"qemu: \" prefix names the component; a translation may drop it.",
		Other:       "qemu: connect network",
	}
	msgKill = &i18n.Message{
		ID:          "qemu.kill",
		Description: "Killing QEMU, the program that runs a virtual machine, failed while the virtual machine was being stopped; the reason follows after a colon. The \"qemu: \" prefix names the component; a translation may drop it.",
		Other:       "qemu: kill",
	}
	msgCreateDisk = &i18n.Message{
		ID:          "qemu.createDisk",
		Description: "Creating the disk of a virtual machine failed; the reason follows after a colon. The \"qemu: \" prefix names the component; a translation may drop it.",
		Other:       "qemu: create disk",
	}
	msgCreateDiskAt = &i18n.Message{
		ID:          "qemu.createDiskAt",
		Description: "Creating the disk file Path of a virtual machine failed; the reason follows after a colon. The \"qemu: \" prefix names the component; a translation may drop it.",
		Other:       "qemu: create disk {{.Path}}",
	}
	msgRemoveIncompleteDisk = &i18n.Message{
		ID:          "qemu.removeIncompleteDisk",
		Description: "Removing a disk file that could not be created completely failed; the reason follows after a colon. The \"qemu: \" prefix names the component; a translation may drop it.",
		Other:       "qemu: remove incomplete disk",
	}
	msgBaseImage = &i18n.Message{
		ID:          "qemu.baseImage",
		Description: "The base image file Path, from which the disk of a virtual machine is created, could not be used; the reason follows after a colon.",
		Other:       "base image {{.Path}}",
	}
	msgDiskSmallerThanBase = &i18n.Message{
		ID:          "qemu.diskSmallerThanBase",
		Description: "The requested disk size is too small. Size and Base are sizes such as 20GiB.",
		Other:       "disk size {{.Size}} is smaller than the base image ({{.Base}})",
	}
	msgDiskSizeOf = &i18n.Message{
		ID:          "qemu.diskSizeOf",
		Description: "Reading the size of the disk file Path of a virtual machine failed; the reason follows after a colon. The \"qemu: \" prefix names the component; a translation may drop it.",
		Other:       "qemu: size of disk {{.Path}}",
	}
	msgResizeDisk = &i18n.Message{
		ID:          "qemu.resizeDisk",
		Description: "Growing the disk of a virtual machine failed; the reason follows after a colon. The \"qemu: \" prefix names the component; a translation may drop it.",
		Other:       "qemu: resize disk",
	}
	msgResizeDiskAt = &i18n.Message{
		ID:          "qemu.resizeDiskAt",
		Description: "Growing the disk file Path of a virtual machine failed; the reason follows after a colon. The \"qemu: \" prefix names the component; a translation may drop it.",
		Other:       "qemu: resize disk {{.Path}}",
	}
	msgNotBundledBuild = &i18n.Message{
		ID:          "qemu.notBundledBuild",
		Description: "The QEMU program found is not the one that comes with Cago. Line is the version line it printed, in quotes; BuildID is the name of the expected build. Neither is translated. The \"qemu: \" prefix names the component; a translation may drop it.",
		Other:       "qemu: {{.Line}} is not the QEMU build bundled with Cago ({{.BuildID}})",
	}
)

// startFailed returns err in the context of starting QEMU.
func startFailed(err error) error {
	return l10n.Wrap(err, msgStart, nil)
}

// exitedWhileStarting returns the error of a start that QEMU cut short by
// exiting with waitErr, the result of waiting for the process (nil if it
// exited with status 0). errors.Is reports it as errExited.
func exitedWhileStarting(waitErr error, errorLog string) error {
	return l10n.Mark(errExited, msgExitedWhileStartingStatus, exitData(waitErr, errorLog))
}

// exitedUnexpectedly returns the error of QEMU exiting with waitErr, the
// result of waiting for the process, although it was not stopped.
func exitedUnexpectedly(waitErr error, errorLog string) error {
	return l10n.NewError(msgExitedUnexpectedly, exitData(waitErr, errorLog))
}

// exitData returns the template fields of the messages about QEMU's exit.
func exitData(waitErr error, errorLog string) l10n.Data {
	status := "exit status 0"
	if waitErr != nil {
		status = waitErr.Error()
	}
	return l10n.Data{"Status": status, "Log": errorLog}
}
