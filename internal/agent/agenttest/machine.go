// Package agenttest provides the virtual machine stand-in used by the fast
// tests of Cago, and the contract that both the stand-in and the real
// machine (qemu.Machine) must satisfy.
//
// The stand-in, [Machine], implements agent.Machine without running a
// virtual machine: DialGuest connects to an SSH server that runs in process
// (golang.org/x/crypto/ssh) over an in-memory connection, so clients do
// exactly what they do with a real guest. Behind SSH, a small emulation of
// the guest runs the commands Cago sends; see [Machine] for what is
// supported.
//
// [RunMachineContract] checks the behaviour that Cago relies on. It runs
// against the stand-in in this package's tests and against qemu.Machine in
// the end-to-end tests, so that the stand-in cannot drift from the real
// machine unnoticed.
package agenttest

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// Config describes a stand-in machine.
type Config struct {
	// HostKey is the guest's SSH host key. The SSH server presents this key
	// and no other.
	HostKey ed25519.PrivateKey
	// AuthorizedKey is the public key that may log in as user cago, the
	// only user.
	AuthorizedKey ssh.PublicKey
	// StartError, when not nil, makes Start fail with it.
	StartError error
	// BootDelay is how long after Start, or a reboot, the guest's SSH
	// server becomes reachable; see DialGuest for what dials do before.
	BootDelay time.Duration
	// ShutdownDelay is how long a shutdown takes, by Stop, sudo poweroff or
	// sudo reboot, from SIGTERM to the guest's programs until the machine
	// exits or reboots.
	ShutdownDelay time.Duration
	// CloudInitDelay is how long cloud-init runs on the first boot after
	// SSH has become reachable. Until it is done, `cloud-init status --wait`
	// waits and sshfs, which it installs, is not found.
	CloudInitDelay time.Duration
	// CloudInitResult is how the first boot's cloud-init ends.
	CloudInitResult CloudInitResult
	// CloudInitFails makes cloud-init end with CloudInitError; it is kept
	// for compatibility.
	CloudInitFails bool
	// Hostname is the guest's host name, shown in the prompt. Empty means
	// "guest".
	Hostname string
}

// CloudInitResult is how cloud-init ends, as `cloud-init status --wait`
// reports it (cloud-init 23.4 and later).
type CloudInitResult int

const (
	// CloudInitDone: "status: done", exit status 0.
	CloudInitDone CloudInitResult = iota
	// CloudInitDegraded: done with recoverable errors. The status line
	// still says "status: done" (the extended status is "degraded done"),
	// exit status 2.
	CloudInitDegraded
	// CloudInitError: "status: error", exit status 1.
	CloudInitError
)

// User is the only user of the guest.
const User = "cago"

// homeDir is User's home directory, where sessions start.
const homeDir = "/home/cago"

// sshPort is the port the guest's SSH server listens on.
const sshPort = 22

// machine states.
const (
	notStarted = iota
	running
	stopping // shutting down, for good or to reboot
	exited
)

// Machine is the virtual machine stand-in. It implements agent.Machine and
// is safe for concurrent use. It models the guest behaviour Cago depends on;
// RunMachineContract holds the real machine to the same behaviour.
//
// # Lifecycle
//
// Start returns at once. The guest then boots for Config.BootDelay (see
// DialGuest) and, on the first boot, cloud-init runs for a further
// Config.CloudInitDelay. Stop, and sudo poweroff in the guest, shut the
// guest down cleanly: the SSH server stops accepting connections, the
// guest's programs get SIGTERM, and after Config.ShutdownDelay the remaining
// connections drop and the machine exits; Wait returns nil. sudo reboot
// shuts down in the same way and boots again: connections drop, Done stays
// open, mounts and /tmp are gone and SSH is reachable after BootDelay;
// cloud-init does not run again. Crash makes the machine exit at once with
// an error.
//
// # SSH server
//
// The guest's SSH server presents Config.HostKey as its only host key and
// accepts only User with Config.AuthorizedKey. It serves session channels;
// it accepts pty-req, window-change, exec, shell and signal requests and
// refuses all others. Every session is recorded, see [Machine.Sessions].
//
// A signal request (any RFC 4254 signal name) ends a command with
// exit-signal and that name. An interactive shell, the program of a shell
// request with a PTY or bash started by exec on a PTY, ignores TERM and
// INT, as bash does, and ends only on other signals such as HUP and KILL.
//
// # Terminal
//
// With a PTY, both outputs go to standard output with line feeds written as
// carriage return and line feed, and the input passes through a line
// discipline (see input): it is read by lines, a carriage return ends a line,
// Backspace erases, and the input is echoed when it is read. Ctrl-C (0x03)
// interrupts: an interactive shell's foreground command ends with status
// 130 and the shell goes on; at the prompt the line is discarded and the
// status is 130; a command without a shell is killed by SIGINT. Ctrl-D
// (0x04) at the start of a line ends the input of its reader at once. The
// end of the SSH input does not: as with OpenSSH, a shell on a PTY goes on
// when the client closes its input. Without a PTY, the end of input ends a
// shell.
//
// # Shell
//
// The command of an exec request is run as bash -c COMMAND, in /home/cago.
// A shell request runs a login shell: on a PTY it is interactive, prompting
// with "cago@HOST:DIR$ " (HOST is Config.Hostname, DIR with ~ for the home
// directory), reporting errors as "bash: MESSAGE" and saying logout when it
// ends (a non-login bash says exit); without a PTY it reads a script from
// standard input. Errors of a non-interactive shell carry the line, as in
// bash 5.2: "bash: line N: NAME: command not found", and syntax errors of
// bash -c "bash: -c: line N: ...".
//
// The shell understands a small subset of POSIX shell syntax:
//
//   - words with single quotes, double quotes and backslash escapes; inside
//     double quotes, only \" \ \$ \` and backslash-newline are escapes;
//   - $NAME, $?, $#, $0 to $9, and these and ${N} in braces, outside single
//     quotes, in words and in redirection targets. $0 is the shell's name,
//     or ARG0 of bash -c SCRIPT ARG0 ARG..., and $1... the further ARGs;
//     an unset parameter is empty; outside double quotes the value is
//     split at blanks into separate arguments, and a word that expands to
//     nothing unquoted is dropped. Other forms of ${...} fail with status
//     2; $@, $*, $(...), `...`, *, ? and ~ are literal characters;
//   - variables: NAME=VALUE words in front of a command are environment
//     variables of that command and of the shells it starts; a command of
//     assignments only sets shell variables, which are not exported. A
//     session starts with HOME, USER, LOGNAME and SHELL exported, as sshd
//     sets them; PATH and the rest are unset;
//   - lists separated by ; or newlines, with && and ||;
//   - > FILE, >> FILE, 2> FILE (FILE may be /dev/null), >&2, 1>&2 and
//     2>&1, and # comments. Redirections are made in order, so that an
//     error message of one goes where standard error points at that moment.
//
// Pipes, background jobs, subshells, input redirection, other redirections
// and compound commands (if, while, ...) fail with status 2. An unknown
// command fails with status 127 and "command not found" on standard error.
// The commands are:
//
//	bash|sh [-l] -c SCRIPT [ARG...]  run SCRIPT in a new shell, ARGs as $0, $1...
//	bash|sh [-l]                     read commands from standard input (see above)
//	exec COMMAND [ARG...]            run COMMAND, then end the shell with its status
//	exit [N]                         end the shell
//	cd [--] [DIR]                    fails with status 1 if DIR is not a directory
//	pwd, echo ARG..., true, false
//	cat [FILE|-]...                  - or no argument: standard input
//	tee FILE                         standard input to standard output and FILE
//	rm [-f] [--] FILE...             removes files; -f ignores missing ones
//	sleep N[s|m|h|d]...              waits on a timer, so a fake clock drives it;
//	                                 N may be inf or infinity, not negative
//	set [-+]e, [-+]u, [-+]o errexit|nounset|pipefail
//	                                 -e: a failing command that && or || does not
//	                                 test ends the shell with its status; -u:
//	                                 expanding an unset variable ends a
//	                                 non-interactive shell with status 127; pipefail
//	                                 changes nothing without pipes
//	cloud-init status --wait         a dot every 0.25 s until cloud-init is done, then
//	                                 the status line; see CloudInitResult
//	sudo mkdir -p -- DIR
//	sudo chown OWNER -- DIR          OWNER: "$(id -u):$(id -g)" (literally), 1000:1000 or cago:cago
//	sudo poweroff, sudo reboot       see Lifecycle
//	fusermount3 -uz -- DIR           lazy unmount; status 1 if DIR is not mounted
//	sshfs -o OPTS :/ DIR             see below; not found (127) until cloud-init is done
//	mountpoint [-q] [--] DIR         status 0 if DIR is mounted, 32 if not
//	timeout SECONDS COMMAND [ARG...] status 124 if COMMAND runs out of time
//	sh -c 'until mountpoint -q -- "$1"; do sleep 0.1; done' sh DIR
//	                                 waits until DIR is mounted
//
// This covers the commands of guestssh (bash -lc SCRIPT with
// cd -- DIR || exit 125, and exec bash -l), of mount, and of the agent's
// guest hooks (NAME='VALUE'... bash -lc 'exec bash -c "$1"' bash 'SCRIPT', then
// cat 'FILE' 2>/dev/null; rm -f 'FILE' for the hook's message).
//
// # File system
//
// The guest's files are kept in memory. The directories /, /home, /mnt and
// /tmp belong to root, /home/cago to User; User can create files only in
// its own directories and in /tmp, write only its own files, and remove
// files from its own directories and its own files from /tmp (which is
// sticky); sudo mkdir creates directories that belong to root. /proc/sys/kernel/random/boot_id holds a random ID
// that changes with every boot, as on Linux.
//
// sshfs mounts the SFTP server at the other end of the session on DIR:
// the session's standard input and output carry the SFTP connection, over
// which the stand-in acts as the client (as sshfs -o slave does). Its options
// must include slave (or passive); idmap=user and dcache_timeout=N are
// accepted, any other option fails. DIR must be a directory belonging to
// User and not yet mounted; mounts do not nest. While mounted, paths below
// DIR are files of the server: cd, cat, tee, rm and redirections use
// them. The mount ends,
// and sshfs exits, when fusermount3 unmounts DIR (status 0), when the SFTP
// connection ends (status 1) or when the session ends. Root (sudo) has no
// access to a mount, as without allow_other. [Machine.Mounts] lists the
// mounted directories.
type Machine struct {
	cfg Config
	fs  *guestFS

	mu          sync.Mutex
	state       int
	networkAt   time.Time // when the guest's network is up
	bootAt      time.Time // when SSH becomes reachable
	cloudInitAt time.Time // when cloud-init has finished the first boot
	server      *ssh.ServerConfig
	conns       map[net.Conn]struct{} // open guest connections, server side
	sessions    []*Session
	active      map[*session]struct{} // sessions being served
	cancel      context.CancelFunc    // ends the current boot
	rebooting   bool                  // the shutdown under way is a reboot
	ctx         context.Context       // done when the current boot ends
	exitErr     error

	serving sync.WaitGroup // goroutines serving guest connections
	done    chan struct{}
}

// New returns a stand-in machine for cfg. It does not start it.
func New(cfg Config) *Machine {
	return &Machine{cfg: cfg, fs: newGuestFS(), done: make(chan struct{}), conns: make(map[net.Conn]struct{}), active: make(map[*session]struct{})}
}

// Start starts the machine and returns once it is running. The guest's SSH
// server becomes reachable after Config.BootDelay.
func (m *Machine) Start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state != notStarted {
		return errors.New("agenttest: machine already started")
	}
	err := ctx.Err()
	if err == nil {
		err = m.cfg.StartError
	}
	var signer ssh.Signer
	if err == nil {
		signer, err = ssh.NewSignerFromKey(m.cfg.HostKey)
	}
	if err == nil && m.cfg.AuthorizedKey == nil {
		err = errors.New("agenttest: no authorized key")
	}
	if err != nil {
		m.state = exited
		m.exitErr = err
		close(m.done)
		return err
	}
	m.server = &ssh.ServerConfig{PublicKeyCallback: m.authorize}
	m.server.AddHostKey(signer)
	m.ctx, m.cancel = context.WithCancel(context.Background())
	m.boot(time.Now())
	m.cloudInitAt = m.bootAt.Add(m.cfg.CloudInitDelay)
	m.state = running
	return nil
}

// authorize accepts only User with Config.AuthorizedKey.
func (m *Machine) authorize(md ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
	if md.User() != User || string(key.Marshal()) != string(m.cfg.AuthorizedKey.Marshal()) {
		return nil, errors.New("agenttest: unauthorized")
	}
	return &ssh.Permissions{}, nil
}

// Done is closed when the machine has exited.
func (m *Machine) Done() <-chan struct{} { return m.done }

// Wait waits until the machine has exited. It returns nil after a clean
// shutdown (Stop, or sudo poweroff in the guest) and an error after Crash
// or a failed start.
func (m *Machine) Wait() error {
	m.mu.Lock()
	state := m.state
	m.mu.Unlock()
	if state == notStarted {
		return errors.New("agenttest: machine not started")
	}
	<-m.done
	return m.exitErr
}

// unreachableDialDelay is how long a dial takes to fail while the guest's
// network is not up yet.
const unreachableDialDelay = 3 * time.Second

// DialGuest connects to port of the guest. It behaves as a dial through the
// real virtual network does while the guest boots and runs:
//
//   - in the first half of Config.BootDelay the guest's network is not up:
//     the dial fails after a few seconds (3), or when ctx ends, as one to an
//     unreachable host does;
//   - then, until BootDelay has passed and on any port other than 22, the
//     port is closed: the dial fails at once with a refused connection;
//   - afterwards port 22 connects to the guest's SSH server.
//
// The errors are plain errors, as those of the real network are; only ctx's
// error can be told apart. DialGuest fails once the machine has exited.
func (m *Machine) DialGuest(ctx context.Context, port uint16) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	switch {
	case m.state == notStarted:
		m.mu.Unlock()
		return nil, errors.New("agenttest: machine not started")
	case m.state == exited:
		m.mu.Unlock()
		return nil, fmt.Errorf("agenttest: dial guest port %d: machine has exited: %w", port, net.ErrClosed)
	case time.Now().Before(m.networkAt):
		bootCtx := m.ctx
		m.mu.Unlock()
		timer := time.NewTimer(unreachableDialDelay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-bootCtx.Done():
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("agenttest: dial guest port %d: connect: no route to host", port)
	case port != sshPort || time.Now().Before(m.bootAt) || m.state != running:
		m.mu.Unlock()
		return nil, fmt.Errorf("agenttest: dial guest port %d: connect: connection refused", port)
	}
	defer m.mu.Unlock()
	server, client := bufferedPipe()
	bootCtx := m.ctx
	m.conns[server] = struct{}{}
	m.serving.Add(1)
	go func() {
		defer m.serving.Done()
		m.serveConn(bootCtx, server)
		m.mu.Lock()
		delete(m.conns, server)
		m.mu.Unlock()
	}()
	return client, nil
}

// hostname returns the guest's host name.
func (m *Machine) hostname() string {
	if m.cfg.Hostname == "" {
		return "guest"
	}
	return m.cfg.Hostname
}

// cloudInitDone reports whether cloud-init has finished the first boot.
func (m *Machine) cloudInitDone() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !time.Now().Before(m.cloudInitAt)
}

// cloudInitResult returns how cloud-init ends.
func (m *Machine) cloudInitResult() CloudInitResult {
	if m.cfg.CloudInitFails {
		return CloudInitError
	}
	return m.cfg.CloudInitResult
}
