package platform_test

import (
	"bufio"
	"errors"
	"path/filepath"
	"testing"

	"github.com/CagoDev/cago/internal/platform"
)

func TestTryLockAcrossProcesses(t *testing.T) {
	t.Parallel()
	ctx := testContext(t)

	path := filepath.Join(t.TempDir(), "vm.lock")
	h := startHelper(t, "lock", path)
	line, err := bufio.NewReader(h.stdout).ReadString('\n')
	if err != nil || line != "locked\n" {
		t.Fatalf("helper reported %q, %v; want \"locked\"", line, err)
	}

	unlock, err := platform.TryLock(path)
	if !errors.Is(err, platform.ErrLocked) {
		if err == nil {
			unlock()
		}
		t.Fatalf("TryLock while the helper holds the lock = %v, want ErrLocked", err)
	}

	// The helper never unlocks: exiting must release the lock.
	if err := h.cmd.Process.Kill(); err != nil {
		t.Fatalf("kill helper: %v", err)
	}
	h.waitExited(t, ctx)
	tryLock(t, path)
}
