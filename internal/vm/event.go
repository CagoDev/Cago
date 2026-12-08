package vm

import "fmt"

// Event is a notification about a virtual machine, sent from the agent to
// subscribed clients.
type Event interface {
	// EventType returns the stable name of the event type.
	EventType() string
}

// StateChanged is emitted whenever a virtual machine changes state.
type StateChanged struct {
	From State `json:"from"`
	To   State `json:"to"`
	// Error describes the failure that caused the change, if any.
	Error string `json:"error,omitempty"`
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
	}
	return fmt.Sprintf("Stage(%d)", int(st))
}

// MarshalText implements encoding.TextMarshaler using the String form.
func (st Stage) MarshalText() ([]byte, error) {
	if st < StageDownloadingImage || st > StageProvisioning {
		return nil, fmt.Errorf("invalid stage %d", int(st))
	}
	return []byte(st.String()), nil
}

// UnmarshalText implements encoding.TextUnmarshaler. It accepts the names
// returned by String.
func (st *Stage) UnmarshalText(text []byte) error {
	for c := StageDownloadingImage; c <= StageProvisioning; c++ {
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
}

// EventType returns "progress".
func (Progress) EventType() string { return "progress" }
