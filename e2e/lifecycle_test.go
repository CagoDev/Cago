//go:build e2e && windows

package e2e

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/platform"
	"github.com/CagoDev/cago/internal/qemu"
	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
)

// Timeouts of cago.exe commands.
const (
	// firstBootTimeout bounds a command that starts a new virtual machine:
	// the first boot installs sshfs from the network.
	firstBootTimeout = 10 * time.Minute
	// bootTimeout bounds a command that starts a provisioned virtual
	// machine.
	bootTimeout = 5 * time.Minute
	// commandTimeout bounds a command in a running virtual machine.
	commandTimeout = 2 * time.Minute
)

// diskGrowth is how much TestLifecycle grows the disk.
const diskGrowth = 4 * vm.GiB

// TestLifecycle drives one virtual machine through its life with the real
// cago.exe and its agent process: created with app.Service (in-process),
// started by the first `cago -d <name> -- <command>`, used by further
// commands, stopped, grown, started again, stopped and deleted.
func TestLifecycle(t *testing.T) {
	e := setup(t)
	name := mustName(t, "life")
	spec := smallSpec()
	e.create(t, name, spec)
	t.Cleanup(func() { logTails(t, e.logFiles(name)...) })

	work := filepath.Join(e.run, harnessDir, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	work, err := platform.CanonicalPath(work)
	if err != nil {
		t.Fatal(err)
	}
	guestDir, err := vm.GuestPath(work)
	if err != nil {
		t.Fatal(err)
	}
	const fromHost = "written on the host\n"
	if err := os.WriteFile(filepath.Join(work, "host.txt"), []byte(fromHost), 0o644); err != nil {
		t.Fatal(err)
	}
	inVM := func(t *testing.T, stdin string, timeout time.Duration, argv ...string) result {
		t.Helper()
		return e.cago(t, work, stdin, timeout, append([]string{"-d", name.String(), "--"}, argv...)...)
	}
	// Hooks at every point that runs on a start or a stop (hooks.md): the
	// guest hooks append to files in the guest's home, which lives on the
	// disk and so survives the restart; the host hooks append their point
	// and variables to a file in the data directory.
	writeHooks(t, e.store.VMPaths(name).Hooks, lifecycleHooks)
	hostRecord := filepath.Join(e.store.VMPaths(name).DataDir, hostHookRecord)

	// The first command starts the virtual machine and runs in the guest
	// path of the current directory, which is mounted.
	if r := inVM(t, "", firstBootTimeout, "pwd"); r.code != 0 || r.stdout != guestDir+"\n" {
		t.Fatalf("pwd: exit %d, stdout %q; want exit 0 and %q", r.code, r.stdout, guestDir+"\n")
	}
	first := runningState(t, e.store, name)

	t.Run("WriteFromGuest", func(t *testing.T) {
		if r := inVM(t, "", commandTimeout, "sh", "-c", "echo hi > f.txt"); r.code != 0 {
			t.Fatalf("exit %d, want 0", r.code)
		}
		data, err := os.ReadFile(filepath.Join(work, "f.txt"))
		if err != nil || string(data) != "hi\n" {
			t.Errorf("f.txt on the host: %q, %v; want %q", data, err, "hi\n")
		}
	})
	t.Run("ReadFromHost", func(t *testing.T) {
		if r := inVM(t, "", commandTimeout, "cat", "host.txt"); r.code != 0 || r.stdout != fromHost {
			t.Errorf("exit %d, stdout %q; want exit 0 and %q", r.code, r.stdout, fromHost)
		}
	})
	t.Run("Stdin", func(t *testing.T) {
		if r := inVM(t, "abc", commandTimeout, "cat"); r.code != 0 || r.stdout != "abc" {
			t.Errorf("exit %d, stdout %q; want exit 0 and %q", r.code, r.stdout, "abc")
		}
	})
	t.Run("SeparateStderr", func(t *testing.T) {
		r := inVM(t, "", commandTimeout, "sh", "-c", "echo out; echo err >&2")
		if r.code != 0 || r.stdout != "out\n" || !strings.Contains(r.stderr, "err\n") || strings.Contains(r.stderr, "out") {
			t.Errorf("exit %d, stdout %q, stderr %q; want exit 0, out on stdout, err on stderr", r.code, r.stdout, r.stderr)
		}
	})
	t.Run("ArgumentsPassedLiterally", func(t *testing.T) {
		args := []string{"a b", "$HOME", `"q"`, "it's", "*"}
		want := strings.Join(args, "\n") + "\n"
		if r := inVM(t, "", commandTimeout, append([]string{"printf", `%s\n`}, args...)...); r.code != 0 || r.stdout != want {
			t.Errorf("exit %d, stdout %q; want exit 0 and %q", r.code, r.stdout, want)
		}
	})
	t.Run("ExitCode", func(t *testing.T) {
		if r := inVM(t, "", commandTimeout, "sh", "-c", "exit 3"); r.code != 3 {
			t.Errorf("exit %d, want 3", r.code)
		}
	})
	t.Run("CommandNotFound", func(t *testing.T) {
		if r := inVM(t, "", commandTimeout, "no-such-command-e2e"); r.code != 127 {
			t.Errorf("exit %d, want 127", r.code)
		}
	})
	t.Run("ReusesTheRunningVM", func(t *testing.T) {
		if got := runningState(t, e.store, name); got.PID != first.PID {
			t.Errorf("agent PID %d after the commands, want %d from the first command", got.PID, first.PID)
		}
	})
	t.Run("HooksOfTheFirstBoot", func(t *testing.T) {
		if r := inVM(t, "", commandTimeout, "cat", "/home/cago/first-boot-runs", "/home/cago/boot-runs"); r.code != 0 || r.stdout != "first-boot 1\nboot 1\n" {
			t.Errorf("guest hook records: exit %d, stdout %q; want exit 0 and %q", r.code, r.stdout, "first-boot 1\nboot 1\n")
		}
		checkHostRecord(t, hostRecord, "pre-start 1")
	})

	stop(t, e, name, first.PID)
	t.Run("PostStopHook", func(t *testing.T) {
		checkHostRecord(t, hostRecord, "pre-start 1", "post-stop 1 requested")
	})

	// The new disk size is applied by the agent at the next start; the
	// guest grows its root file system at boot. A root file system larger
	// than the old disk proves both.
	grown := spec
	grown.Disk += diskGrowth
	updateCtx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	if running, err := e.svc.Update(updateCtx, name, grown); err != nil || running {
		t.Fatalf("Update = %v, %v; want a stopped virtual machine updated", running, err)
	}
	r := inVM(t, "", bootTimeout, "df", "-B1", "--output=size", "/")
	if r.code != 0 {
		t.Fatalf("df: exit %d", r.code)
	}
	if size := lastNumber(t, r.stdout); size <= uint64(spec.Disk) {
		t.Errorf("root file system of %d bytes after growing the disk to %v, want more than the old disk (%v)", size, grown.Disk, spec.Disk)
	}
	second := runningState(t, e.store, name)
	if second.PID == first.PID {
		t.Errorf("agent PID %d after a restart, the same as before the stop", second.PID)
	}
	t.Run("FirstBootHookRanOnlyOnce", func(t *testing.T) {
		want := "first-boot 1\nboot 1\nboot 0\n"
		if r := inVM(t, "", commandTimeout, "cat", "/home/cago/first-boot-runs", "/home/cago/boot-runs"); r.code != 0 || r.stdout != want {
			t.Errorf("guest hook records after the restart: exit %d, stdout %q; want exit 0 and %q", r.code, r.stdout, want)
		}
	})
	stop(t, e, name, second.PID)
	t.Run("PreStartHookStopsTheStart", func(t *testing.T) {
		writeHooks(t, e.store.VMPaths(name).Hooks, blockingHooks)
		r := inVM(t, "", bootTimeout, "true")
		if r.code != 125 || !strings.Contains(r.stderr, "hook check (pre-start) blocked the start: blocked by the e2e test") {
			t.Errorf("exit %d, stderr %q; want exit 125 and the reason of the hook", r.code, r.stderr)
		}
		// The start ends without QEMU; the agent exits on its own.
		if left := e.waitForNoLeftovers(); len(left) > 0 {
			t.Errorf("processes left after the blocked start: %v", left)
		}
	})
	sizeCtx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	if size, err := qemu.DiskSize(sizeCtx, e.qemuDir, e.store.VMPaths(name).Disk); err != nil || size != grown.Disk {
		t.Errorf("disk size %v, %v; want %v", size, err, grown.Disk)
	}

	// Deleting leaves nothing of the virtual machine. With -e2e.keep the
	// stopped virtual machine and its logs are kept instead.
	if *keep {
		t.Logf("-e2e.keep: not deleting %s; its files are in %s", name, e.store.VMPaths(name).DataDir)
		return
	}
	deleteCtx, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	if err := e.svc.Delete(deleteCtx, name); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	p := e.store.VMPaths(name)
	for _, dir := range []string{p.ConfigDir, p.DataDir} {
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Errorf("%s after Delete: %v, want it gone", dir, err)
		}
	}
	infos, _, err := e.svc.List(deleteCtx)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(infos, func(i app.Info) bool { return i.Name == name }) {
		t.Errorf("List after Delete still has %s", name)
	}
	if left := e.waitForNoLeftovers(); len(left) > 0 {
		t.Errorf("processes left after Delete: %v", left)
	}
}

// runningState returns the recorded state of the virtual machine called
// name and checks that it is running, served by a live agent.
func runningState(t *testing.T, st *store.Store, name vm.Name) store.State {
	t.Helper()
	state, err := st.LoadState(name)
	if err != nil {
		t.Fatal(err)
	}
	if state.State != vm.Running || state.PID <= 0 || !processRunning(uint32(state.PID)) {
		t.Fatalf("state %+v, want running with a live agent", state)
	}
	return state
}

// stop stops the virtual machine called name, run by the agent agentPID,
// with app.Service.Stop and checks that it is recorded stopped and that the
// agent and its QEMU have exited.
func stop(t *testing.T, e *environment, name vm.Name, agentPID int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	if err := e.svc.Stop(ctx, name); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if !poll(settleTimeout, func() bool { return !processRunning(uint32(agentPID)) }) {
		t.Errorf("agent %d still running %v after Stop", agentPID, settleTimeout)
	}
	if state, err := e.store.LoadState(name); err != nil || state.State != vm.Stopped {
		t.Errorf("state after Stop: %+v, %v; want stopped", state, err)
	}
	// Nothing else runs in the job between the tests' steps.
	if left := e.waitForNoLeftovers(); len(left) > 0 {
		t.Errorf("processes left after Stop: %v", left)
	}
}

// lastNumber parses the last field of out as a decimal number.
func lastNumber(t *testing.T, out string) uint64 {
	t.Helper()
	fields := strings.Fields(out)
	if len(fields) == 0 {
		t.Fatalf("no number in %q", out)
	}
	n, err := strconv.ParseUint(fields[len(fields)-1], 10, 64)
	if err != nil {
		t.Fatalf("output %q: %v", out, err)
	}
	return n
}
