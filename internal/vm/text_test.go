package vm_test

import (
	"testing"

	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

func TestStateText(t *testing.T) {
	t.Parallel()
	loc := l10n.New()
	for s, want := range map[vm.State]string{
		vm.Stopped:   "stopped",
		vm.Starting:  "starting",
		vm.Running:   "running",
		vm.Stopping:  "stopping",
		vm.State(99): "State(99)",
	} {
		if got := s.Text(loc); got != want {
			t.Errorf("%v.Text = %q, want %q", s, got, want)
		}
	}
}

func TestStageText(t *testing.T) {
	t.Parallel()
	loc := l10n.New()
	for st, want := range map[vm.Stage]string{
		vm.StageDownloadingImage: "Downloading the base image",
		vm.StageCreatingDisk:     "Creating the disk",
		vm.StageStartingVM:       "Starting the virtual machine",
		vm.StageWaitingForSSH:    "Waiting for the virtual machine to boot",
		vm.StageProvisioning:     "Setting up the virtual machine (first boot)",
		vm.StageRunningHooks:     "Running hooks",
		vm.Stage(0):              "Stage(0)",
	} {
		if got := st.Text(loc); got != want {
			t.Errorf("%v.Text = %q, want %q", st, got, want)
		}
	}
}
