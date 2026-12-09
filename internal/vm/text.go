package vm

import (
	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/l10n"
)

// The texts that show states and boot stages to the user. String returns
// the stable names used on the wire instead (code-structure.md §7.1).
var (
	msgStopped  = &i18n.Message{ID: "vm.stateStopped", Description: "State of a virtual machine, shown in a table column.", Other: "stopped"}
	msgStarting = &i18n.Message{ID: "vm.stateStarting", Description: "State of a virtual machine, shown in a table column.", Other: "starting"}
	msgRunning  = &i18n.Message{ID: "vm.stateRunning", Description: "State of a virtual machine, shown in a table column.", Other: "running"}
	msgStopping = &i18n.Message{ID: "vm.stateStopping", Description: "State of a virtual machine, shown in a table column.", Other: "stopping"}

	msgDownloadingImage = &i18n.Message{ID: "vm.stageDownloadingImage", Description: "Boot stage of a virtual machine.", Other: "Downloading the base image"}
	msgCreatingDisk     = &i18n.Message{ID: "vm.stageCreatingDisk", Description: "Boot stage of a virtual machine.", Other: "Creating the disk"}
	msgStartingVM       = &i18n.Message{ID: "vm.stageStartingVM", Description: "Boot stage of a virtual machine.", Other: "Starting the virtual machine"}
	msgWaitingForSSH    = &i18n.Message{ID: "vm.stageWaitingForSSH", Description: "Boot stage of a virtual machine.", Other: "Waiting for the virtual machine to boot"}
	msgProvisioning     = &i18n.Message{ID: "vm.stageProvisioning", Description: "Boot stage of a virtual machine.", Other: "Setting up the virtual machine (first boot)"}
	msgRunningHooks     = &i18n.Message{ID: "vm.stageRunningHooks", Description: "Boot stage of a virtual machine: the user's hooks (commands run at fixed moments of the boot) are running.", Other: "Running hooks"}
)

// Text describes s for the user, in the language of loc. An invalid state
// is shown as String shows it.
func (s State) Text(loc *l10n.Localizer) string {
	m := map[State]*i18n.Message{Stopped: msgStopped, Starting: msgStarting, Running: msgRunning, Stopping: msgStopping}[s]
	if m == nil {
		return s.String()
	}
	return loc.Text(m, nil)
}

// Text describes st for the user, in the language of loc. An invalid stage
// is shown as String shows it.
func (st Stage) Text(loc *l10n.Localizer) string {
	m := map[Stage]*i18n.Message{
		StageDownloadingImage: msgDownloadingImage,
		StageCreatingDisk:     msgCreatingDisk,
		StageStartingVM:       msgStartingVM,
		StageWaitingForSSH:    msgWaitingForSSH,
		StageProvisioning:     msgProvisioning,
		StageRunningHooks:     msgRunningHooks,
	}[st]
	if m == nil {
		return st.String()
	}
	return loc.Text(m, nil)
}
