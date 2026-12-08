package platform_test

import (
	"errors"
	"os"
	"sync"
	"testing"

	"github.com/CagoDev/cago/internal/platform"
	"golang.org/x/sys/windows"
)

func TestClosingJobKillsAssignedProcess(t *testing.T) {
	t.Parallel()
	ctx := testContext(t)

	job, err := platform.NewJob()
	if err != nil {
		t.Fatalf("NewJob: %v", err)
	}
	h := startHelper(t, "block")
	if err := job.Assign(h.cmd.Process); err != nil {
		job.Close()
		t.Fatalf("Assign: %v", err)
	}

	if err := job.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// The helper only exits on its own once standard input is closed, which
	// happens after this check.
	h.waitExited(t, ctx)
}

func TestJobCloseIsIdempotent(t *testing.T) {
	t.Parallel()

	job, err := platform.NewJob()
	if err != nil {
		t.Fatalf("NewJob: %v", err)
	}
	if err := job.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := job.Close(); err != nil {
		t.Errorf("second Close = %v, want nil", err)
	}
}

func TestJobCloseOnNilJob(t *testing.T) {
	t.Parallel()

	var job *platform.Job
	if err := job.Close(); err != nil {
		t.Errorf("Close on nil Job = %v, want nil", err)
	}
}

func TestJobConcurrentClose(t *testing.T) {
	t.Parallel()

	job, err := platform.NewJob()
	if err != nil {
		t.Fatalf("NewJob: %v", err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := job.Close(); err != nil {
				t.Errorf("Close: %v", err)
			}
		})
	}
	wg.Wait()
}

func TestJobAssignAfterClose(t *testing.T) {
	t.Parallel()

	job, err := platform.NewJob()
	if err != nil {
		t.Fatalf("NewJob: %v", err)
	}
	job.Close()
	h := startHelper(t, "block")
	if err := job.Assign(h.cmd.Process); !errors.Is(err, os.ErrClosed) {
		t.Errorf("Assign after Close = %v, want os.ErrClosed", err)
	}
}

func TestAssignCurrentProcessCoversLaterChildren(t *testing.T) {
	t.Parallel()
	ctx := testContext(t)

	// The helper puts itself into a new job, then starts a grandchild the
	// ordinary way. Only the helper holds the job handle.
	h := startHelper(t, "self-job")
	gc := openGrandchild(t, h)

	// Killing the helper closes the job, which must take the grandchild
	// with it; otherwise the grandchild runs until the test closes its
	// standard input.
	if err := h.cmd.Process.Kill(); err != nil {
		t.Fatalf("kill helper: %v", err)
	}
	h.waitExited(t, ctx)
	if ev, err := windows.WaitForSingleObject(gc, 5000); ev != windows.WAIT_OBJECT_0 {
		t.Errorf("grandchild still running after the helper's job was closed (wait = %#x, %v)", ev, err)
	}
}
