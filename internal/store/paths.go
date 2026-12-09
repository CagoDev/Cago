package store

import (
	"path/filepath"

	"github.com/CagoDev/cago/internal/vm"
)

// Names of the entries in the data directory (architecture §4.8.1).
const (
	configFile   = "config.yaml"
	vmsDir       = "vms"
	dataDir      = "data"
	vmConfigFile = "vm.yaml"
	hooksFile    = "hooks.yaml"
	stateFile    = "state.json"
)

// VMPaths holds the paths of the files and directories of one virtual
// machine. None of them is guaranteed to exist.
type VMPaths struct {
	// ConfigDir is the user-editable configuration directory vms/<name>.
	ConfigDir string
	// Config is the virtual machine configuration vms/<name>/vm.yaml.
	Config string
	// Hooks is the optional hook configuration vms/<name>/hooks.yaml
	// (hooks.md §4).
	Hooks string
	// DataDir is the directory maintained by Cago, data/<name>.
	DataDir string
	// Disk is the system disk data/<name>/disk.qcow2.
	Disk string
	// CIData is the cloud-init image data/<name>/cidata.iso.
	CIData string
	// State is the runtime state data/<name>/state.json, written only by
	// the agent.
	State string
	// KnownHosts holds the SSH host keys of the guest,
	// data/<name>/known_hosts.
	KnownHosts string
	// FirstBootPending is the empty marker file
	// data/<name>/first-boot-pending, present until the first-boot hooks
	// have succeeded once (hooks.md §3).
	FirstBootPending string
	// Logs is the log directory data/<name>/logs.
	Logs string
	// Lock is the lock file run/<name>.lock held by the VM's agent while it
	// runs (platform.TryLock).
	Lock string
}

// VMPaths returns the paths of the virtual machine called name.
//
// VMPaths panics if name is the zero vm.Name: its paths would be the vms/ and
// data/ directories themselves, and passing it is a programming error. The
// other methods of Store return an error wrapping vm.ErrInvalidName instead.
func (s *Store) VMPaths(name vm.Name) VMPaths {
	if name.IsZero() {
		panic("store: VMPaths called with the zero vm.Name")
	}
	cfg := filepath.Join(s.home, vmsDir, name.String())
	data := filepath.Join(s.home, dataDir, name.String())
	return VMPaths{
		ConfigDir:        cfg,
		Config:           filepath.Join(cfg, vmConfigFile),
		Hooks:            filepath.Join(cfg, hooksFile),
		DataDir:          data,
		Disk:             filepath.Join(data, "disk.qcow2"),
		CIData:           filepath.Join(data, "cidata.iso"),
		State:            filepath.Join(data, stateFile),
		KnownHosts:       filepath.Join(data, "known_hosts"),
		FirstBootPending: filepath.Join(data, "first-boot-pending"),
		Logs:             filepath.Join(data, "logs"),
		Lock:             filepath.Join(s.RunDir(), name.String()+".lock"),
	}
}

// ImagesDir returns the base image cache directory, images/.
func (s *Store) ImagesDir() string { return filepath.Join(s.home, "images") }

// RuntimeDir returns the directory of the runtime distributed with Cago,
// runtime/. QEMU is installed in runtime/qemu/<version>.
func (s *Store) RuntimeDir() string { return filepath.Join(s.home, "runtime") }

// SSHDir returns the directory of the SSH keys used by Cago, ssh/.
func (s *Store) SSHDir() string { return filepath.Join(s.home, "ssh") }

// RunDir returns the directory of the lock files, run/.
func (s *Store) RunDir() string { return filepath.Join(s.home, "run") }
