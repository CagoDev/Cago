package systemtest

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/CagoDev/cago/internal/agent/agenttest"
)

func TestExecPrintsTheMountedDirectory(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.create("work")
		r := w.cago("-d", "work", "--", "pwd")
		if r.code != 0 {
			t.Fatalf("cago -d work -- pwd: %v; want exit code 0", r)
		}
		if want := guestPath(t, w.hostDir) + "\n"; r.stdout != want {
			t.Errorf("stdout = %q, want %q", r.stdout, want)
		}
		if r.stderr == "" {
			t.Error("stderr is empty, want the progress of the start")
		}
		checkProgressOnly(t, r.stderr, "work")
	})
}

func TestExecWritesAFileIntoTheHostDirectory(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.create("work")
		r := w.cagoWithInput("hello", "-d", "work", "--", "tee", "out.txt")
		if r.code != 0 {
			t.Fatalf("cago -d work -- tee out.txt: %v; want exit code 0", r)
		}
		if r.stdout != "hello" {
			t.Errorf("stdout = %q, want the input echoed by tee", r.stdout)
		}
		got, err := os.ReadFile(filepath.Join(w.hostDir, "out.txt"))
		if err != nil {
			t.Fatalf("file written in the guest: %v", err)
		}
		if string(got) != "hello" {
			t.Errorf("out.txt on the host = %q, want %q", got, "hello")
		}
	})
}

func TestExecExitsWithTheExitCodeOfTheCommand(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.create("work")
		r := w.cago("-d", "work", "--", "sh", "-c", "exit 3")
		if r.code != 3 {
			t.Errorf("cago -d work -- sh -c 'exit 3': %v; want exit code 3", r)
		}
		checkProgressOnly(t, r.stderr, "work")
	})
}

func TestExecInAnUnknownVMFails(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.create("work")
		r := w.cago("-d", "ghost", "--", "pwd")
		if r.code != 125 {
			t.Errorf("cago -d ghost -- pwd: %v; want exit code 125", r)
		}
		if r.stdout != "" {
			t.Errorf("stdout = %q, want nothing", r.stdout)
		}
		if !strings.Contains(r.stderr, "ghost") {
			t.Errorf("stderr = %q, want a message naming the VM ghost", r.stderr)
		}
		if got := len(w.agents.launched(name(t, "ghost"))); got != 0 {
			t.Errorf("agents launched for ghost = %d, want 0", got)
		}
	})
}

func TestExecInANetworkDirectoryFails(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		n := w.create("work")
		const unc = `\\server\share\project`
		w.getwd = func() (string, error) { return unc, nil }
		r := w.cago("-d", "work", "--", "pwd")
		if r.code != 125 {
			t.Errorf("cago -d work -- pwd in %s: %v; want exit code 125", unc, r)
		}
		if r.stdout != "" {
			t.Errorf("stdout = %q, want nothing: the command must not run elsewhere", r.stdout)
		}
		if !strings.Contains(r.stderr, unc) {
			t.Errorf("stderr = %q, want a message naming %s", r.stderr, unc)
		}
		for _, a := range w.agents.launched(n) {
			if m := a.machine.Mounts(); len(m) != 0 {
				t.Errorf("mounts = %q, want none", m)
			}
		}
	})
}

func TestASecondCommandReusesTheVMAndTheMount(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		n := w.create("work")
		want := guestPath(t, w.hostDir) + "\n"
		for i := range 2 {
			r := w.cago("-d", "work", "--", "pwd")
			if r.code != 0 || r.stdout != want {
				t.Fatalf("run %d of cago -d work -- pwd: %v; want exit code 0 and %q", i+1, r, want)
			}
			if i == 1 && r.stderr != "" {
				t.Errorf("second run: stderr = %q, want nothing (the VM is running)", r.stderr)
			}
		}
		runs := w.agents.launched(n)
		if len(runs) != 1 {
			t.Fatalf("agents launched = %d, want 1", len(runs))
		}
		if m := runs[0].machine.Mounts(); len(m) != 1 || m[0] != strings.TrimSuffix(want, "\n") {
			t.Errorf("mounts = %q, want one sshfs mount on %s", m, strings.TrimSuffix(want, "\n"))
		}
	})
}

func TestExecStartsAStoppedVMAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		n := w.create("work")
		want := guestPath(t, w.hostDir) + "\n"
		if r := w.cago("-d", "work", "--", "pwd"); r.code != 0 || r.stdout != want {
			t.Fatalf("first cago -d work -- pwd: %v; want exit code 0 and %q", r, want)
		}
		if err := w.svc.Stop(context.Background(), n); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		first := w.agents.launched(n)[0]
		if err := <-first.result; err != nil {
			t.Errorf("first agent: Run = %v, want nil (stopped cleanly)", err)
		}
		r := w.cago("-d", "work", "--", "pwd")
		if r.code != 0 || r.stdout != want {
			t.Fatalf("cago -d work -- pwd after Stop: %v; want exit code 0 and %q", r, want)
		}
		if r.stderr == "" {
			t.Error("stderr is empty, want the progress of the new start")
		}
		checkProgressOnly(t, r.stderr, "work")
		runs := w.agents.launched(n)
		if len(runs) != 2 {
			t.Fatalf("agents launched = %d, want 2", len(runs))
		}
		if m := runs[1].machine.Mounts(); len(m) != 1 {
			t.Errorf("mounts of the new boot = %q, want one", m)
		}
	})
}

func TestDeleteStopsARunningVMAndRemovesEverything(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		n := w.create("work")
		if r := w.cago("-d", "work", "--", "pwd"); r.code != 0 {
			t.Fatalf("cago -d work -- pwd: %v; want exit code 0", r)
		}
		if err := w.svc.Delete(context.Background(), n); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		for _, dir := range []string{"data", "vms"} {
			entries, err := os.ReadDir(filepath.Join(w.home, dir))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("read %s/: %v", dir, err)
			}
			for _, e := range entries {
				t.Errorf("%s/%s is left after Delete", dir, e.Name())
			}
		}
		// Every goroutine that is not blocked for good has run; an agent
		// still running would not have delivered its result.
		synctest.Wait()
		for i, a := range w.agents.launched(n) {
			select {
			case err := <-a.result:
				if err != nil {
					t.Errorf("agent %d: Run = %v, want nil (stopped cleanly)", i+1, err)
				}
			default:
				t.Errorf("agent %d is still running after Delete", i+1)
			}
		}
		if r := w.cago("-d", "work", "--", "pwd"); r.code != 125 {
			t.Errorf("cago -d work -- pwd after Delete: %v; want exit code 125", r)
		}
	})
}

func TestCagoWithoutArgumentsOffATerminalPrintsTheUsage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		r := w.cago()
		if r.code != 2 {
			t.Errorf("cago: %v; want exit code 2", r)
		}
		if !strings.Contains(r.stderr, "Usage:") || r.stdout != "" {
			t.Errorf("cago: %v; want the usage on stderr only", r)
		}
		if got := w.tuiRuns.Load(); got != 0 {
			t.Errorf("TUI ran %d times, want 0", got)
		}
		r = w.cago("--help")
		if r.code != 0 {
			t.Errorf("cago --help: %v; want exit code 0", r)
		}
		if !strings.Contains(r.stdout, "Usage:") || r.stderr != "" {
			t.Errorf("cago --help: %v; want the usage on stdout only", r)
		}
	})
}

func TestExecReportsWhyTheBootFailed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		n := w.create("work")
		w.agents.setMachine(func(c *agenttest.Config) { c.CloudInitResult = agenttest.CloudInitError })
		r := w.cago("-d", "work", "--", "pwd")
		if r.code != 125 {
			t.Errorf("cago -d work -- pwd: %v; want exit code 125", r)
		}
		if r.stdout != "" {
			t.Errorf("stdout = %q, want nothing", r.stdout)
		}
		st, err := w.store.LoadState(n)
		if err != nil {
			t.Fatalf("LoadState: %v", err)
		}
		if st.Err == nil {
			t.Fatal("no failure recorded in the state of the VM")
		}
		if !strings.Contains(r.stderr, st.Err.Error()) || !strings.Contains(r.stderr, "cloud-init") {
			t.Errorf("stderr = %q, want the recorded reason %q", r.stderr, st.Err)
		}
	})
}
