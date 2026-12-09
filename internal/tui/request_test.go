package tui

import (
	"testing"

	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

func TestConsoleProgressNamesTheRunningHook(t *testing.T) {
	t.Parallel()
	tests := []struct {
		p    vm.Progress
		want string
	}{
		{vm.Progress{Stage: vm.StageCreatingDisk}, "Creating the disk…"},
		{vm.Progress{Stage: vm.StageRunningHooks, Hook: "install-node"}, "Running hook install-node…"},
		{vm.Progress{Stage: vm.StageRunningHooks, Hook: "warm-cache"}, "Running hook warm-cache…"},
		// Without a name, as no agent sends it, the stage is shown like any other.
		{vm.Progress{Stage: vm.StageRunningHooks}, "Running hooks…"},
	}
	for _, tt := range tests {
		if got := consoleProgress(l10n.New(), tt.p); got != tt.want {
			t.Errorf("consoleProgress(%+v) = %q, want %q", tt.p, got, tt.want)
		}
	}
}
