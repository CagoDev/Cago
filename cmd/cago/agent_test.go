package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/platform"
	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
)

// newVM returns a store in a temporary directory holding the virtual
// machine work with the default spec.
func newVM(t *testing.T) (*store.Store, vm.Name, vm.Spec) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	name, err := vm.ParseName("work")
	if err != nil {
		t.Fatal(err)
	}
	spec := vm.DefaultSpec()
	if err := st.Create(name, spec); err != nil {
		t.Fatal(err)
	}
	return st, name, spec
}

func TestPrepareMachineNamesAMissingQEMU(t *testing.T) {
	st, name, spec := newVM(t)
	dir := bundledQEMUDir(st.RuntimeDir())
	err := prepareMachine(context.Background(), dir, st.VMPaths(name).Disk, spec.Disk)
	if err == nil || !strings.Contains(err.Error(), dir) {
		t.Errorf("prepareMachine = %v, want an error naming %s", err, dir)
	}
}

func TestAgentConfigPreparesTheBundledQEMU(t *testing.T) {
	st, name, spec := newVM(t)
	p := st.VMPaths(name)
	if err := os.MkdirAll(st.SSHDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(st.SSHDir(), "id_ed25519"), []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.KnownHosts, []byte("host"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := agentConfig(st, name, spec)
	if err != nil {
		t.Fatal(err)
	}
	if string(cfg.PrivateKey) != "private" || string(cfg.HostKey) != "host" || cfg.Name != name || cfg.Store != st || cfg.Machine == nil {
		t.Errorf("agentConfig = %+v, want the keys, name, store and machine set", cfg)
	}
	// The hooks receive the specification (hooks.md §7).
	if cfg.Spec != spec {
		t.Errorf("agentConfig Spec = %+v, want %+v", cfg.Spec, spec)
	}
	// The QEMU is missing, so Prepare fails before it runs any program.
	dir := bundledQEMUDir(st.RuntimeDir())
	if err := cfg.Prepare(context.Background()); err == nil || !strings.Contains(err.Error(), dir) {
		t.Errorf("Prepare = %v, want an error naming %s", err, dir)
	}
}

func TestAgentConfigReportsAMissingKey(t *testing.T) {
	st, name, spec := newVM(t)
	_, err := agentConfig(st, name, spec)
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("agentConfig without keys = %v, want an error wrapping os.ErrNotExist", err)
	}
	// The error is recorded as the failure of the virtual machine: it is
	// translatable.
	checkKeyError(t, err, "main.userKey", "user SSH key: ")

	if err := os.MkdirAll(st.SSHDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(st.SSHDir(), userKeyFile), []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = agentConfig(st, name, spec)
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("agentConfig without a host key = %v, want an error wrapping os.ErrNotExist", err)
	}
	checkKeyError(t, err, "main.hostKey", "recorded SSH host key: ")
}

// checkKeyError checks that err has the message id and reads prefix,
// followed by the English text of its cause, also when localized.
func checkKeyError(t *testing.T, err error, id, prefix string) {
	t.Helper()
	if err == nil {
		t.Fatal("got no error")
	}
	if enc := l10n.Encode(err); enc == nil || enc.ID != id {
		t.Errorf("error encodes as %+v, want the message %s", enc, id)
	}
	if got := l10n.New().Error(err); !strings.HasPrefix(got, prefix) || got != err.Error() {
		t.Errorf("Localizer.Error = %q, want %q followed by the cause, as Error() = %q", got, prefix, err.Error())
	}
}

func TestRecordFailureRecordsTheErrorAsStopped(t *testing.T) {
	st, name, _ := newVM(t)
	failure := errors.New("no job object")
	if err := recordFailure(st, name, failure); !errors.Is(err, failure) {
		t.Fatalf("recordFailure = %v, want it to return %v", err, failure)
	}
	state, err := st.LoadState(name)
	if err != nil {
		t.Fatal(err)
	}
	if state.State != vm.Stopped || state.Err == nil || state.Err.Error() != failure.Error() {
		t.Errorf("recorded state = %+v, want stopped with %q", state, failure)
	}
}

func TestRecordFailureLeavesTheStateAloneWhileTheVMIsLocked(t *testing.T) {
	st, name, _ := newVM(t)
	if err := os.MkdirAll(st.RunDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	unlock, err := platform.TryLock(st.VMPaths(name).Lock)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	failure := errors.New("no job object")
	if err := recordFailure(st, name, failure); !errors.Is(err, failure) {
		t.Fatalf("recordFailure = %v, want it to return %v", err, failure)
	}
	if _, err := os.Stat(st.VMPaths(name).State); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("state file: %v, want it not written", err)
	}
}

func TestMachineConfigLogsIntoTheLogDirectory(t *testing.T) {
	st, name, spec := newVM(t)
	p := st.VMPaths(name)
	cfg := machineConfig(`C:\qemu`, p, spec)
	if cfg.Dir != `C:\qemu` || cfg.Spec != spec || cfg.Disk != p.Disk || cfg.Seed != p.CIData {
		t.Errorf("machineConfig = %+v, want the QEMU directory, spec, disk and seed passed on", cfg)
	}
	for _, log := range []string{cfg.SerialLog, cfg.ErrorLog} {
		if filepath.Dir(log) != p.Logs {
			t.Errorf("log %s is not in %s", log, p.Logs)
		}
	}
	if cfg.SerialLog == cfg.ErrorLog {
		t.Errorf("serial and error logs are both %s", cfg.SerialLog)
	}
	if cfg.MonotonicNanos == nil {
		t.Error("no monotonic clock")
	}
}

func TestGrowDisk(t *testing.T) {
	for _, tc := range []struct {
		name          string
		current, want vm.Size
		resized       bool
		shrink        bool
	}{
		{"equal", 20 * vm.GiB, 20 * vm.GiB, false, false},
		{"larger", 20 * vm.GiB, 30 * vm.GiB, true, false},
		{"smaller", 30 * vm.GiB, 20 * vm.GiB, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var resizedTo vm.Size
			err := growDisk(context.Background(), tc.want,
				func(context.Context) (vm.Size, error) { return tc.current, nil },
				func(_ context.Context, size vm.Size) error { resizedTo = size; return nil })
			if tc.shrink {
				if err == nil || !strings.Contains(err.Error(), "the disk cannot shrink") {
					t.Errorf("growDisk = %v, want a \"cannot shrink\" error", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if got := resizedTo != 0; got != tc.resized {
				t.Errorf("resized = %v (to %v), want %v", got, resizedTo, tc.resized)
			}
			if tc.resized && resizedTo != tc.want {
				t.Errorf("resized to %v, want %v", resizedTo, tc.want)
			}
		})
	}
}

func TestGrowDiskReportsAnUnreadableSize(t *testing.T) {
	unreadable := errors.New("unreadable")
	err := growDisk(context.Background(), 20*vm.GiB,
		func(context.Context) (vm.Size, error) { return 0, unreadable },
		func(context.Context, vm.Size) error { t.Error("resized"); return nil })
	if !errors.Is(err, unreadable) {
		t.Errorf("growDisk = %v, want it to wrap %v", err, unreadable)
	}
}
