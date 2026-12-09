package store_test

import (
	"path/filepath"
	"testing"

	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
)

// newStore opens a Store on a fresh temporary data directory.
func newStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	home := t.TempDir()
	s, err := store.Open(home)
	if err != nil {
		t.Fatalf("Open(%q): %v", home, err)
	}
	return s, home
}

// mustName parses a name that is known to be valid.
func mustName(t *testing.T, s string) vm.Name {
	t.Helper()
	n, err := vm.ParseName(s)
	if err != nil {
		t.Fatalf("ParseName(%q): %v", s, err)
	}
	return n
}

func TestVMPathsPanicsOnZeroName(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	defer func() {
		if recover() == nil {
			t.Error("VMPaths(zero name) did not panic")
		}
	}()
	p := s.VMPaths(vm.Name{})
	t.Errorf("VMPaths(zero name) = %+v, want a panic", p)
}

func TestPathsFollowTheDataDirectoryLayout(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	j := filepath.Join

	dirs := map[string][2]string{
		"Home":       {s.Home(), home},
		"ImagesDir":  {s.ImagesDir(), j(home, "images")},
		"RuntimeDir": {s.RuntimeDir(), j(home, "runtime")},
		"SSHDir":     {s.SSHDir(), j(home, "ssh")},
		"RunDir":     {s.RunDir(), j(home, "run")},
	}
	for what, got := range dirs {
		if got[0] != got[1] {
			t.Errorf("%s() = %q, want %q", what, got[0], got[1])
		}
	}

	want := store.VMPaths{
		ConfigDir:        j(home, "vms", "work"),
		Config:           j(home, "vms", "work", "vm.yaml"),
		Hooks:            j(home, "vms", "work", "hooks.yaml"),
		DataDir:          j(home, "data", "work"),
		Disk:             j(home, "data", "work", "disk.qcow2"),
		CIData:           j(home, "data", "work", "cidata.iso"),
		State:            j(home, "data", "work", "state.json"),
		KnownHosts:       j(home, "data", "work", "known_hosts"),
		FirstBootPending: j(home, "data", "work", "first-boot-pending"),
		Logs:             j(home, "data", "work", "logs"),
		Lock:             j(home, "run", "work.lock"),
	}
	if got := s.VMPaths(mustName(t, "work")); got != want {
		t.Errorf("VMPaths(work) = %+v, want %+v", got, want)
	}
}

func TestOpenRejectsRelativePath(t *testing.T) {
	t.Parallel()
	if _, err := store.Open("relative/cago"); err == nil {
		t.Fatal("Open with a relative path succeeded, want error")
	}
}
