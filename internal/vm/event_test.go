package vm_test

import (
	"encoding/json"
	"testing"

	"github.com/CagoDev/cago/internal/vm"
)

func TestStateChangedJSON(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		ev   vm.StateChanged
		want string
	}{
		{"without error", vm.StateChanged{From: vm.Stopped, To: vm.Starting}, `{"from":"stopped","to":"starting"}`},
		{"with error", vm.StateChanged{From: vm.Running, To: vm.Stopped, Error: "boom"}, `{"from":"running","to":"stopped","error":"boom"}`},
		{"stopping", vm.StateChanged{From: vm.Running, To: vm.Stopping}, `{"from":"running","to":"stopping"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b, err := json.Marshal(tt.ev)
			if err != nil {
				t.Fatalf("Marshal error = %v", err)
			}
			if string(b) != tt.want {
				t.Errorf("Marshal = %s, want %s", b, tt.want)
			}
			var got vm.StateChanged
			if err := json.Unmarshal(b, &got); err != nil {
				t.Fatalf("Unmarshal error = %v", err)
			}
			if got != tt.ev {
				t.Errorf("Unmarshal = %+v, want %+v", got, tt.ev)
			}
		})
	}
}

func TestStateUnmarshalRejectsUnknownName(t *testing.T) {
	t.Parallel()
	var s vm.State
	if err := json.Unmarshal([]byte(`"paused"`), &s); err == nil {
		t.Errorf("Unmarshal(paused) = %v, want error", s)
	}
}

func TestEventTypeNames(t *testing.T) {
	t.Parallel()
	if got := (vm.StateChanged{}).EventType(); got != "state-changed" {
		t.Errorf("StateChanged.EventType() = %q, want %q", got, "state-changed")
	}
}

func TestProgressJSON(t *testing.T) {
	t.Parallel()
	tests := []struct {
		stage vm.Stage
		want  string
	}{
		{vm.StageDownloadingImage, `{"stage":"downloading-image"}`},
		{vm.StageCreatingDisk, `{"stage":"creating-disk"}`},
		{vm.StageStartingVM, `{"stage":"starting-vm"}`},
		{vm.StageWaitingForSSH, `{"stage":"waiting-for-ssh"}`},
		{vm.StageProvisioning, `{"stage":"provisioning"}`},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			t.Parallel()
			ev := vm.Progress{Stage: tt.stage}
			b, err := json.Marshal(ev)
			if err != nil {
				t.Fatalf("Marshal error = %v", err)
			}
			if string(b) != tt.want {
				t.Errorf("Marshal = %s, want %s", b, tt.want)
			}
			var got vm.Progress
			if err := json.Unmarshal(b, &got); err != nil {
				t.Fatalf("Unmarshal error = %v", err)
			}
			if got != ev {
				t.Errorf("Unmarshal = %+v, want %+v", got, ev)
			}
		})
	}
	if got := (vm.Progress{}).EventType(); got != "progress" {
		t.Errorf("Progress.EventType() = %q, want %q", got, "progress")
	}
	var s vm.Stage
	if err := json.Unmarshal([]byte(`"compiling"`), &s); err == nil {
		t.Errorf("Unmarshal(compiling) = %v, want error", s)
	}
}

func TestMarshalTextRejectsInvalidValues(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		v    any
	}{
		{"state out of range", vm.State(4)},
		{"negative state", vm.State(-1)},
		{"zero stage", vm.Stage(0)},
		{"stage out of range", vm.Stage(6)},
		{"zero progress", vm.Progress{}},
		{"state changed with invalid state", vm.StateChanged{From: vm.Running, To: vm.State(9)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if b, err := json.Marshal(tt.v); err == nil {
				t.Errorf("Marshal(%#v) = %s, want error", tt.v, b)
			}
		})
	}
}
