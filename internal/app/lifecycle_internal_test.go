package app

import (
	"slices"
	"testing"

	"github.com/CagoDev/cago/internal/vm"
)

func TestMonotonicPassesEveryHookOnce(t *testing.T) {
	t.Parallel()
	starting := vm.Progress{Stage: vm.StageStartingVM}
	ssh := vm.Progress{Stage: vm.StageWaitingForSSH}
	provisioning := vm.Progress{Stage: vm.StageProvisioning}
	hook := func(name string) vm.Progress { return vm.Progress{Stage: vm.StageRunningHooks, Hook: name} }
	tests := []struct {
		name string
		in   []vm.Progress
		want []vm.Progress
	}{
		{"later stages", []vm.Progress{starting, ssh, provisioning}, []vm.Progress{starting, ssh, provisioning}},
		{"repeated stage", []vm.Progress{starting, starting, ssh, ssh}, []vm.Progress{starting, ssh}},
		{"earlier stage", []vm.Progress{ssh, starting, provisioning}, []vm.Progress{ssh, provisioning}},
		{
			"every hook",
			[]vm.Progress{provisioning, hook("install-node"), hook("start-docker")},
			[]vm.Progress{provisioning, hook("install-node"), hook("start-docker")},
		},
		{
			"repeated hook",
			[]vm.Progress{hook("install-node"), hook("install-node"), hook("start-docker"), hook("start-docker")},
			[]vm.Progress{hook("install-node"), hook("start-docker")},
		},
		{"stage after the hooks", []vm.Progress{hook("a"), ssh, hook("b")}, []vm.Progress{hook("a"), hook("b")}},
		{"other stages ignore the hook", []vm.Progress{ssh, {Stage: vm.StageWaitingForSSH, Hook: "x"}}, []vm.Progress{ssh}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var got []vm.Progress
			progress := monotonic(func(p vm.Progress) { got = append(got, p) })
			for _, p := range tt.in {
				progress(p)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("monotonic passed %v of %v, want %v", got, tt.in, tt.want)
			}
		})
	}
}

func TestMonotonicWithoutCallback(t *testing.T) {
	t.Parallel()
	monotonic(nil)(vm.Progress{Stage: vm.StageStartingVM})
}
