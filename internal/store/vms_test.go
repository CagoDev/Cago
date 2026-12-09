package store_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
)

// isDir reports whether path is an existing directory.
func isDir(t *testing.T, path string) bool {
	t.Helper()
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

// dirNames returns the sorted entry names of dir, or nil if dir does not
// exist.
func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestLoadReturnsTheCreatedSpec(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	name := mustName(t, "work")
	spec := vm.Spec{CPUs: 4, Memory: 1536 * vm.MiB, Disk: 64 * vm.GiB}
	if err := s.Create(name, spec); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := s.Load(name)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got != spec {
		t.Errorf("Load = %+v, want %+v", got, spec)
	}
}

func TestLoadAcceptsCommentsAndTheDocumentMarker(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	content := "# Virtual machine work\n---\nversion: 1 # format\ncpus: 2\nmemory: 4GiB # RAM\ndisk: 20GiB\n"
	writeFile(t, filepath.Join(home, "vms", "work", "vm.yaml"), content)
	got, err := s.Load(mustName(t, "work"))
	if err != nil || got != vm.DefaultSpec() {
		t.Errorf("Load = %+v, %v; want %+v", got, err, vm.DefaultSpec())
	}
}

func TestLoadMissingVMIsNotFound(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	_, err := s.Load(mustName(t, "work"))
	if !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Load error = %v, want ErrNotFound", err)
	}
}

func TestLoadRejectsInvalidFiles(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		content string
		target  error // nil: any error
	}{
		{"unknown key", "version: 1\ncpus: 2\nmemory: 4GiB\ndisk: 20GiB\ncpu: 4\n", nil},
		{"missing version", "cpus: 2\nmemory: 4GiB\ndisk: 20GiB\n", nil},
		{"newer version", "version: 2\ncpus: 2\nmemory: 4GiB\ndisk: 20GiB\n", store.ErrUnsupportedVersion},
		{"size without unit", "version: 1\ncpus: 2\nmemory: 4096\ndisk: 20GiB\n", nil},
		{"decimal size unit", "version: 1\ncpus: 2\nmemory: 4GB\ndisk: 20GiB\n", nil},
		{"too few CPUs", "version: 1\ncpus: 0\nmemory: 4GiB\ndisk: 20GiB\n", vm.ErrInvalidSpec},
		{"missing disk", "version: 1\ncpus: 2\nmemory: 4GiB\n", vm.ErrInvalidSpec},
		{"empty file", "", nil},
		{"malformed YAML", "version: 1\ncpus: [2\n", nil},
		{"fractional CPUs", "version: 1\ncpus: 2.5\nmemory: 4GiB\ndisk: 20GiB\n", nil},
		{"float CPUs", "version: 1\ncpus: 2.0\nmemory: 4GiB\ndisk: 20GiB\n", nil},
		{"quoted CPUs", "version: 1\ncpus: \"2\"\nmemory: 4GiB\ndisk: 20GiB\n", nil},
		{"hexadecimal CPUs", "version: 1\ncpus: 0x2\nmemory: 4GiB\ndisk: 20GiB\n", nil},
		{"octal CPUs", "version: 1\ncpus: 0o2\nmemory: 4GiB\ndisk: 20GiB\n", nil},
		{"tagged CPUs", "version: 1\ncpus: !!int 2\nmemory: 4GiB\ndisk: 20GiB\n", nil},
		{"fractional version", "version: 1.5\ncpus: 2\nmemory: 4GiB\ndisk: 20GiB\n", nil},
		{"quoted version", "version: \"1\"\ncpus: 2\nmemory: 4GiB\ndisk: 20GiB\n", nil},
		{"duplicate key", "version: 1\ncpus: 2\ncpus: 4\nmemory: 4GiB\ndisk: 20GiB\n", nil},
		{"second document", "version: 1\ncpus: 2\nmemory: 4GiB\ndisk: 20GiB\n---\nversion: 1\ncpus: 4\n", nil},
		{"anchor and alias", "version: 1\ncpus: &n 2\nmemory: 4GiB\ndisk: 20GiB\nx: *n\n", nil},
		{"alias value", "version: &v 1\ncpus: *v\nmemory: 4GiB\ndisk: 20GiB\n", nil},
		{"merge key", "version: 1\n<<: {cpus: 2, memory: 4GiB}\ndisk: 20GiB\n", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, home := newStore(t)
			writeFile(t, filepath.Join(home, "vms", "work", "vm.yaml"), tt.content)
			_, err := s.Load(mustName(t, "work"))
			if err == nil {
				t.Fatalf("Load(%q) succeeded, want error", tt.content)
			}
			t.Logf("Load error: %v", err)
			if tt.target != nil && !errors.Is(err, tt.target) {
				t.Errorf("Load(%q) error = %v, want %v", tt.content, err, tt.target)
			}
		})
	}
}

func TestCreateExistingVMFails(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		existing string // directory that already exists, relative to home
	}{
		{"configuration exists", "vms/work"},
		{"data exists", "data/work"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, home := newStore(t)
			marker := filepath.Join(home, filepath.FromSlash(tt.existing), "keep")
			writeFile(t, marker, "old")

			err := s.Create(mustName(t, "work"), vm.DefaultSpec())
			if !errors.Is(err, store.ErrExists) {
				t.Fatalf("Create error = %v, want ErrExists", err)
			}
			entries := map[string][]string{
				"vms/work":  nil,
				"data/work": nil,
			}
			entries[tt.existing] = []string{"keep"}
			for dir, want := range entries {
				got := dirNames(t, filepath.Join(home, filepath.FromSlash(dir)))
				if !slices.Equal(got, want) {
					t.Errorf("%s contains %q, want %q", dir, got, want)
				}
			}
		})
	}
}

func TestCreateInvalidSpecCreatesNothing(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	spec := vm.DefaultSpec()
	spec.CPUs = 0
	err := s.Create(mustName(t, "work"), spec)
	if !errors.Is(err, vm.ErrInvalidSpec) {
		t.Fatalf("Create error = %v, want ErrInvalidSpec", err)
	}
	if got := dirNames(t, home); got != nil {
		t.Errorf("data directory contains %q, want nothing", got)
	}
}

func TestZeroNameIsRejected(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	var zero vm.Name
	ops := map[string]func() error{
		"Create": func() error { return s.Create(zero, vm.DefaultSpec()) },
		"Load":   func() error { _, err := s.Load(zero); return err },
		"Save":   func() error { return s.Save(zero, vm.DefaultSpec()) },
		"Delete": func() error { return s.Delete(zero) },
		"SaveState": func() error {
			return s.SaveState(zero, store.State{State: vm.Running, PID: 1})
		},
		"LoadState":             func() error { _, err := s.LoadState(zero); return err },
		"LoadHooks":             func() error { _, err := s.LoadHooks(zero); return err },
		"MarkFirstBootPending":  func() error { return s.MarkFirstBootPending(zero) },
		"FirstBootPending":      func() error { _, err := s.FirstBootPending(zero); return err },
		"ClearFirstBootPending": func() error { return s.ClearFirstBootPending(zero) },
	}
	for op, call := range ops {
		if err := call(); !errors.Is(err, vm.ErrInvalidName) {
			t.Errorf("%s(zero name) error = %v, want ErrInvalidName", op, err)
		}
	}
	if got := dirNames(t, home); got != nil {
		t.Errorf("data directory contains %q, want nothing", got)
	}
}

func TestSaveReplacesTheSpec(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	name := mustName(t, "work")
	if err := s.Create(name, vm.DefaultSpec()); err != nil {
		t.Fatal(err)
	}
	next := vm.Spec{CPUs: 8, Memory: 16 * vm.GiB, Disk: 100 * vm.GiB}
	if err := s.Save(name, next); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(home, "vms", "work", "vm.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	want := "version: 1\ncpus: 8\nmemory: 16GiB\ndisk: 100GiB\n"
	if string(got) != want {
		t.Errorf("vm.yaml = %q, want %q", got, want)
	}
	if got := dirNames(t, filepath.Join(home, "vms", "work")); !slices.Equal(got, []string{"vm.yaml"}) {
		t.Errorf("vms/work contains %q, want only vm.yaml", got)
	}
}

func TestSaveMissingVMIsNotFound(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	// The vms directory exists, but not the virtual machine.
	if err := os.Mkdir(filepath.Join(home, "vms"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := s.Save(mustName(t, "work"), vm.DefaultSpec())
	if !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Save error = %v, want ErrNotFound", err)
	}
	if got := dirNames(t, filepath.Join(home, "vms")); got != nil {
		t.Errorf("vms contains %q, want nothing", got)
	}
}

func TestSaveInvalidSpecKeepsTheOldFile(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	name := mustName(t, "work")
	if err := s.Create(name, vm.DefaultSpec()); err != nil {
		t.Fatal(err)
	}
	bad := vm.DefaultSpec()
	bad.Disk = vm.GiB
	if err := s.Save(name, bad); !errors.Is(err, vm.ErrInvalidSpec) {
		t.Fatalf("Save error = %v, want ErrInvalidSpec", err)
	}
	got, err := s.Load(name)
	if err != nil || got != vm.DefaultSpec() {
		t.Errorf("Load = %+v, %v; want the old spec %+v", got, err, vm.DefaultSpec())
	}
	if got := dirNames(t, filepath.Join(home, "vms", "work")); !slices.Equal(got, []string{"vm.yaml"}) {
		t.Errorf("vms/work contains %q, want only vm.yaml", got)
	}
}

func TestSaveFailingRenameLeavesNoTemporaryFile(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	// A non-empty directory in place of vm.yaml makes the final rename fail
	// on every operating system, after the temporary file has been written.
	writeFile(t, filepath.Join(home, "vms", "work", "vm.yaml", "keep"), "old")

	if err := s.Save(mustName(t, "work"), vm.DefaultSpec()); err == nil {
		t.Fatal("Save succeeded, want error")
	}
	if got := dirNames(t, filepath.Join(home, "vms", "work")); !slices.Equal(got, []string{"vm.yaml"}) {
		t.Errorf("vms/work contains %q, want only vm.yaml", got)
	}
	if got := dirNames(t, filepath.Join(home, "vms", "work", "vm.yaml")); !slices.Equal(got, []string{"keep"}) {
		t.Errorf("vms/work/vm.yaml contains %q, want it unchanged", got)
	}
}

func TestListReturnsSortedNames(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	for _, n := range []string{"web", "alpha", "dev-2"} {
		if err := s.Create(mustName(t, n), vm.DefaultSpec()); err != nil {
			t.Fatal(err)
		}
	}
	names, problems, err := s.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var got []string
	for _, n := range names {
		got = append(got, n.String())
	}
	if want := []string{"alpha", "dev-2", "web"}; !slices.Equal(got, want) {
		t.Errorf("List names = %q, want %q", got, want)
	}
	if len(problems) != 0 {
		t.Errorf("List problems = %v, want none", problems)
	}
}

func TestListReportsInvalidEntries(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	if err := s.Create(mustName(t, "good"), vm.DefaultSpec()); err != nil {
		t.Fatal(err)
	}
	vms := filepath.Join(home, "vms")
	writeFile(t, filepath.Join(vms, "Bad_Name", "vm.yaml"), "version: 1\n") // invalid name
	writeFile(t, filepath.Join(vms, "con", "vm.yaml"), "version: 1\n")      // reserved name
	writeFile(t, filepath.Join(vms, "orphan", "notes"), "")                 // no vm.yaml
	writeFile(t, filepath.Join(vms, "plain"), "")                           // file, not directory
	writeFile(t, filepath.Join(vms, ".git", "HEAD"), "")                    // hidden: ignored
	writeFile(t, filepath.Join(vms, ".tmp-vm.yaml-123"), "")                // temporary: ignored

	names, problems, err := s.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(names) != 1 || names[0].String() != "good" {
		t.Errorf("List names = %v, want [good]", names)
	}
	reported := []string{"Bad_Name", "con", "orphan", "plain"}
	if len(problems) != len(reported) {
		t.Fatalf("List problems = %v, want one for each of %q", problems, reported)
	}
	for i, entry := range reported {
		if !strings.Contains(problems[i].Error(), entry) {
			t.Errorf("problem %d = %q, want it to name %q", i, problems[i], entry)
		}
	}
}

func TestListReportsDataWithoutConfiguration(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	if err := s.Create(mustName(t, "good"), vm.DefaultSpec()); err != nil {
		t.Fatal(err)
	}
	// Left over from an interrupted Delete, or a configuration removed by hand.
	writeFile(t, filepath.Join(home, "data", "ghost", "disk.qcow2"), "disk")
	writeFile(t, filepath.Join(home, "data", ".hidden"), "") // hidden: ignored

	names, problems, err := s.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(names) != 1 || names[0].String() != "good" {
		t.Errorf("List names = %v, want [good]", names)
	}
	want := filepath.Join(home, "data", "ghost")
	if len(problems) != 1 || !strings.Contains(problems[0].Error(), want) {
		t.Errorf("List problems = %v, want one naming %s", problems, want)
	}
}

func TestCreateOverOrphanedDataExplainsIt(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	writeFile(t, filepath.Join(home, "data", "ghost", "disk.qcow2"), "disk")
	err := s.Create(mustName(t, "ghost"), vm.DefaultSpec())
	if !errors.Is(err, store.ErrExists) {
		t.Fatalf("Create error = %v, want ErrExists", err)
	}
	if !strings.Contains(err.Error(), "without a configuration") {
		t.Errorf("Create error = %q, want it to say the data has no configuration", err)
	}
}

func TestListWithoutDataDirectoryIsEmpty(t *testing.T) {
	t.Parallel()
	s, err := store.Open(filepath.Join(t.TempDir(), "missing"))
	if err != nil {
		t.Fatal(err)
	}
	names, problems, err := s.List()
	if err != nil || names != nil || problems != nil {
		t.Errorf("List = %v, %v, %v; want nothing", names, problems, err)
	}
}

func TestDeleteRemovesConfigurationAndData(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	for _, n := range []string{"work", "other"} {
		if err := s.Create(mustName(t, n), vm.DefaultSpec()); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(home, "data", "work", "logs", "agent.log"), "log")

	if err := s.Delete(mustName(t, "work")); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	for _, dir := range []string{"vms", "data"} {
		if got := dirNames(t, filepath.Join(home, dir)); !slices.Equal(got, []string{"other"}) {
			t.Errorf("%s contains %q, want only other", dir, got)
		}
	}
}

func TestDeleteZeroNameKeepsAllVMs(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	if err := s.Create(mustName(t, "work"), vm.DefaultSpec()); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(vm.Name{}); !errors.Is(err, vm.ErrInvalidName) {
		t.Errorf("Delete(zero name) error = %v, want ErrInvalidName", err)
	}
	for _, dir := range []string{"vms", "data"} {
		if got := dirNames(t, filepath.Join(home, dir)); !slices.Equal(got, []string{"work"}) {
			t.Errorf("%s contains %q, want only work", dir, got)
		}
	}
}

func TestDeleteMissingVMIsNotFound(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	if err := s.Delete(mustName(t, "work")); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Delete error = %v, want ErrNotFound", err)
	}
}

func TestDeleteRemovesPartialVM(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	// Left over from an interrupted Delete: data without configuration.
	writeFile(t, filepath.Join(home, "data", "work", "disk.qcow2"), "disk")
	if err := s.Delete(mustName(t, "work")); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got := dirNames(t, filepath.Join(home, "data")); got != nil {
		t.Errorf("data contains %q, want nothing", got)
	}
}

func TestCreateWritesConfigAndDataDirectory(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	if err := s.Create(mustName(t, "work"), vm.DefaultSpec()); err != nil {
		t.Fatalf("Create: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(home, "vms", "work", "vm.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	// The example of architecture §4.8.2, which matches vm.DefaultSpec.
	want := "version: 1\ncpus: 2\nmemory: 4GiB\ndisk: 20GiB\n"
	if string(got) != want {
		t.Errorf("vm.yaml = %q, want %q", got, want)
	}
	if !isDir(t, filepath.Join(home, "data", "work")) {
		t.Error("data/work is not a directory")
	}
	if got := dirNames(t, filepath.Join(home, "vms", "work")); !slices.Equal(got, []string{"vm.yaml"}) {
		t.Errorf("vms/work contains %q, want only vm.yaml", got)
	}
}
