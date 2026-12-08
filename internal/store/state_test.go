package store_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
)

func TestSaveStateRoundTrip(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	name := mustName(t, "work")
	if err := s.Create(name, vm.DefaultSpec()); err != nil {
		t.Fatal(err)
	}
	want := store.State{State: vm.Running, PID: 4242}
	if err := s.SaveState(name, want); err != nil {
		t.Fatalf("SaveState: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(home, "data", "work", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Without a failure, version 1 holds everything: an earlier version of
	// Cago can still read the file.
	wantRaw := `{"version":1,"state":"running","pid":4242}` + "\n"
	if string(raw) != wantRaw {
		t.Errorf("state.json = %q, want %q", raw, wantRaw)
	}
	if got := dirNames(t, filepath.Join(home, "data", "work")); !slices.Equal(got, []string{"state.json"}) {
		t.Errorf("data/work contains %q, want only state.json", got)
	}

	got, err := s.LoadState(name)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if got != want {
		t.Errorf("LoadState = %+v, want %+v", got, want)
	}
}

func TestSaveStateMissingVMIsNotFound(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	err := s.SaveState(mustName(t, "work"), store.State{State: vm.Starting, PID: 1})
	if !errors.Is(err, store.ErrNotFound) {
		t.Errorf("SaveState error = %v, want ErrNotFound", err)
	}
	if got := dirNames(t, home); got != nil {
		t.Errorf("data directory contains %q, want nothing", got)
	}
}

func TestSaveStateWithErrorRoundTrip(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	name := mustName(t, "work")
	if err := s.Create(name, vm.DefaultSpec()); err != nil {
		t.Fatal(err)
	}
	want := store.State{State: vm.Stopped, PID: 0, Err: errors.New(`cloud-init failed: "runcmd"`)}
	if err := s.SaveState(name, want); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(home, "data", "work", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	wantRaw := `{"version":2,"state":"stopped","pid":0,"error":"cloud-init failed: \"runcmd\"","failure":{"text":"cloud-init failed: \"runcmd\""}}` + "\n"
	if string(raw) != wantRaw {
		t.Errorf("state.json = %q, want %q", raw, wantRaw)
	}
	got, err := s.LoadState(name)
	if err != nil || got.State != want.State || got.PID != want.PID || got.Err == nil || got.Err.Error() != want.Err.Error() {
		t.Errorf("LoadState = %+v, %v; want %+v", got, err, want)
	}
}

func TestSaveStateWithAnEmptyError(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	name := mustName(t, "work")
	if err := s.Create(name, vm.DefaultSpec()); err != nil {
		t.Fatal(err)
	}
	// An error without text describes no failure.
	if err := s.SaveState(name, store.State{State: vm.Stopped, Err: errors.New("")}); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(home, "data", "work", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"version":1,"state":"stopped","pid":0}` + "\n"; string(raw) != want {
		t.Errorf("state.json = %q, want %q", raw, want)
	}
	writeFile(t, filepath.Join(home, "data", "work", "state.json"), `{"version":2,"state":"stopped","pid":0,"failure":{}}`)
	if got, err := s.LoadState(name); err != nil || got.Err != nil {
		t.Errorf("LoadState with an empty failure = %+v, %v; want no error", got, err)
	}
}

func TestSaveStateKeepsATranslatableError(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	name := mustName(t, "work")
	if err := s.Create(name, vm.DefaultSpec()); err != nil {
		t.Fatal(err)
	}
	failure := fmt.Errorf("boot: %w", vm.ErrUnsupportedPath)
	if err := s.SaveState(name, store.State{State: vm.Stopped, Err: failure}); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	got, err := s.LoadState(name)
	if err != nil || got.Err == nil {
		t.Fatalf("LoadState = %+v, %v; want an error", got, err)
	}
	if s, want := l10n.New().Error(got.Err), "boot: unsupported host path"; s != want {
		t.Errorf("Localizer.Error = %q, want %q", s, want)
	}
	// The message survives: the loaded error encodes like the saved one.
	enc, want := l10n.Encode(got.Err), l10n.Encode(failure)
	if enc.Cause == nil || want.Cause == nil || enc.Cause.ID == "" || enc.Cause.ID != want.Cause.ID {
		t.Errorf("loaded error encodes as %+v, want %+v", enc, want)
	}
}

func TestLoadStateVersion1(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		content string
		want    store.State
		wantErr string
	}{
		{"running", `{"version":1,"state":"running","pid":4242}`, store.State{State: vm.Running, PID: 4242}, ""},
		{"failed", `{"version":1,"state":"stopped","pid":0,"error":"boot timed out"}`, store.State{State: vm.Stopped}, "boot timed out"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, home := newStore(t)
			name := mustName(t, "work")
			if err := s.Create(name, vm.DefaultSpec()); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(home, "data", "work", "state.json"), tt.content)
			got, err := s.LoadState(name)
			if err != nil {
				t.Fatalf("LoadState: %v", err)
			}
			gotErr := ""
			if got.Err != nil {
				gotErr = l10n.New().Error(got.Err)
			}
			if got.State != tt.want.State || got.PID != tt.want.PID || gotErr != tt.wantErr {
				t.Errorf("LoadState = %+v (error %q), want %+v (error %q)", got, gotErr, tt.want, tt.wantErr)
			}
		})
	}
}

func TestLoadStateMissingVMIsNotFound(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	if _, err := s.LoadState(mustName(t, "work")); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("LoadState error = %v, want ErrNotFound", err)
	}
}

func TestLoadStateRejectsInvalidFiles(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		content string
		target  error // nil: any error
	}{
		{"unknown field", `{"version":2,"state":"running","pid":1,"port":22}`, nil},
		{"unknown field in version 1", `{"version":1,"state":"running","pid":1,"port":22}`, nil},
		{"failure in version 1", `{"version":1,"state":"stopped","pid":0,"error":"x","failure":{"text":"x"}}`, nil},
		{"missing version", `{"state":"running","pid":1}`, nil},
		{"version 0", `{"version":0,"state":"running","pid":1}`, nil},
		{"newer version", `{"version":3,"state":"running","pid":1}`, store.ErrUnsupportedVersion},
		{"error not a string", `{"version":2,"state":"stopped","pid":0,"error":42}`, nil},
		{"error not a string in version 1", `{"version":1,"state":"stopped","pid":0,"error":42}`, nil},
		{"failure not an object", `{"version":2,"state":"stopped","pid":0,"failure":"x"}`, nil},
		{"misspelt error", `{"version":2,"state":"stopped","pid":0,"err":"x"}`, nil},
		{"unknown state", `{"version":2,"state":"paused","pid":1}`, nil},
		{"truncated", `{"version":1,"state":"runn`, nil},
		{"empty file", "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, home := newStore(t)
			name := mustName(t, "work")
			if err := s.Create(name, vm.DefaultSpec()); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(home, "data", "work", "state.json"), tt.content)
			_, err := s.LoadState(name)
			if err == nil {
				t.Fatalf("LoadState(%q) succeeded, want error", tt.content)
			}
			if tt.target != nil && !errors.Is(err, tt.target) {
				t.Errorf("LoadState(%q) error = %v, want %v", tt.content, err, tt.target)
			}
		})
	}
}

// concurrentIterations bounds the concurrent read/replace tests.
const concurrentIterations = 50

func TestConcurrentSaveStateAndLoadState(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	name := mustName(t, "work")
	if err := s.Create(name, vm.DefaultSpec()); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveState(name, store.State{State: vm.Running, PID: 1}); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	readErrs := make(chan error, 1)
	go func() {
		defer close(readErrs)
		for {
			select {
			case <-done:
				return
			default:
			}
			got, err := s.LoadState(name)
			if err != nil {
				readErrs <- err
				return
			}
			// Every write stores Running with a PID in 1..concurrentIterations;
			// anything else is a torn read.
			if got.State != vm.Running || got.PID < 1 || got.PID > concurrentIterations {
				readErrs <- fmt.Errorf("torn read: %+v", got)
				return
			}
		}
	}()
	for i := 1; i <= concurrentIterations; i++ {
		if err := s.SaveState(name, store.State{State: vm.Running, PID: i}); err != nil {
			t.Errorf("SaveState #%d: %v", i, err)
			break
		}
	}
	close(done)
	if err := <-readErrs; err != nil {
		t.Errorf("LoadState: %v", err)
	}
}

// openState creates the virtual machine work with a saved state and opens
// state.json the way a program outside Cago would (os.Open). On Windows,
// such a handle keeps the file from being replaced while it is open. The file
// stays open until the test ends.
func openState(t *testing.T) (s *store.Store, dataDir string) {
	t.Helper()
	s, home := newStore(t)
	name := mustName(t, "work")
	if err := s.Create(name, vm.DefaultSpec()); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveState(name, store.State{State: vm.Running, PID: 1}); err != nil {
		t.Fatal(err)
	}
	dataDir = filepath.Join(home, "data", "work")
	f, err := os.Open(filepath.Join(dataDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return s, dataDir
}

func TestSaveStateBlockedByAReaderKeepsTheOldFile(t *testing.T) {
	t.Parallel()
	s, dataDir := openState(t)
	// The file stays open for the whole call. Windows refuses to replace it
	// and SaveState gives up after its retries; elsewhere it succeeds.
	err := s.SaveState(mustName(t, "work"), store.State{State: vm.Stopping, PID: 2})
	want := store.State{State: vm.Stopping, PID: 2}
	if err != nil {
		t.Logf("SaveState with the file held open: %v", err)
		want = store.State{State: vm.Running, PID: 1}
	}
	got, loadErr := s.LoadState(mustName(t, "work"))
	if loadErr != nil || got != want {
		t.Errorf("after SaveState error %v: LoadState = %+v, %v; want %+v", err, got, loadErr, want)
	}
	if got := dirNames(t, dataDir); !slices.Equal(got, []string{"state.json"}) {
		t.Errorf("data/work contains %q, want only state.json", got)
	}
}

func TestLoadStateMissingFileIsStopped(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	name := mustName(t, "work")
	if err := s.Create(name, vm.DefaultSpec()); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadState(name)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if want := (store.State{State: vm.Stopped, PID: 0}); got != want {
		t.Errorf("LoadState = %+v, want %+v", got, want)
	}
}
