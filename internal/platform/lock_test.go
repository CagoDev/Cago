package platform_test

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/CagoDev/cago/internal/platform"
)

func tryLock(t *testing.T, path string) func() error {
	t.Helper()
	unlock, err := platform.TryLock(path)
	if err != nil {
		t.Fatalf("TryLock(%q): %v", path, err)
	}
	t.Cleanup(func() { unlock() })
	return unlock
}

func TestTryLockFailsWhileLocked(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "vm.lock")
	tryLock(t, path)

	unlock, err := platform.TryLock(path)
	if !errors.Is(err, platform.ErrLocked) {
		if err == nil {
			unlock()
		}
		t.Fatalf("second TryLock = %v, want ErrLocked", err)
	}
}

func TestTryLockAfterUnlock(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "vm.lock")
	unlock := tryLock(t, path)
	if err := unlock(); err != nil {
		t.Fatalf("unlock: %v", err)
	}
	if err := unlock(); err != nil {
		t.Errorf("second unlock = %v, want nil", err)
	}

	tryLock(t, path)
}

func TestTryLockDoesNotCreateDirectories(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "missing", "vm.lock")
	unlock, err := platform.TryLock(path)
	if err == nil {
		unlock()
		t.Fatal("TryLock in a missing directory succeeded, want error")
	}
	if errors.Is(err, platform.ErrLocked) {
		t.Errorf("TryLock in a missing directory = %v, want an error other than ErrLocked", err)
	}
}
