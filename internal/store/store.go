// Package store owns the layout of the Cago data directory (CAGO_HOME) and
// reads and writes the files in it: the global configuration, the virtual
// machine configurations and the runtime state written by the agent.
package store

import (
	"fmt"
	"path/filepath"
)

// Store is the data directory. It holds no open files; every method reads or
// writes the file system directly.
//
// Each file is replaced atomically, so a reader never sees a partly written
// file, and reading while another process replaces a file is safe. Store
// does not lock anything, however: callers must serialise Create, Delete,
// Save and SaveState for the same virtual machine, across processes, for
// example with the file locks of the platform package in RunDir.
type Store struct {
	home string
}

// Open returns the Store rooted at home, which must be an absolute path. The
// directory does not need to exist: it is created on the first write.
func Open(home string) (*Store, error) {
	if !filepath.IsAbs(home) {
		return nil, fmt.Errorf("data directory %q is not an absolute path", home)
	}
	return &Store{home: filepath.Clean(home)}, nil
}

// Home returns the data directory, as given to Open but cleaned. Hooks
// receive it in CAGO_HOME (hooks.md §7).
func (s *Store) Home() string { return s.home }
