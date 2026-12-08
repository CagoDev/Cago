package vm

import (
	"errors"
	"fmt"
)

// ErrIllegalTransition is returned (wrapped) by State.Apply when an input is
// not allowed in the current state.
var ErrIllegalTransition = errors.New("illegal state transition")

// State is the lifecycle state of a virtual machine.
type State int

// Lifecycle states. The zero value is Stopped.
const (
	Stopped State = iota
	Starting
	Running
	Stopping
)

// inputKind identifies an Input.
type inputKind int

const (
	inputStart inputKind = iota + 1
	inputReady
	inputStop
	inputExit
	inputFail
)

// String returns a short description of k for error messages.
func (k inputKind) String() string {
	switch k {
	case inputStart:
		return "start requested"
	case inputReady:
		return "ready"
	case inputStop:
		return "stop requested"
	case inputExit:
		return "exited"
	case inputFail:
		return "failed"
	}
	return fmt.Sprintf("input(%d)", int(k))
}

// Input is something that happened to a virtual machine and may change its
// state. Create inputs with StartRequested, Ready, StopRequested, Exited and
// Failed.
type Input struct {
	kind inputKind
	err  error
}

// StartRequested is the input for a request to start the virtual machine.
func StartRequested() Input { return Input{kind: inputStart} }

// Ready is the input for the guest having finished booting and being usable.
func Ready() Input { return Input{kind: inputReady} }

// StopRequested is the input for a request to stop the virtual machine.
func StopRequested() Input { return Input{kind: inputStop} }

// Exited is the input for the virtual machine process having ended.
func Exited() Input { return Input{kind: inputExit} }

// Failed is the input for a failure that ends the virtual machine, such as a
// boot timeout. err is reported in the resulting StateChanged event.
func Failed(err error) Input { return Input{kind: inputFail, err: err} }

// Apply computes the state that follows s when in happens, together with the
// events to emit. It performs no I/O.
//
// The transitions are:
//
//	Stopped  --StartRequested--> Starting
//	Starting --Ready-----------> Running
//	Starting --StopRequested---> Stopping
//	Running  --StopRequested---> Stopping
//	Starting --Failed----------> Stopping
//	Running  --Failed----------> Stopping
//	Starting, Running, Stopping --Exited--> Stopped
//
// A failure therefore starts the teardown; the virtual machine is Stopped only
// once its process has exited. Every state change emits one StateChanged
// event, which carries the error of a Failed input.
//
// Inputs that can race with a teardown already in progress are accepted and
// change nothing (no event, no error): StopRequested, Ready and Failed while
// Stopping, and Exited and Failed while Stopped. Errors that occur during
// cleanup are logged by the caller, not modelled as states.
//
// Any other combination returns an error wrapping ErrIllegalTransition, s
// unchanged and no events.
func (s State) Apply(in Input) (State, []Event, error) {
	next, ok := s.next(in)
	if !ok {
		return s, nil, fmt.Errorf("%w: %s while %v", ErrIllegalTransition, in.kind, s)
	}
	if next == s {
		return s, nil, nil
	}
	ev := StateChanged{From: s, To: next}
	if in.err != nil {
		ev.Error = in.err.Error()
	}
	return next, []Event{ev}, nil
}

// next returns the state that follows s on in, and whether in is accepted in
// s. An accepted input that changes nothing returns s.
func (s State) next(in Input) (State, bool) {
	switch in.kind {
	case inputStart:
		return Starting, s == Stopped
	case inputReady:
		switch s {
		case Starting:
			return Running, true
		case Stopping:
			return s, true
		}
	case inputStop:
		switch s {
		case Starting, Running:
			return Stopping, true
		case Stopping:
			return s, true
		}
	case inputFail:
		switch s {
		case Starting, Running:
			return Stopping, true
		case Stopping, Stopped:
			return s, true
		}
	case inputExit:
		return Stopped, true
	}
	return s, false
}

// String returns the lowercase name of s: "stopped", "starting", "running" or
// "stopping".
func (s State) String() string {
	switch s {
	case Stopped:
		return "stopped"
	case Starting:
		return "starting"
	case Running:
		return "running"
	case Stopping:
		return "stopping"
	}
	return fmt.Sprintf("State(%d)", int(s))
}

// MarshalText implements encoding.TextMarshaler using the String form.
func (s State) MarshalText() ([]byte, error) {
	if s < Stopped || s > Stopping {
		return nil, fmt.Errorf("invalid state %d", int(s))
	}
	return []byte(s.String()), nil
}

// UnmarshalText implements encoding.TextUnmarshaler. It accepts the names
// returned by String.
func (s *State) UnmarshalText(text []byte) error {
	for c := Stopped; c <= Stopping; c++ {
		if c.String() == string(text) {
			*s = c
			return nil
		}
	}
	return fmt.Errorf("unknown state %q", text)
}
