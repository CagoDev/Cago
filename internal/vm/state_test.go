package vm_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/CagoDev/cago/internal/vm"
)

func TestStateApplyLegalTransitions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		from  vm.State
		input vm.Input
		want  vm.State
	}{
		{"start from stopped", vm.Stopped, vm.StartRequested(), vm.Starting},
		{"ready while starting", vm.Starting, vm.Ready(), vm.Running},
		{"stop while starting", vm.Starting, vm.StopRequested(), vm.Stopping},
		{"stop while running", vm.Running, vm.StopRequested(), vm.Stopping},
		{"exit while stopping", vm.Stopping, vm.Exited(), vm.Stopped},
		{"exit while running", vm.Running, vm.Exited(), vm.Stopped},
		{"exit while starting", vm.Starting, vm.Exited(), vm.Stopped},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, events, err := tt.from.Apply(tt.input)
			if err != nil {
				t.Fatalf("%v.Apply() error = %v", tt.from, err)
			}
			if got != tt.want {
				t.Errorf("%v.Apply() state = %v, want %v", tt.from, got, tt.want)
			}
			wantEvents := []vm.Event{vm.StateChanged{From: tt.from, To: tt.want}}
			if !reflect.DeepEqual(events, wantEvents) {
				t.Errorf("%v.Apply() events = %#v, want %#v", tt.from, events, wantEvents)
			}
		})
	}
}

func TestStateApplyIllegalTransitions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		from  vm.State
		input vm.Input
	}{
		{"stop when stopped", vm.Stopped, vm.StopRequested()},
		{"ready when stopped", vm.Stopped, vm.Ready()},
		{"start when starting", vm.Starting, vm.StartRequested()},
		{"start when running", vm.Running, vm.StartRequested()},
		{"ready when running", vm.Running, vm.Ready()},
		{"start when stopping", vm.Stopping, vm.StartRequested()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, events, err := tt.from.Apply(tt.input)
			if !errors.Is(err, vm.ErrIllegalTransition) {
				t.Errorf("%v.Apply() error = %v, want ErrIllegalTransition", tt.from, err)
			}
			if got != tt.from {
				t.Errorf("%v.Apply() state = %v, want unchanged", tt.from, got)
			}
			if len(events) != 0 {
				t.Errorf("%v.Apply() events = %v, want none", tt.from, events)
			}
		})
	}
}

// Inputs that can race with a teardown already in progress are accepted and
// change nothing.
func TestStateApplyNoOps(t *testing.T) {
	t.Parallel()
	cause := errors.New("cleanup failed")
	tests := []struct {
		name  string
		from  vm.State
		input vm.Input
	}{
		{"stop while stopping", vm.Stopping, vm.StopRequested()},
		{"ready while stopping", vm.Stopping, vm.Ready()},
		{"failed while stopping", vm.Stopping, vm.Failed(cause)},
		{"failed while stopped", vm.Stopped, vm.Failed(cause)},
		{"exited while stopped", vm.Stopped, vm.Exited()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, events, err := tt.from.Apply(tt.input)
			if err != nil {
				t.Fatalf("%v.Apply() error = %v, want nil", tt.from, err)
			}
			if got != tt.from {
				t.Errorf("%v.Apply() state = %v, want unchanged", tt.from, got)
			}
			if len(events) != 0 {
				t.Errorf("%v.Apply() events = %v, want none", tt.from, events)
			}
		})
	}
}

func TestStateApplyFailedStartsTeardown(t *testing.T) {
	t.Parallel()
	cause := errors.New("waiting for SSH: timed out")
	for _, from := range []vm.State{vm.Starting, vm.Running} {
		t.Run(from.String(), func(t *testing.T) {
			t.Parallel()
			got, events, err := from.Apply(vm.Failed(cause))
			if err != nil {
				t.Fatalf("Apply(Failed) error = %v", err)
			}
			if got != vm.Stopping {
				t.Errorf("Apply(Failed) state = %v, want Stopping", got)
			}
			want := []vm.Event{vm.StateChanged{From: from, To: vm.Stopping, Error: "waiting for SSH: timed out"}}
			if !reflect.DeepEqual(events, want) {
				t.Errorf("Apply(Failed) events = %#v, want %#v", events, want)
			}
		})
	}
}
