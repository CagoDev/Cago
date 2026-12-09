package vm

import (
	"encoding/json"
	"fmt"

	"github.com/CagoDev/cago/internal/l10n"
)

// Event is a notification about a virtual machine, sent from the agent to
// subscribed clients.
type Event interface {
	// EventType returns the stable name of the event type.
	EventType() string
}

// StateChanged is emitted whenever a virtual machine changes state.
//
// Its JSON form is {"from":F,"to":T,"error":E,"failure":X}: E is the English
// text of Err, for programs and people that read the JSON, and X its
// l10n.Encode form, from which the error is restored so that it can be
// translated. Both are left out if Err is nil or has no text. A form without
// X, as an agent of an earlier version sends it, restores Err from E as plain
// text (see l10n.Restore).
type StateChanged struct {
	From State
	To   State
	// Err is the failure that caused the change, or nil if there is none.
	Err error
}

// stateChangedJSON is the JSON form of StateChanged.
type stateChangedJSON struct {
	From    State         `json:"from"`
	To      State         `json:"to"`
	Error   string        `json:"error,omitempty"`
	Failure *l10n.Encoded `json:"failure,omitempty"`
}

// MarshalJSON implements json.Marshaler.
func (e StateChanged) MarshalJSON() ([]byte, error) {
	j := stateChangedJSON{From: e.From, To: e.To}
	if e.Err != nil && e.Err.Error() != "" {
		j.Error, j.Failure = e.Err.Error(), l10n.Encode(e.Err)
	}
	return json.Marshal(j)
}

// UnmarshalJSON implements json.Unmarshaler.
func (e *StateChanged) UnmarshalJSON(data []byte) error {
	var j stateChangedJSON
	if err := json.Unmarshal(data, &j); err != nil {
		return err
	}
	*e = StateChanged{From: j.From, To: j.To, Err: l10n.Restore(j.Failure, j.Error)}
	return nil
}

// EventType returns "state-changed".
func (StateChanged) EventType() string { return "state-changed" }

// Stage is a step of starting a virtual machine, reported by Progress.
type Stage int

// Boot stages, in the order in which they occur. The zero value is not a
// valid stage.
const (
	StageDownloadingImage Stage = iota + 1
	StageCreatingDisk
	StageStartingVM
	StageWaitingForSSH
	StageProvisioning
	// StageRunningHooks is reported once for every first-boot and boot hook,
	// with the hook's name in Progress.Hook (hooks.md §6).
	StageRunningHooks
)

// String returns the stable name of st, for example "waiting-for-ssh".
func (st Stage) String() string {
	switch st {
	case StageDownloadingImage:
		return "downloading-image"
	case StageCreatingDisk:
		return "creating-disk"
	case StageStartingVM:
		return "starting-vm"
	case StageWaitingForSSH:
		return "waiting-for-ssh"
	case StageProvisioning:
		return "provisioning"
	case StageRunningHooks:
		return "running-hooks"
	}
	return fmt.Sprintf("Stage(%d)", int(st))
}

// MarshalText implements encoding.TextMarshaler using the String form.
func (st Stage) MarshalText() ([]byte, error) {
	if st < StageDownloadingImage || st > StageRunningHooks {
		return nil, fmt.Errorf("invalid stage %d", int(st))
	}
	return []byte(st.String()), nil
}

// UnmarshalText implements encoding.TextUnmarshaler. It accepts the names
// returned by String.
func (st *Stage) UnmarshalText(text []byte) error {
	for c := StageDownloadingImage; c <= StageRunningHooks; c++ {
		if c.String() == string(text) {
			*st = c
			return nil
		}
	}
	return fmt.Errorf("unknown stage %q", text)
}

// Progress reports that starting a virtual machine has reached a stage. It is
// emitted by the components that perform the stages, not by State.Apply.
type Progress struct {
	Stage Stage `json:"stage"`
	// Hook is the name of the hook that is running, for StageRunningHooks;
	// empty for the other stages.
	Hook string `json:"hook,omitempty"`
}

// EventType returns "progress".
func (Progress) EventType() string { return "progress" }
