package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

// stateVersion is the newest format version of state.json, which this build
// writes for a state with a failure. A state without one is written in
// version 1, which an earlier version of Cago can read too. Both are read.
//
// Version 2 added the field "failure": the error in its l10n.Encode form,
// next to its English text in "error", so that the error can be translated
// when it is shown. Version 1 has only the text.
const stateVersion = 2

// State is the runtime state of a virtual machine, stored in
// data/<name>/state.json. Only the agent of the virtual machine writes it.
type State struct {
	// State is the lifecycle state.
	State vm.State
	// PID is the process ID of the agent, or 0 if no agent runs.
	PID int
	// Err is why the virtual machine failed, so that it can be shown after
	// the agent has exited, or nil if nothing failed. Once loaded, it is an
	// error restored by l10n.Decode, or, from a file of version 1, an error
	// with the recorded text.
	Err error
}

// stateFileV1 is the layout of state.json in format version 1.
type stateFileV1 struct {
	Version int      `json:"version"`
	State   vm.State `json:"state"`
	PID     int      `json:"pid"`
	Error   string   `json:"error,omitempty"`
}

// stateFileV2 is the layout of state.json in format version 2: Error is the
// English text of the failure, for people reading the file, and Failure the
// same error in its l10n.Encode form.
type stateFileV2 struct {
	Version int           `json:"version"`
	State   vm.State      `json:"state"`
	PID     int           `json:"pid"`
	Error   string        `json:"error,omitempty"`
	Failure *l10n.Encoded `json:"failure,omitempty"`
}

// SaveState replaces the runtime state of the virtual machine called name.
// The file is replaced atomically: on error, the old state is kept.
func (s *Store) SaveState(name vm.Name, state State) (err error) {
	defer wrapErr(&err, "save state of virtual machine %s", name)
	if err := checkName(name); err != nil {
		return err
	}
	// Without a failure, the layout of version 1 holds everything, and an
	// earlier version of Cago can still read the file.
	var v any = stateFileV1{Version: 1, State: state.State, PID: state.PID}
	if state.Err != nil && state.Err.Error() != "" {
		v = stateFileV2{Version: stateVersion, State: state.State, PID: state.PID,
			Error: state.Err.Error(), Failure: l10n.Encode(state.Err)}
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	// A missing data directory, also one deleted concurrently, makes the
	// write fail with "not exist".
	return notFound(writeFileAtomic(s.VMPaths(name).State, append(data, '\n')), name)
}

// LoadState reads the runtime state of the virtual machine called name. A
// missing state file means the virtual machine is stopped: the result is
// State{State: vm.Stopped, PID: 0}. If the data directory data/<name> does
// not exist, the error wraps ErrNotFound.
func (s *Store) LoadState(name vm.Name) (State, error) {
	if err := checkName(name); err != nil {
		return State{}, err
	}
	p := s.VMPaths(name)
	path := p.State
	data, err := readFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if _, err := os.Stat(p.DataDir); err != nil {
			return State{}, fmt.Errorf("load state of virtual machine %s: %w", name, notFound(err, name))
		}
		return State{State: vm.Stopped}, nil
	}
	if err != nil {
		return State{}, fmt.Errorf("load state of virtual machine %s: %w", name, err)
	}
	state, err := decodeState(data)
	if err != nil {
		return State{}, fmt.Errorf("state file %s: %w", path, err)
	}
	return state, nil
}

// decodeState decodes the contents of state.json, of any version this build
// reads.
func decodeState(data []byte) (State, error) {
	var header struct {
		Version *int `json:"version"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return State{}, err
	}
	version, err := checkVersion(header.Version, stateVersion)
	if err != nil {
		return State{}, err
	}
	if version == 1 {
		var f stateFileV1
		if err := decodeJSONStrict(data, &f); err != nil {
			return State{}, err
		}
		return State{State: f.State, PID: f.PID, Err: l10n.Restore(nil, f.Error)}, nil
	}
	var f stateFileV2
	if err := decodeJSONStrict(data, &f); err != nil {
		return State{}, err
	}
	return State{State: f.State, PID: f.PID, Err: l10n.Restore(f.Failure, f.Error)}, nil
}

// decodeJSONStrict decodes the JSON document data into v. Unknown fields are
// an error.
func decodeJSONStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}
