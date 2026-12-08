package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/CagoDev/cago/internal/vm"
	"github.com/goccy/go-yaml"
)

// ErrNotFound is returned (wrapped) when the virtual machine does not exist.
var ErrNotFound = errors.New("virtual machine not found")

// ErrExists is returned (wrapped) by Create when the virtual machine already
// exists.
var ErrExists = errors.New("virtual machine already exists")

// vmFileV1 is the layout of vm.yaml in format version 1.
type vmFileV1 struct {
	Version int `yaml:"version"`
	vm.Spec `yaml:",inline"`
}

// Create creates the virtual machine called name with the hardware spec: its
// configuration vms/<name>/vm.yaml and its empty data directory data/<name>.
//
// If either directory already exists, Create returns an error wrapping
// ErrExists. On any error, Create removes what it has created.
func (s *Store) Create(name vm.Name, spec vm.Spec) (err error) {
	defer wrapErr(&err, "create virtual machine %s", name)
	if err := checkName(name); err != nil {
		return err
	}
	p := s.VMPaths(name)
	data, err := encodeVM(spec)
	if err != nil {
		return err
	}
	for _, dir := range []string{p.DataDir, p.ConfigDir} {
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			return err
		}
	}
	// os.Mkdir fails if the directory exists, which also guards against a
	// concurrent Create of the same name.
	if err := mkdirNew(p.DataDir); err != nil {
		if errors.Is(err, ErrExists) {
			if _, statErr := os.Stat(p.Config); errors.Is(statErr, fs.ErrNotExist) {
				return fmt.Errorf("%w: %s: %w", ErrExists, p.DataDir, errOrphanedData)
			}
		}
		return err
	}
	defer removeOnError(&err, p.DataDir)
	if err := mkdirNew(p.ConfigDir); err != nil {
		return err
	}
	defer removeOnError(&err, p.ConfigDir)
	return writeFileAtomic(p.Config, data)
}

// checkName rejects the zero Name. Its paths would be the vms/ and data/
// directories themselves.
func checkName(name vm.Name) error {
	if name.IsZero() {
		return fmt.Errorf("%w: name is empty", vm.ErrInvalidName)
	}
	return nil
}

// mkdirNew creates the directory dir, which must not exist yet. An existing
// directory is reported as ErrExists.
func mkdirNew(dir string) error {
	err := os.Mkdir(dir, 0o755)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%w: %s", ErrExists, dir)
	}
	return err
}

// removeOnError removes the directory tree at path if *err is not nil, and
// adds a failure to remove it to *err.
func removeOnError(err *error, path string) {
	if *err != nil {
		*err = errors.Join(*err, os.RemoveAll(path))
	}
}

// wrapErr prefixes a non-nil *err with a description of the operation.
func wrapErr(err *error, format string, args ...any) {
	if *err != nil {
		*err = fmt.Errorf("%s: %w", fmt.Sprintf(format, args...), *err)
	}
}

// List returns the names of all virtual machines, sorted. A virtual machine
// is a directory under vms/ whose name is a valid vm.Name and which contains
// vm.yaml; the file itself is not read.
//
// Other entries under vms/ are skipped, and so are entries under data/ that
// belong to no virtual machine (for example the data left behind by an
// interrupted Delete, which a new Delete of that name removes). Each of them
// is described by one error in problems, first those of vms/ and then those
// of data/, each in file name order, so that one stray entry does not hide
// all virtual machines. Entries whose names start with a dot (such as .git)
// are hidden and skipped silently. err is set only if vms/ or data/ cannot be
// read; a missing directory counts as empty.
func (s *Store) List() (names []vm.Name, problems []error, err error) {
	vmsPath := filepath.Join(s.home, vmsDir)
	entries, err := readDirVisible(vmsPath)
	if err != nil {
		return nil, nil, fmt.Errorf("list virtual machines: %w", err)
	}
	// os.ReadDir sorts by file name, which is also the order of the names.
	for _, e := range entries {
		path := filepath.Join(vmsPath, e)
		name, err := checkVMDir(path)
		if err != nil {
			problems = append(problems, fmt.Errorf("skipping %s: %w", path, err))
			continue
		}
		names = append(names, name)
	}

	dataPath := filepath.Join(s.home, dataDir)
	entries, err = readDirVisible(dataPath)
	if err != nil {
		return nil, nil, fmt.Errorf("list virtual machines: %w", err)
	}
	for _, e := range entries {
		if !slices.ContainsFunc(names, func(n vm.Name) bool { return n.String() == e }) {
			problems = append(problems, fmt.Errorf("skipping %s: %w", filepath.Join(dataPath, e), errOrphanedData))
		}
	}
	return names, problems, nil
}

// errOrphanedData describes a data directory that has no virtual machine
// configuration.
var errOrphanedData = errors.New("data directory without a configuration " +
	"(left over from an interrupted delete?); deleting the virtual machine of that name removes it")

// readDirVisible returns the sorted names of the entries in dir, leaving out
// hidden entries (names starting with a dot). A missing dir has no entries.
func readDirVisible(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

// checkVMDir reports whether path is the configuration directory of a
// virtual machine, and returns its name.
func checkVMDir(path string) (vm.Name, error) {
	name, err := vm.ParseName(filepath.Base(path))
	if err != nil {
		return vm.Name{}, err
	}
	fi, err := os.Stat(path)
	if err != nil {
		return vm.Name{}, err
	}
	if !fi.IsDir() {
		return vm.Name{}, errors.New("not a directory")
	}
	fi, err = os.Stat(filepath.Join(path, vmConfigFile))
	if err != nil {
		return vm.Name{}, fmt.Errorf("no %s: %w", vmConfigFile, err)
	}
	if !fi.Mode().IsRegular() {
		return vm.Name{}, fmt.Errorf("%s is not a regular file", vmConfigFile)
	}
	return name, nil
}

// Load reads the hardware spec of the virtual machine called name.
func (s *Store) Load(name vm.Name) (vm.Spec, error) {
	if err := checkName(name); err != nil {
		return vm.Spec{}, err
	}
	path := s.VMPaths(name).Config
	data, err := readFile(path)
	if err != nil {
		return vm.Spec{}, fmt.Errorf("load virtual machine %s: %w", name, notFound(err, name))
	}
	spec, err := decodeVM(data)
	if err != nil {
		return vm.Spec{}, fmt.Errorf("virtual machine configuration %s: %w", path, err)
	}
	return spec, nil
}

// Save replaces the hardware spec of the existing virtual machine called
// name. The file is replaced atomically: on error, the old configuration is
// kept.
func (s *Store) Save(name vm.Name, spec vm.Spec) (err error) {
	defer wrapErr(&err, "save virtual machine %s", name)
	if err := checkName(name); err != nil {
		return err
	}
	data, err := encodeVM(spec)
	if err != nil {
		return err
	}
	path := s.VMPaths(name).Config
	if _, err := os.Stat(path); err != nil {
		return notFound(err, name)
	}
	// The virtual machine may be deleted between the check and the write.
	return notFound(writeFileAtomic(path, data), name)
}

// notFound translates a "file does not exist" error about the virtual
// machine called name into ErrNotFound. Other errors are returned unchanged.
func notFound(err error, name vm.Name) error {
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	return err
}

// Delete removes the virtual machine called name: its configuration directory
// vms/<name> and its data directory data/<name>, including the disk.
func (s *Store) Delete(name vm.Name) (err error) {
	defer wrapErr(&err, "delete virtual machine %s", name)
	// Never let the zero name turn into the vms/ or data/ directory.
	if err := checkName(name); err != nil {
		return err
	}
	p := s.VMPaths(name)
	dirs := []string{p.ConfigDir, p.DataDir}
	found := false
	for _, dir := range dirs {
		if _, err := os.Lstat(dir); err == nil {
			found = true
		}
	}
	if !found {
		return fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	// The configuration goes first so that the virtual machine disappears
	// from List even if removing the data fails halfway. A later Delete
	// removes what is left.
	for _, dir := range dirs {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	return nil
}

// decodeVM decodes the contents of vm.yaml.
func decodeVM(data []byte) (vm.Spec, error) {
	if _, err := readVersion(data); err != nil {
		return vm.Spec{}, err
	}
	// Version 1 is the only format so far.
	var f vmFileV1
	if err := decodeStrict(data, &f); err != nil {
		return vm.Spec{}, err
	}
	if err := f.Spec.Validate(); err != nil {
		return vm.Spec{}, err
	}
	return f.Spec, nil
}

// encodeVM returns the contents of vm.yaml for spec, which must be valid.
func encodeVM(spec vm.Spec) ([]byte, error) {
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	return yaml.Marshal(vmFileV1{Version: formatVersion, Spec: spec})
}
