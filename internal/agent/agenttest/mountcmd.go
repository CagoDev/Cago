package agenttest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/sftp"
)

// The commands below are those internal/mount runs to mount a host
// directory with reverse sshfs, and to wait for the mount point:
//
//	fusermount3 -uz -- DIR 2>/dev/null; sudo mkdir -p -- DIR &&
//	sudo chown "$(id -u):$(id -g)" -- DIR &&
//	exec sshfs -o slave -o idmap=user -o dcache_timeout=1 :/ DIR
//
//	timeout 10 sh -c 'until mountpoint -q -- "$1"; do sleep 0.1; done' sh DIR

// mountWaitScript is the script of the command that waits for a mount
// point; the stand-in recognises it instead of interpreting it.
const mountWaitScript = `until mountpoint -q -- "$1"; do sleep 0.1; done`

// Mounts returns the guest directories on which sshfs is mounted, sorted.
func (m *Machine) Mounts() []string { return m.fs.mounted() }

// Files returns the sorted absolute paths of the regular files directly in
// the guest directory dir (an absolute path; it is cleaned), not those in
// its subdirectories, or nil if there are none, dir does not exist, is not
// a directory or is not absolute. It lists the guest's own files only, not
// those of a host directory mounted on or below dir.
//
// Files is safe for concurrent use and works in every state of the machine:
// a reboot empties /tmp, as on the real guest, so files there are gone once
// the guest has rebooted, while files elsewhere remain. After the machine
// has exited, by Stop, a power-off or Crash, Files lists what the guest held
// when it exited, so that a test can check what a run left behind (a real
// guest would lose /tmp at its next boot).
func (m *Machine) Files(dir string) []string {
	if !path.IsAbs(dir) {
		return nil
	}
	return m.fs.files(path.Clean(dir))
}

// fusermount3 runs fusermount3 -uz -- DIR, a lazy unmount.
func (p *process) fusermount3(args []string) int {
	if len(args) != 3 || args[0] != "-uz" || args[1] != "--" {
		fmt.Fprintln(p.stderr, "fusermount3: the stand-in supports only: fusermount3 -uz -- DIR")
		return 1
	}
	dir := p.abs(args[2])
	if !p.m.fs.unmount(dir, nil) {
		fmt.Fprintf(p.stderr, "fusermount3: entry for %s not found in /etc/mtab\n", dir)
		return 1
	}
	return 0
}

// sudo runs, as root, one of: mkdir -p -- DIR, chown OWNER -- DIR (OWNER
// being the login user, such as "$(id -u):$(id -g)") poweroff or reboot.
func (p *process) sudo(args []string) int {
	switch {
	case len(args) == 4 && args[0] == "mkdir" && args[1] == "-p" && args[2] == "--":
		if err := p.m.fs.mkdirAll(p.abs(args[3])); err != nil {
			fmt.Fprintf(p.stderr, "mkdir: cannot create directory '%s': %v\n", args[3], err)
			return 1
		}
		return 0
	case len(args) == 4 && args[0] == "chown" && args[2] == "--":
		switch args[1] {
		case `$(id -u):$(id -g)`, "1000:1000", User + ":" + User:
		default:
			fmt.Fprintf(p.stderr, "chown: the stand-in can give files only to %s, not %s\n", User, args[1])
			return 1
		}
		if err := p.m.fs.chown(p.abs(args[3]), User); err != nil {
			fmt.Fprintf(p.stderr, "chown: cannot access '%s': %v\n", args[3], err)
			return 1
		}
		return 0
	case len(args) == 1 && args[0] == "poweroff":
		p.m.shutdown(false) // a clean shutdown: Wait returns nil
		return 0
	case len(args) == 1 && args[0] == "reboot":
		p.m.shutdown(true)
		return 0
	case len(args) == 0:
		fmt.Fprintln(p.stderr, "usage: sudo command")
		return 1
	}
	fmt.Fprintf(p.stderr, "sudo: the stand-in does not support: %s\n", strings.Join(args, " "))
	return 1
}

// sshfs runs sshfs in slave (passive) mode: sshfs -o OPTIONS :/ DIR. Its
// standard input and output carry the SFTP connection, over which it acts
// as the client; DIR is a mount point backed by that client until the
// connection ends, fusermount3 unmounts it or sshfs is killed.
func (p *process) sshfs(args []string) int {
	var positional []string
	slave := false
	for i := 0; i < len(args); i++ {
		if args[i] != "-o" {
			positional = append(positional, args[i])
			continue
		}
		if i+1 == len(args) {
			fmt.Fprintln(p.stderr, "sshfs: missing argument after -o")
			return 1
		}
		i++
		for _, opt := range strings.Split(args[i], ",") {
			switch {
			case opt == "slave" || opt == "passive":
				slave = true
			case opt == "idmap=user":
			case strings.HasPrefix(opt, "dcache_timeout="):
				if _, err := strconv.Atoi(strings.TrimPrefix(opt, "dcache_timeout=")); err != nil {
					fmt.Fprintf(p.stderr, "sshfs: bad option value: %s\n", opt)
					return 1
				}
			default:
				fmt.Fprintf(p.stderr, "fuse: unknown option(s): `-o %s'\n", opt)
				return 1
			}
		}
	}
	switch {
	case !slave:
		fmt.Fprintln(p.stderr, "sshfs: the stand-in supports only -o slave")
		return 1
	case len(positional) != 2:
		fmt.Fprintln(p.stderr, "sshfs: the stand-in needs exactly a remote path and a mount point")
		return 1
	case positional[0] != ":/":
		fmt.Fprintf(p.stderr, "sshfs: the stand-in serves only the remote path :/, not %s\n", positional[0])
		return 1
	}
	dir := p.abs(positional[1])
	if err := p.m.fs.checkMountPoint(dir); err != nil {
		fmt.Fprintf(p.stderr, "fuse: bad mount point `%s': %v\n", dir, err)
		return 1
	}

	// The client's reads end with ctx, so that Close does not wait for
	// the server.
	ctx, cancel := context.WithCancel(p.ctx)
	defer cancel()
	client, err := sftp.NewClientPipe(p.stdin.reader(ctx), closeWriter{p.stdout})
	if err != nil {
		fmt.Fprintf(p.stderr, "read: %v\n", err)
		return 1
	}
	ended := make(chan struct{})
	go func() {
		client.Wait()
		close(ended)
	}()
	defer func() {
		cancel()
		client.Close()
		<-ended
	}()
	if _, err := client.Stat("/"); err != nil {
		fmt.Fprintf(p.stderr, "sshfs: remote root: %v\n", err)
		return 1
	}
	mp, err := p.m.fs.mount(dir, client)
	if err != nil {
		fmt.Fprintf(p.stderr, "fuse: bad mount point `%s': %v\n", dir, err)
		return 1
	}
	select {
	case <-mp.unmounted:
		return 0
	case <-ended:
		p.m.fs.unmount(dir, mp)
		fmt.Fprintln(p.stderr, "remote host has disconnected")
		return 1
	case <-p.ctx.Done():
		p.m.fs.unmount(dir, mp)
		return 1
	}
}

// closeWriter is the standard output of sshfs: closing it ends the
// output, as sshfs exiting does, and keeps the session open so that the
// exit status can still be sent.
type closeWriter struct{ w io.Writer }

func (c closeWriter) Write(b []byte) (int, error) { return c.w.Write(b) }

func (c closeWriter) Close() error {
	if cw, ok := c.w.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

// mountpoint runs mountpoint [-q] [--] DIR.
func (p *process) mountpoint(args []string) int {
	quiet := false
	if len(args) > 0 && args[0] == "-q" {
		quiet, args = true, args[1:]
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) != 1 {
		fmt.Fprintln(p.stderr, "mountpoint: the stand-in supports only: mountpoint [-q] [--] DIR")
		return 1
	}
	if p.m.fs.isMounted(p.abs(args[0])) {
		if !quiet {
			fmt.Fprintf(p.stdout, "%s is a mountpoint\n", args[0])
		}
		return 0
	}
	if !quiet {
		fmt.Fprintf(p.stdout, "%s is not a mountpoint\n", args[0])
	}
	return 32
}

// waitMountPoint runs the mount wait script for dir: it returns once dir is
// a mount point, or with the status of a shell killed by SIGTERM when the
// command is stopped first.
func (p *process) waitMountPoint(dir string) int {
	if p.m.fs.waitMounted(p.ctx, p.abs(dir)) {
		return 0
	}
	return 128 + 15
}

// timeout runs timeout DURATION COMMAND [ARG...]: COMMAND is stopped after
// DURATION seconds and timeout then exits with status 124.
func (p *process) timeout(args []string) int {
	if len(args) < 2 {
		fmt.Fprintln(p.stderr, "timeout: missing operand")
		return 125
	}
	secs, err := strconv.ParseFloat(strings.TrimSuffix(args[0], "s"), 64)
	if err != nil || secs < 0 {
		fmt.Fprintf(p.stderr, "timeout: invalid time interval '%s'\n", args[0])
		return 125
	}
	parent := p.ctx
	ctx, cancel := context.WithTimeout(parent, time.Duration(secs*float64(time.Second)))
	defer cancel()
	p.ctx = ctx
	code, _ := p.exec(args[1:])
	p.ctx = parent
	if errors.Is(ctx.Err(), context.DeadlineExceeded) && parent.Err() == nil {
		return 124
	}
	return code
}
