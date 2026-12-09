package vm_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/CagoDev/cago/internal/l10n"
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
		{"with error", vm.StateChanged{From: vm.Running, To: vm.Stopped, Err: errors.New("boom")},
			`{"from":"running","to":"stopped","error":"boom","failure":{"text":"boom"}}`},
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
			if got.From != tt.ev.From || got.To != tt.ev.To || errText(got.Err) != errText(tt.ev.Err) {
				t.Errorf("Unmarshal = %+v, want %+v", got, tt.ev)
			}
		})
	}
}

// errText returns the message of err, or "" for nil.
func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestStateChangedJSONKeepsATranslatableError(t *testing.T) {
	t.Parallel()
	_, cause := vm.ParseName("")
	if cause == nil {
		t.Fatal("ParseName(\"\") succeeded")
	}
	ev := vm.StateChanged{From: vm.Starting, To: vm.Stopping, Err: fmt.Errorf("boot: %w", cause)}
	b, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	var got vm.StateChanged
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Err == nil {
		t.Fatalf("Unmarshal(%s).Err = nil", b)
	}
	if s, want := l10n.New().Error(got.Err), "boot: invalid virtual machine name: name is empty"; s != want {
		t.Errorf("Localizer.Error(decoded) = %q, want %q", s, want)
	}
	// The message survives: the decoded error encodes like the original.
	enc, want := l10n.Encode(got.Err), l10n.Encode(ev.Err)
	if enc.Cause == nil || want.Cause == nil || enc.Cause.ID == "" || enc.Cause.ID != want.Cause.ID {
		t.Errorf("decoded error encodes as %+v, want %+v", enc, want)
	}
}

func TestStateChangedJSONWithAnEmptyError(t *testing.T) {
	t.Parallel()
	// An error without text describes no failure: it is not written, and
	// an empty encoded form is read as no failure.
	b, err := json.Marshal(vm.StateChanged{From: vm.Starting, To: vm.Stopping, Err: errors.New("")})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"from":"starting","to":"stopping"}`; string(b) != want {
		t.Errorf("Marshal = %s, want %s", b, want)
	}
	for _, in := range []string{
		`{"from":"starting","to":"stopping","failure":{}}`,
		`{"from":"starting","to":"stopping","error":"","failure":{"text":""}}`,
	} {
		var got vm.StateChanged
		if err := json.Unmarshal([]byte(in), &got); err != nil {
			t.Fatal(err)
		}
		if got.Err != nil {
			t.Errorf("Unmarshal(%s).Err = %#v, want nil", in, got.Err)
		}
	}
}

func TestStateChangedJSONWithoutFailureField(t *testing.T) {
	t.Parallel()
	// An agent of an older version sends only the text.
	var got vm.StateChanged
	if err := json.Unmarshal([]byte(`{"from":"starting","to":"stopping","error":"boot timed out"}`), &got); err != nil {
		t.Fatal(err)
	}
	if got.Err == nil || got.Err.Error() != "boot timed out" || l10n.New().Error(got.Err) != "boot timed out" {
		t.Errorf("Err = %v, want boot timed out", got.Err)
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
		hook  string
		want  string
	}{
		{vm.StageDownloadingImage, "", `{"stage":"downloading-image"}`},
		{vm.StageCreatingDisk, "", `{"stage":"creating-disk"}`},
		{vm.StageStartingVM, "", `{"stage":"starting-vm"}`},
		{vm.StageWaitingForSSH, "", `{"stage":"waiting-for-ssh"}`},
		{vm.StageProvisioning, "", `{"stage":"provisioning"}`},
		// hooks.md §6.
		{vm.StageRunningHooks, "install-node", `{"stage":"running-hooks","hook":"install-node"}`},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			t.Parallel()
			ev := vm.Progress{Stage: tt.stage, Hook: tt.hook}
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
		{"stage out of range", vm.Stage(7)},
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
