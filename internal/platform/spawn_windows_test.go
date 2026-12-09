package platform_test

import (
	"bufio"
	"strconv"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/CagoDev/cago/internal/platform"
)

// newTerminalJob creates a Job Object like the ones terminals put their
// processes in: everything in it is killed when it is closed. The returned
// function closes it.
func newTerminalJob(t *testing.T, allowBreakaway bool) (windows.Handle, func()) {
	t.Helper()
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Fatalf("CreateJobObject: %v", err)
	}
	closed := false
	closeJob := func() {
		if !closed {
			closed = true
			windows.CloseHandle(job)
		}
	}
	t.Cleanup(closeJob)

	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if allowBreakaway {
		info.BasicLimitInformation.LimitFlags |= windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK
	}
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	if err != nil {
		t.Fatalf("SetInformationJobObject: %v", err)
	}
	return job, closeJob
}

// spawnFromJob runs a helper inside job and lets it start a grandchild with
// SpawnDetached. It returns a handle to the grandchild, which is terminated
// when the test ends.
func spawnFromJob(t *testing.T, job windows.Handle) (*helper, windows.Handle) {
	t.Helper()
	h := startHelper(t, "spawn")
	var assignErr error
	err := h.cmd.Process.WithHandle(func(ph uintptr) {
		assignErr = windows.AssignProcessToJobObject(job, windows.Handle(ph))
	})
	if err != nil || assignErr != nil {
		t.Fatalf("assign helper to job: %v, %v", err, assignErr)
	}

	// The helper waits for this byte, so that it spawns only once it is in
	// the job.
	if _, err := h.stdin.Write([]byte{'\n'}); err != nil {
		t.Fatalf("signal helper: %v", err)
	}
	return h, openGrandchild(t, h)
}

// openGrandchild reads the pid of a grandchild from the helper's standard
// output and opens it. The grandchild is terminated when the test ends.
func openGrandchild(t *testing.T, h *helper) windows.Handle {
	t.Helper()
	line, err := bufio.NewReader(h.stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("read grandchild pid: %v", err)
	}
	pid, err := strconv.ParseUint(line[:len(line)-1], 10, 32)
	if err != nil {
		t.Fatalf("helper reported %q, want a pid: %v", line, err)
	}

	// The grandchild cannot exit before this point: it waits for its
	// standard input, the helper's, to be closed.
	gc, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		t.Fatalf("OpenProcess(%d): %v", pid, err)
	}
	t.Cleanup(func() {
		windows.TerminateProcess(gc, 1)
		windows.WaitForSingleObject(gc, windows.INFINITE)
		windows.CloseHandle(gc)
	})
	return gc
}

func inJob(t *testing.T, process, job windows.Handle) bool {
	t.Helper()
	// golang.org/x/sys/windows does not wrap IsProcessInJob.
	isProcessInJob := windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")
	var in int32 // BOOL
	if r, _, err := isProcessInJob.Call(uintptr(process), uintptr(job), uintptr(unsafe.Pointer(&in))); r == 0 {
		t.Fatalf("IsProcessInJob: %v", err)
	}
	return in != 0
}

func TestSpawnDetachedStaysInJobThatForbidsBreakaway(t *testing.T) {
	t.Parallel()

	job, closeJob := newTerminalJob(t, false)
	_, gc := spawnFromJob(t, job)

	if !inJob(t, gc, job) {
		t.Fatal("grandchild is not in the job")
	}
	closeJob()
	if ev, err := windows.WaitForSingleObject(gc, 5000); ev != windows.WAIT_OBJECT_0 {
		t.Errorf("grandchild still running after the job was closed (wait = %#x, %v)", ev, err)
	}
}

// TestSpawnDetachedBreaksAwayFromBreakawayJob checks the jobs of the agent
// and of its host hooks: closing one ends the processes in it, but a
// process started from it with SpawnDetached, such as the agent of another
// virtual machine, keeps running.
func TestSpawnDetachedBreaksAwayFromBreakawayJob(t *testing.T) {
	t.Parallel()
	ctx := testContext(t)

	job, err := platform.NewBreakawayJob()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { job.Close() })
	h := startHelper(t, "spawn")
	if err := job.Assign(h.cmd.Process); err != nil {
		t.Fatal(err)
	}
	if _, err := h.stdin.Write([]byte{'\n'}); err != nil {
		t.Fatalf("signal helper: %v", err)
	}
	gc := openGrandchild(t, h)

	if err := job.Close(); err != nil {
		t.Fatal(err)
	}
	h.waitExited(t, ctx)
	if ev, err := windows.WaitForSingleObject(gc, 0); ev != uint32(windows.WAIT_TIMEOUT) {
		t.Errorf("grandchild did not survive the job (wait = %#x, %v)", ev, err)
	}
}

func TestSpawnDetachedBreaksAwayFromJob(t *testing.T) {
	t.Parallel()
	ctx := testContext(t)

	// This holds even when the test process itself runs in a job that
	// forbids breaking away: the grandchild then leaves only the inner job.
	job, closeJob := newTerminalJob(t, true)
	h, gc := spawnFromJob(t, job)

	if inJob(t, gc, job) {
		t.Fatal("grandchild is in the job")
	}
	closeJob()
	h.waitExited(t, ctx)
	if ev, err := windows.WaitForSingleObject(gc, 0); ev != uint32(windows.WAIT_TIMEOUT) {
		t.Errorf("grandchild did not survive the job (wait = %#x, %v)", ev, err)
	}
}
