package agenttest_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CagoDev/cago/internal/agent/agenttest"
	"github.com/CagoDev/cago/internal/guestssh"
	"github.com/CagoDev/cago/internal/mount"
	"github.com/CagoDev/cago/internal/vm"
	"golang.org/x/crypto/ssh"
)

// These tests mount host directories with the real internal/mount, so that
// a change of the commands it sends to the guest fails them unless the
// stand-in follows.

// mountEnv is a stand-in with an SSH connection for mounts and a guestssh
// client for commands.
type mountEnv struct {
	m     *agenttest.Machine
	ssh   *ssh.Client
	shell *guestssh.Client
}

func newMountEnv(t *testing.T) mountEnv {
	t.Helper()
	k := newKeys(t)
	m := startMachine(t, k.config())
	return mountEnv{m: m, ssh: connect(t, m, k), shell: guestsshClient(t, m, k)}
}

// startMount mounts hostDir at guestDir with mount.Start; the mount ends
// when the returned function is called or the test ends.
func (e mountEnv) startMount(t *testing.T, hostDir, guestDir string) (*mount.Mount, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	mnt, err := mount.Start(ctx, e.ssh, hostDir, guestDir)
	if err != nil {
		t.Fatalf("mount.Start(%s): %v", guestDir, err)
	}
	return mnt, cancel
}

func writeHostFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newMountEnv(t)
		hostDir := t.TempDir()
		writeHostFile(t, hostDir, "from-host.txt", "host")

		const dir = "/mnt/c/it's here"
		mnt, unmount := e.startMount(t, hostDir, dir)
		if got := e.m.Mounts(); !slices.Equal(got, []string{dir}) {
			t.Errorf("Mounts() = %q, want [%q]", got, dir)
		}
		for _, tc := range []struct {
			dir, command, stdin string
			want                result
		}{
			{dir, "cat from-host.txt", "", result{stdout: "host"}},
			{dir, "pwd", "", result{stdout: dir + "\n"}},
			{dir, "tee from-guest.txt", "guest", result{stdout: "guest"}},
			{dir + "/missing", "pwd", "", result{stderr: "cd: " + dir + "/missing: No such file or directory\n", status: 125}},
			{"", "mountpoint -q -- " + vm.ShellQuote([]string{dir}), "", result{}},
		} {
			if got := guestsshExec(t, e.shell, tc.dir, tc.command, tc.stdin); !got.matches(tc.want) {
				t.Errorf("%s in %q:\n got %+v\nwant %+v", tc.command, tc.dir, got, tc.want)
			}
		}
		if got, err := os.ReadFile(filepath.Join(hostDir, "from-guest.txt")); err != nil || string(got) != "guest" {
			t.Errorf("host file written by the guest = %q, %v; want %q", got, err, "guest")
		}

		unmount()
		<-mnt.Done()
		synctest.Wait()
		if got := e.m.Mounts(); len(got) != 0 {
			t.Errorf("Mounts() after the mount ended = %q, want none", got)
		}
		// The mount point is an ordinary, empty directory again.
		if r := guestsshExec(t, e.shell, dir, "cat from-host.txt", ""); r.status != 1 {
			t.Errorf("cat in the unmounted directory: %+v, want status 1", r)
		}
	})
}

func TestMountAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newMountEnv(t)
		const dir = "/mnt/c/x"
		first, unmount := e.startMount(t, t.TempDir(), dir)
		unmount()
		<-first.Done()

		// The directory can be mounted again after a mount has ended.
		second, _ := e.startMount(t, t.TempDir(), dir)

		// Mounting on a directory that is still mounted replaces the old
		// mount, which mount.Start does for a stale mount.
		third := t.TempDir()
		writeHostFile(t, third, "id", "third")
		e.startMount(t, third, dir)
		<-second.Done()
		if err := second.Err(); err != nil {
			t.Errorf("replaced mount ended with %v, want nil (sshfs exited successfully)", err)
		}
		synctest.Wait()
		if got := e.m.Mounts(); !slices.Equal(got, []string{dir}) {
			t.Errorf("Mounts() = %q, want [%q]", got, dir)
		}
		if r := guestsshExec(t, e.shell, dir, "cat id", ""); r.stdout != "third" {
			t.Errorf("cat id = %+v, want the third mount's file", r)
		}
	})
}

func TestUnmountWithFusermount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newMountEnv(t)
		const dir = "/mnt/c/x"
		mnt, _ := e.startMount(t, t.TempDir(), dir)
		if r := run(t, e.ssh, "fusermount3 -uz -- /mnt/c/x", ""); !r.matches(result{}) {
			t.Errorf("fusermount3 on the mount point: %+v, want success", r)
		}
		<-mnt.Done()
		if err := mnt.Err(); err != nil {
			t.Errorf("mount ended with %v after fusermount3, want nil", err)
		}
		if got := e.m.Mounts(); len(got) != 0 {
			t.Errorf("Mounts() = %q after the unmount, want none", got)
		}
		want := result{stderr: "fusermount3: entry for /mnt/c/x not found in /etc/mtab\n", status: 1}
		if r := run(t, e.ssh, "fusermount3 -uz -- /mnt/c/x", ""); !r.matches(want) {
			t.Errorf("fusermount3 without a mount: %+v, want %+v", r, want)
		}
	})
}

func TestMountsDoNotNest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newMountEnv(t)
		e.startMount(t, t.TempDir(), "/mnt/c/x")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if mnt, err := mount.Start(ctx, e.ssh, t.TempDir(), "/mnt/c/x/inner"); err == nil {
			cancel()
			<-mnt.Done()
			t.Error("mount.Start inside a mount succeeded")
		}
		if got := e.m.Mounts(); !slices.Equal(got, []string{"/mnt/c/x"}) {
			t.Errorf("Mounts() = %q, want [/mnt/c/x]", got)
		}
	})
}

func TestMountEndsWithTheMachine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newMountEnv(t)
		mnt, _ := e.startMount(t, t.TempDir(), "/mnt/c/x")
		e.m.Crash(errors.New("power cut"))
		<-mnt.Done()
		if mnt.Err() == nil {
			t.Error("mount ended without error when the machine crashed")
		}
	})
}

// The commands below are deliberately wrong; the stand-in must reject them
// rather than accept anything that resembles a mount.
func TestSSHFSFailures(t *testing.T) {
	t.Parallel()
	c := guest(t)
	for _, tc := range []struct {
		name, command, stderr string
	}{
		{"no mount point", "exec sshfs -o slave -o idmap=user :/ '/mnt/c/y'",
			"fuse: bad mount point `/mnt/c/y': No such file or directory\n"},
		{"mount point of root", "sudo mkdir -p -- '/mnt/c/y' && exec sshfs -o slave :/ '/mnt/c/y'",
			"fuse: bad mount point `/mnt/c/y': Permission denied\n"},
		{"not passive", "exec sshfs -o idmap=user :/ '/mnt/c/y'", "sshfs: the stand-in supports only -o slave\n"},
		{"unknown option", "exec sshfs -o slave -o allow_other :/ '/mnt/c/y'", "fuse: unknown option(s): `-o allow_other'\n"},
		{"other remote path", "exec sshfs -o slave :/x '/mnt/c/y'", "sshfs: the stand-in serves only the remote path :/, not :/x\n"},
		{"no remote path", "exec sshfs -o slave '/mnt/c/y'", "sshfs: the stand-in needs exactly a remote path and a mount point\n"},
		{"bad fusermount3", "fusermount3 -u /mnt/c/y", "fusermount3: the stand-in supports only: fusermount3 -uz -- DIR\n"},
	} {
		if got, want := run(t, c, tc.command, ""), (result{stderr: tc.stderr, status: 1}); !got.matches(want) {
			t.Errorf("%s:\n got %+v\nwant %+v", tc.name, got, want)
		}
	}
}

func TestTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := guest(t)
		s, err := c.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		stdin, err := s.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		defer stdin.Close()
		start := time.Now()
		// cat blocks on the open standard input until timeout stops it.
		err = s.Run("timeout 5 cat")
		var exitErr *ssh.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitStatus() != 124 {
			t.Errorf("timeout 5 cat = %v, want status 124", err)
		}
		if d := time.Since(start); d != 5*time.Second {
			t.Errorf("timeout took %v, want 5s", d)
		}
		if r := run(t, c, "timeout 5 true", ""); !r.matches(result{}) {
			t.Errorf("timeout 5 true = %+v, want success", r)
		}
	})
}

func TestSudo(t *testing.T) {
	t.Parallel()
	c := guest(t)
	for _, tc := range []struct {
		command, stdin string
		want           result
	}{
		{`sudo mkdir -p -- '/mnt/c/a b' && sudo chown "$(id -u):$(id -g)" -- '/mnt/c/a b' && cd '/mnt/c/a b' && tee f && cat f`,
			"x", result{stdout: "xx"}},
		{"sudo mkdir -p -- /mnt/c", "", result{}},
		{"tee /tmp/file", "", result{}},
		{"sudo mkdir -p -- /tmp/file", "", result{stderr: "mkdir: cannot create directory '/tmp/file': File exists\n", status: 1}},
		{"sudo mkdir -p -- /tmp/file/sub", "", result{stderr: "mkdir: cannot create directory '/tmp/file/sub': Not a directory\n", status: 1}},
		{`sudo chown "$(id -u):$(id -g)" -- /mnt/none`, "", result{stderr: "chown: cannot access '/mnt/none': No such file or directory\n", status: 1}},
		{"sudo chown root -- /tmp", "", result{stderr: "chown: the stand-in can give files only to cago, not root\n", status: 1}},
		{"sudo rm -rf /", "", result{stderr: "sudo: the stand-in does not support: rm -rf /\n", status: 1}},
		{"tee /mnt/c/f", "x", result{stdout: "x", stderr: "tee: /mnt/c/f: Permission denied\n", status: 1}},
	} {
		if got := run(t, c, tc.command, tc.stdin); !got.matches(tc.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", tc.command, got, tc.want)
		}
	}
}

func TestCloudInit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const command = "cloud-init status --wait"
		for _, tc := range []struct {
			name string
			cfg  func(*agenttest.Config)
			want result
		}{
			{"done", func(*agenttest.Config) {}, result{stdout: "\nstatus: done\n"}},
			// cloud-init 23.4 and later: recoverable errors give status 2,
			// and the status line still says done.
			{"degraded", func(c *agenttest.Config) { c.CloudInitResult = agenttest.CloudInitDegraded }, result{stdout: "\nstatus: done\n", status: 2}},
			{"error", func(c *agenttest.Config) { c.CloudInitResult = agenttest.CloudInitError }, result{stdout: "\nstatus: error\n", status: 1}},
			{"CloudInitFails", func(c *agenttest.Config) { c.CloudInitFails = true }, result{stdout: "\nstatus: error\n", status: 1}},
		} {
			k := newKeys(t)
			cfg := k.config()
			tc.cfg(&cfg)
			if got := run(t, connect(t, startMachine(t, cfg), k), command, ""); !got.matches(tc.want) {
				t.Errorf("%s:\n got %+v\nwant %+v", tc.name, got, tc.want)
			}
		}
		if got := run(t, guest(t), "cloud-init status", ""); got.status == 0 {
			t.Errorf("cloud-init status without --wait: %+v, want a failure (unsupported)", got)
		}
	})
}

func TestFirstBoot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newKeys(t)
		cfg := k.config()
		cfg.BootDelay = 10 * time.Second
		cfg.CloudInitDelay = 3 * time.Second
		m := startMachine(t, cfg)
		<-time.After(cfg.BootDelay)
		e := mountEnv{m: m, ssh: connect(t, m, k), shell: guestsshClient(t, m, k)}

		// cloud-init installs sshfs during the first boot.
		ctx := context.Background()
		if mnt, err := mount.Start(ctx, e.ssh, t.TempDir(), "/mnt/c/x"); !errors.Is(err, mount.ErrSSHFSMissing) {
			if err == nil {
				mnt.Done()
			}
			t.Errorf("mount.Start during the first boot = %v, want ErrSSHFSMissing", err)
		}

		// status --wait prints a dot every 0.25 s until the boot is done.
		start := time.Now()
		r := run(t, e.ssh, "cloud-init status --wait", "")
		if d := time.Since(start); d != 3*time.Second {
			t.Errorf("cloud-init status --wait took %v, want 3s", d)
		}
		if want := strings.Repeat(".", 12) + "\nstatus: done\n"; r.stdout != want || r.status != 0 {
			t.Errorf("cloud-init status --wait = %+v, want stdout %q, status 0", r, want)
		}
		e.startMount(t, t.TempDir(), "/mnt/c/x")
	})
}
