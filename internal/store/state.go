package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/CagoDev/cago/internal/vm"
)

// State is the runtime state of a virtual machine, stored in
// data/<name>/state.json. Only the agent of the virtual machine writes it.
type State struct {
	// State is the lifecycle state.
	State vm.State
	// PID is the process ID of the agent, or 0 if no agent runs.
	PID int
	// Error describes why the virtual machine failed, so that it can be
	// shown after the agent has exited. It is empty if nothing failed.
	Error string
}

// stateFileV1 is the layout of state.json in format version 1.
type stateFileV1 struct {
	Version int      `json:"version"`
	State   vm.State `json:"state"`
	PID     int      `json:"pid"`
	Error   string   `json:"error,omitempty"`
}

// SaveState replaces the runtime state of the virtual machine called name.
// The file is replaced atomically: on error, the old state is kept.
func (s *Store) SaveState(name vm.Name, state State) (err error) {
	defer wrapErr(&err, "save state of virtual machine %s", name)
	if err := checkName(name); err != nil {
		return err
	}
	data, err := json.Marshal(stateFileV1{Version: formatVersion, State: state.State, PID: state.PID, Error: state.Error})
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

// decodeState decodes the contents of state.json.
func decodeState(data []byte) (State, error) {
	var header struct {
		Version *int `json:"version"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return State{}, err
	}
	if _, err := checkVersion(header.Version); err != nil {
		return State{}, err
	}
	// Version 1 is the only format so far.
	var f stateFileV1
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return State{}, err
	}
	return State{State: f.State, PID: f.PID, Error: f.Error}, nil
}
