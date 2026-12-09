package agenttest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CagoDev/cago/internal/agent"
	"github.com/CagoDev/cago/internal/vm"
	"golang.org/x/crypto/ssh"
)

// ContractConfig describes the machines that RunMachineContract checks.
type ContractConfig struct {
	// New returns a new machine that has not been started. It is called
	// once for each case that needs a machine.
	New func(t *testing.T) agent.Machine
	// NewFailing, if not nil, returns a new machine whose Start fails.
	NewFailing func(t *testing.T) agent.Machine
	// Crash, if not nil, makes the running machine m exit unexpectedly, as
	// killing QEMU does.
	Crash func(t *testing.T, m agent.Machine)
	// UserKey logs in to the guest as User.
	UserKey ssh.Signer
	// HostKey is the guest's SSH host key; the guest must present exactly
	// this key.
	HostKey ssh.PublicKey
	// Timeout bounds each wait of the contract: for the guest's SSH server
	// to accept logins after Start or a reboot, for cloud-init, and for the
	// machine to exit. Zero means three minutes, enough for a real first
	// boot.
	Timeout time.Duration
	// Bubble, if not nil, runs the body of each case, for example
	// synctest.Test, so that a stand-in's delays pass on a fake clock. The
	// contract itself uses only timers and contexts.
	Bubble func(t *testing.T, f func(*testing.T))
}

const (
	// defaultContractTimeout is ContractConfig.Timeout when it is zero.
	defaultContractTimeout = 3 * time.Minute
	// loginAttemptTimeout bounds one attempt to log in, so that a guest
	// that accepts a connection but does not answer is tried again.
	loginAttemptTimeout = 30 * time.Second
	// readyRetryInterval is how often the contract tries to log in while
	// the guest boots.
	readyRetryInterval = 500 * time.Millisecond
	// closedPortTimeout bounds a dial to a closed port of a running guest.
	closedPortTimeout = 30 * time.Second
	// stopAfterRebootTimeout bounds the Stop that follows a reboot.
	stopAfterRebootTimeout = 2 * time.Minute
)

// RunMachineContract checks that the machines of cfg behave as Cago relies
// on (code-structure.md §6.5). Each case is a subtest with a machine of its
// own:
//
//   - Running: after Start, an SSH session to port 22 can be established
//     within the timeout (each attempt bounded separately), with the user
//     key, the guest presenting the host key; while the machine runs, Done
//     stays open and Wait does not return. On it:
//   - the exit status of a command is returned unchanged (exit 0, exit 3);
//   - cloud-init status --wait exits with 0 or 2 and prints "status:";
//   - bash -lc 'cd -- /nope || exit 125' exits with 125 and names /nope
//     on standard error;
//   - a dial to an unused port (1) fails within 30 seconds;
//   - with a PTY, standard output and error of a command are merged:
//     echo out; echo err >&2; exit 5 prints both and exits with 5;
//   - SIGTERM ends bash -lc 'cat' without PTY with exit-signal TERM;
//   - an interactive shell on a PTY survives SIGTERM and then ends with
//     exit 4 with status 4;
//   - Ctrl-D (0x04) ends an interactive shell on a PTY whose input is
//     still open;
//   - hook commands, as the agent runs guest hooks (hooks.md §5): a
//     command NAME='VALUE'... bash -lc 'exec bash -c "$1"' bash 'SCRIPT',
//     quoted with vm.ShellQuote and with a value holding a space and a
//     single quote, passes the values to the script as environment
//     variables, prints what the script echoes and exits with the script's
//     status (3, and 0 for set -e; true; exit 0); the file the script
//     wrote to "$CAGO_HOOK_MESSAGE" is then printed and removed by
//     cat 'FILE' 2>/dev/null; rm -f 'FILE', which prints nothing when run
//     again;
//   - Stop: Stop makes a running session end (by exit-signal or by the
//     connection dropping), Wait return nil, Done close and open
//     connections drop; DialGuest then fails; stopping again returns nil;
//   - GuestPowerOff: after sudo poweroff, Done closes, Wait returns nil,
//     the connection drops, Stop returns nil (twice) and DialGuest fails;
//   - Reboot: after sudo reboot, the connection drops, Done stays open and
//     a login works again;
//   - Crash (only if cfg.Crash is set): after a crash, Wait returns an
//     error, Done closes and the connection drops;
//   - FailedStart (only if cfg.NewFailing is set): Start returns an error,
//     Done is closed, Wait returns an error, Stop returns nil and DialGuest
//     fails.
func RunMachineContract(t *testing.T, cfg ContractConfig) {
	t.Helper()
	if cfg.Timeout == 0 {
		cfg.Timeout = defaultContractTimeout
	}
	c := contract{cfg}
	c.run(t, "Running", c.running)
	c.run(t, "Stop", c.stop)
	c.run(t, "GuestPowerOff", c.powerOff)
	c.run(t, "Reboot", c.reboot)
	if cfg.Crash != nil {
		c.run(t, "Crash", c.crash)
	}
	if cfg.NewFailing != nil {
		c.run(t, "FailedStart", c.failedStart)
	}
}

type contract struct {
	cfg ContractConfig
}

func (c contract) run(t *testing.T, name string, body func(*testing.T)) {
	t.Run(name, func(t *testing.T) {
		if c.cfg.Bubble != nil {
			c.cfg.Bubble(t, body)
		} else {
			body(t)
		}
	})
}

// started is a machine started by the contract.
type started struct {
	agent.Machine
	waited chan error // receives the result of Wait
}

// start starts a new machine and stops it at the end of the test.
func (c contract) start(t *testing.T) started {
	t.Helper()
	m := c.cfg.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), c.cfg.Timeout)
	defer cancel()
	began := time.Now()
	if err := m.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Logf("Start returned after %v", time.Since(began))
	s := started{Machine: m, waited: make(chan error, 1)}
	go func() { s.waited <- m.Wait() }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), c.cfg.Timeout)
		defer cancel()
		if err := m.Stop(ctx); err != nil {
			t.Errorf("Stop at the end of the test: %v", err)
		}
		<-s.waited
	})
	return s
}

// checkRunning fails the test if m has exited.
func checkRunning(t *testing.T, m started, when string) {
	t.Helper()
	select {
	case <-m.Done():
		t.Errorf("Done closed %s, while the machine should run", when)
	default:
	}
	select {
	case err := <-m.waited:
		m.waited <- err
		t.Errorf("Wait returned %v %s, while the machine should run", err, when)
	default:
	}
}

// login connects to the guest's SSH server as User, retrying while the
// guest boots, and closes the connection at the end of the test.
func (c contract) login(t *testing.T, m agent.Machine) *ssh.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), c.cfg.Timeout)
	defer cancel()
	var lastErr error
	began := time.Now()
	for attempts := 1; ; attempts++ {
		attempt, cancelAttempt := context.WithTimeout(ctx, loginAttemptTimeout)
		client, err := c.dial(attempt, m)
		cancelAttempt()
		if err == nil {
			t.Logf("logged in after %v (%d attempts, last error: %v)", time.Since(began), attempts, lastErr)
			t.Cleanup(func() { client.Close() })
			return client
		}
		if errors.Is(err, errWrongHostKey) {
			t.Fatal(err)
		}
		lastErr = err
		retry := time.NewTimer(readyRetryInterval)
		select {
		case <-retry.C:
		case <-m.Done():
			retry.Stop()
			t.Fatalf("machine exited while waiting for its SSH server: %v (last error: %v)", m.Wait(), lastErr)
		case <-ctx.Done():
			retry.Stop()
			t.Fatalf("guest SSH server not ready after %v: %v", c.cfg.Timeout, lastErr)
		}
	}
}

var errWrongHostKey = errors.New("the guest presented a host key other than ContractConfig.HostKey")

// dial makes one attempt to log in, bounded by ctx.
func (c contract) dial(ctx context.Context, m agent.Machine) (*ssh.Client, error) {
	conn, err := m.DialGuest(ctx, sshPort)
	if err != nil {
		return nil, err
	}
	// A server that accepts the connection but does not answer must not
	// stall the contract.
	if deadline, ok := ctx.Deadline(); ok {
		conn.SetDeadline(deadline)
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	wrongKey := false
	sc, chans, reqs, err := ssh.NewClientConn(conn, "guest", &ssh.ClientConfig{
		User: User,
		Auth: []ssh.AuthMethod{ssh.PublicKeys(c.cfg.UserKey)},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if !bytes.Equal(key.Marshal(), c.cfg.HostKey.Marshal()) {
				wrongKey = true
				return errWrongHostKey
			}
			return nil
		},
		HostKeyAlgorithms: []string{c.cfg.HostKey.Type()},
	})
	if err != nil {
		conn.Close()
		if wrongKey {
			return nil, errWrongHostKey
		}
		return nil, err
	}
	conn.SetDeadline(time.Time{})
	return ssh.NewClient(sc, chans, reqs), nil
}

// wait waits for ch to be closed within the timeout and reports whether it
// was.
func (c contract) wait(ch <-chan struct{}) bool {
	timer := time.NewTimer(c.cfg.Timeout)
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-timer.C:
		return false
	}
}

// waitDone fails the test unless m exits within the timeout.
func (c contract) waitDone(t *testing.T, m agent.Machine, what string) {
	t.Helper()
	began := time.Now()
	if !c.wait(m.Done()) {
		t.Fatalf("Done not closed %v after %s", c.cfg.Timeout, what)
	}
	t.Logf("Done closed %v after %s", time.Since(began), what)
}

// waitDropped fails the test unless the connection of client ends within
// the timeout.
func (c contract) waitDropped(t *testing.T, client *ssh.Client, what string) {
	t.Helper()
	dropped := make(chan struct{})
	go func() {
		client.Wait()
		close(dropped)
	}()
	began := time.Now()
	if !c.wait(dropped) {
		t.Errorf("SSH connection still open %v after %s", c.cfg.Timeout, what)
		client.Close()
		<-dropped
		return
	}
	t.Logf("SSH connection dropped %v after %s", time.Since(began), what)
}

// checkDialFails fails the test if DialGuest succeeds.
func (c contract) checkDialFails(t *testing.T, m agent.Machine) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), c.cfg.Timeout)
	defer cancel()
	if conn, err := m.DialGuest(ctx, sshPort); err == nil {
		conn.Close()
		t.Error("DialGuest succeeded after the machine exited")
	}
}

// outcome is how a session ended: its exit status or signal, or err if
// neither was reported.
type outcome struct {
	status int
	signal string
	err    error
}

func outcomeOf(err error) outcome {
	var exitErr *ssh.ExitError
	switch {
	case err == nil:
		return outcome{}
	case errors.As(err, &exitErr):
		return outcome{status: exitErr.ExitStatus(), signal: exitErr.Signal()}
	}
	return outcome{err: err}
}

// liveSession is a session the contract drives step by step.
type liveSession struct {
	s      *ssh.Session
	stdin  io.WriteCloser
	output *watchedBuffer // standard output
	errOut *watchedBuffer // standard error
	ended  chan outcome
}

// open starts command, or a shell if command is empty, in a new session of
// client, with a PTY if pty is set. The session is closed at the end of the
// test.
func (c contract) open(t *testing.T, client *ssh.Client, pty bool, command string) *liveSession {
	t.Helper()
	s, err := client.NewSession()
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	l := &liveSession{s: s, output: newWatchedBuffer(), errOut: newWatchedBuffer(), ended: make(chan outcome, 1)}
	if l.stdin, err = s.StdinPipe(); err != nil {
		t.Fatalf("stdin: %v", err)
	}
	s.Stdout, s.Stderr = l.output, l.errOut
	if pty {
		if err := s.RequestPty("xterm-256color", 24, 80, ssh.TerminalModes{}); err != nil {
			t.Fatalf("request pty: %v", err)
		}
	}
	if command == "" {
		err = s.Shell()
	} else {
		err = s.Start(command)
	}
	if err != nil {
		t.Fatalf("start %q: %v", command, err)
	}
	go func() { l.ended <- outcomeOf(s.Wait()) }()
	return l
}

// end waits for the session to end within the timeout.
func (c contract) end(t *testing.T, l *liveSession, what string) (outcome, bool) {
	t.Helper()
	timer := time.NewTimer(c.cfg.Timeout)
	defer timer.Stop()
	select {
	case o := <-l.ended:
		return o, true
	case <-timer.C:
		t.Errorf("%s: session still running after %v", what, c.cfg.Timeout)
		return outcome{}, false
	}
}

// readyShell opens an interactive shell on a PTY and waits until it runs
// commands.
func (c contract) readyShell(t *testing.T, client *ssh.Client) (*liveSession, bool) {
	t.Helper()
	l := c.open(t, client, true, "")
	// The echo of the typed line does not contain the word, its output
	// does. The shell is ready once it has printed the next prompt: bash
	// prints it after readline has put the terminal back into raw mode. A
	// key that arrives before that goes through the terminal's canonical
	// mode, where Ctrl-D would reach readline as a NUL byte.
	if _, err := io.WriteString(l.stdin, "echo rea\"\"dy\r"); err != nil {
		t.Errorf("write to the shell: %v", err)
		return nil, false
	}
	if !c.wait(l.output.matches(func(output string) bool { return promptAfter(output, "ready") })) {
		t.Errorf("interactive shell not ready after %v; output %q", c.cfg.Timeout, l.output.String())
		return nil, false
	}
	return l, true
}

// watchedBuffer collects output and tells when it matches a condition.
type watchedBuffer struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	watchers []watcher
}

// watcher is a condition on the output and the channel closed once it holds.
type watcher struct {
	match func(output string) bool
	ch    chan struct{}
}

func newWatchedBuffer() *watchedBuffer {
	return &watchedBuffer{}
}

func (b *watchedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Write(p)
	output := b.buf.String()
	waiting := b.watchers[:0]
	for _, w := range b.watchers {
		if w.match(output) {
			close(w.ch)
		} else {
			waiting = append(waiting, w)
		}
	}
	b.watchers = waiting
	return len(p), nil
}

func (b *watchedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// matches returns a channel that is closed once match holds for the output.
func (b *watchedBuffer) matches(match func(output string) bool) <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	ch := make(chan struct{})
	if match(b.buf.String()) {
		close(ch)
	} else {
		b.watchers = append(b.watchers, watcher{match: match, ch: ch})
	}
	return ch
}

// contains returns a channel that is closed once the output contains s.
func (b *watchedBuffer) contains(s string) <-chan struct{} {
	return b.matches(func(output string) bool { return strings.Contains(output, s) })
}

// promptAfter reports whether output shows a shell prompt ("$ ") after the
// last occurrence of marker.
func promptAfter(output, marker string) bool {
	i := strings.LastIndex(output, marker)
	return i >= 0 && strings.Contains(output[i+len(marker):], "$ ")
}

// runCommand runs command in a new session without PTY and returns its
// outcome and output.
func (c contract) runCommand(t *testing.T, client *ssh.Client, command string) (outcome, string, string) {
	t.Helper()
	l := c.open(t, client, false, command)
	l.stdin.Close()
	o, _ := c.end(t, l, command)
	return o, l.output.String(), l.errOut.String()
}

func (c contract) running(t *testing.T) {
	m := c.start(t)
	client := c.login(t, m)
	checkRunning(t, m, "after the login")

	for _, want := range []int{0, 3} {
		command := "exit " + strconv.Itoa(want)
		if o, _, _ := c.runCommand(t, client, command); o != (outcome{status: want}) {
			t.Errorf("%s: %+v, want status %d", command, o, want)
		}
	}

	if o, stdout, _ := c.runCommand(t, client, "cloud-init status --wait"); o.err != nil || o.signal != "" ||
		(o.status != 0 && o.status != 2) || !strings.Contains(stdout, "status:") {
		t.Errorf("cloud-init status --wait: %+v, stdout %q; want status 0 or 2 and a status line", o, stdout)
	}

	const cdCommand = "bash -lc 'cd -- /nope || exit 125'"
	if o, _, stderr := c.runCommand(t, client, cdCommand); o != (outcome{status: 125}) || !strings.Contains(stderr, "/nope") {
		t.Errorf("%s: %+v, stderr %q; want status 125 and an error naming /nope", cdCommand, o, stderr)
	}

	c.checkClosedPort(t, m)

	const ptyCommand = "echo out; echo err >&2; exit 5"
	l := c.open(t, client, true, ptyCommand)
	if o, ok := c.end(t, l, ptyCommand); ok {
		output := l.output.String()
		if o != (outcome{status: 5}) || !strings.Contains(output, "out") || !strings.Contains(output, "err") {
			t.Errorf("%s with a PTY: %+v, output %q; want status 5 and both lines", ptyCommand, o, output)
		}
	}

	const termCommand = "bash -lc 'cat'"
	l = c.open(t, client, false, termCommand)
	if err := l.s.Signal(ssh.SIGTERM); err != nil {
		t.Errorf("signal TERM: %v", err)
	}
	if o, ok := c.end(t, l, termCommand+" after SIGTERM"); ok && o.signal != "TERM" {
		t.Errorf("%s after SIGTERM: %+v, want exit-signal TERM", termCommand, o)
	}

	if l, ok := c.readyShell(t, client); ok {
		if err := l.s.Signal(ssh.SIGTERM); err != nil {
			t.Errorf("signal TERM: %v", err)
		}
		io.WriteString(l.stdin, "exit 4\r")
		if o, ok := c.end(t, l, "interactive shell after SIGTERM and exit 4"); ok && o != (outcome{status: 4}) {
			t.Errorf("interactive shell after SIGTERM and exit 4: %+v, want status 4", o)
		}
	}

	if l, ok := c.readyShell(t, client); ok {
		io.WriteString(l.stdin, "\x04")
		if o, ok := c.end(t, l, "interactive shell after Ctrl-D"); ok && o.err != nil {
			t.Errorf("interactive shell after Ctrl-D: %v, want an exit status", o.err)
		}
	}

	c.hookCommands(t, client)
	checkRunning(t, m, "after the commands")
}

// hookCommands checks the two commands with which the agent runs a guest
// hook and collects its message, built as the agent builds them. It runs
// on the machine of the Running case rather than in a case of its own, so
// that the end-to-end run does not boot another machine for it.
func (c contract) hookCommands(t *testing.T, client *ssh.Client) {
	t.Helper()
	const message = "/tmp/cago-hook-message-contract"
	var env strings.Builder
	for _, v := range [][2]string{
		{"CAGO_HOOK", "boot"},
		{"CAGO_HOOK_NAME", "it's a hook"},
		{"CAGO_HOOK_MESSAGE", message},
	} {
		env.WriteString(v[0] + "=" + vm.ShellQuote([]string{v[1]}) + " ")
	}
	// The login shell loads the profile and execs a non-login bash for the
	// script: a login shell's exit runs ~/.bash_logout, whose clear_console
	// fails without a terminal and, under set -e, turns any status into 1.
	hookCommand := func(script string) string {
		return env.String() + vm.ShellQuote([]string{"bash", "-lc", `exec bash -c "$1"`, "bash", script})
	}

	const script = "set -eu\n" +
		"echo \"$CAGO_HOOK_NAME|$CAGO_HOOK\"\n" +
		"echo \"VPN down\" > \"$CAGO_HOOK_MESSAGE\"\n" +
		"exit 3\n"
	hook := hookCommand(script)
	if o, stdout, stderr := c.runCommand(t, client, hook); o != (outcome{status: 3}) || stdout != "it's a hook|boot\n" {
		t.Errorf("%s: %+v, stdout %q, stderr %q; want status 3 and stdout %q", hook, o, stdout, stderr, "it's a hook|boot\n")
	}
	success := hookCommand("set -e\ntrue\nexit 0")
	if o, stdout, stderr := c.runCommand(t, client, success); o != (outcome{}) {
		t.Errorf("%s: %+v, stdout %q, stderr %q; want status 0", success, o, stdout, stderr)
	}

	quoted := vm.ShellQuote([]string{message})
	read := "cat " + quoted + " 2>/dev/null; rm -f " + quoted
	// rm -f ends both commands with status 0, whether the file is there or
	// not.
	if o, stdout, stderr := c.runCommand(t, client, read); o != (outcome{}) || stdout != "VPN down\n" {
		t.Errorf("%s: %+v, stdout %q, stderr %q; want status 0 and the message %q", read, o, stdout, stderr, "VPN down\n")
	}
	if o, stdout, stderr := c.runCommand(t, client, read); o != (outcome{}) || stdout != "" {
		t.Errorf("%s again: %+v, stdout %q, stderr %q; want status 0 and no output, the file being removed", read, o, stdout, stderr)
	}
}

// checkClosedPort checks that a dial to an unused port fails in bounded
// time.
func (c contract) checkClosedPort(t *testing.T, m agent.Machine) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), closedPortTimeout+time.Minute)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		conn, err := m.DialGuest(ctx, 1)
		if err == nil {
			conn.Close()
		}
		result <- err
	}()
	timer := time.NewTimer(closedPortTimeout)
	defer timer.Stop()
	select {
	case err := <-result:
		if err == nil {
			t.Error("DialGuest to port 1 succeeded")
		}
	case <-timer.C:
		t.Errorf("DialGuest to port 1 still pending after %v", closedPortTimeout)
		cancel()
		<-result
	}
}

func (c contract) stop(t *testing.T) {
	m := c.start(t)
	client := c.login(t, m)
	l := c.open(t, client, false, "bash -lc 'cat'")
	ctx, cancel := context.WithTimeout(context.Background(), c.cfg.Timeout)
	defer cancel()
	if err := m.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	// The session ends with exit-signal TERM, or with the connection.
	c.end(t, l, "session during Stop")
	c.waitDone(t, m, "Stop returned")
	if err := m.Wait(); err != nil {
		t.Errorf("Wait after Stop = %v, want nil", err)
	}
	c.waitDropped(t, client, "Stop")
	if err := m.Stop(ctx); err != nil {
		t.Errorf("second Stop = %v, want nil", err)
	}
	c.checkDialFails(t, m)
}

func (c contract) powerOff(t *testing.T) {
	m := c.start(t)
	client := c.login(t, m)
	// The guest may drop the connection before it reports a status.
	c.open(t, client, false, "sudo poweroff")
	c.waitDone(t, m, "the guest powered off")
	if err := m.Wait(); err != nil {
		t.Errorf("Wait after the guest powered off = %v, want nil", err)
	}
	c.waitDropped(t, client, "the guest powered off")
	ctx, cancel := context.WithTimeout(context.Background(), c.cfg.Timeout)
	defer cancel()
	if err := m.Stop(ctx); err != nil {
		t.Errorf("Stop after the guest powered off = %v, want nil", err)
	}
	if err := m.Stop(ctx); err != nil {
		t.Errorf("second Stop after the guest powered off = %v, want nil", err)
	}
	c.checkDialFails(t, m)
}

func (c contract) reboot(t *testing.T) {
	m := c.start(t)
	client := c.login(t, m)
	before := c.bootID(t, client)
	c.open(t, client, false, "sudo reboot")
	c.waitDropped(t, client, "sudo reboot")
	checkRunning(t, m, "after sudo reboot")
	client = c.loginAfterReboot(t, m, before)
	if o, _, _ := c.runCommand(t, client, "exit 0"); o != (outcome{}) {
		t.Errorf("exit 0 after the reboot: %+v", o)
	}
	checkRunning(t, m, "after the second login")

	// The guest may have missed a power-off request sent while it was
	// rebooting; Stop must still end the machine promptly.
	ctx, cancel := context.WithTimeout(context.Background(), stopAfterRebootTimeout)
	defer cancel()
	began := time.Now()
	if err := m.Stop(ctx); err != nil {
		t.Errorf("Stop after the reboot: %v", err)
	}
	t.Logf("Stop after the reboot returned after %v", time.Since(began))
	select {
	case <-m.Done():
	default:
		t.Errorf("Done not closed when Stop after the reboot returned")
	}
}

// bootIDCommand prints the ID of the guest's current boot.
const bootIDCommand = "cat /proc/sys/kernel/random/boot_id"

// bootID returns the ID of the guest's current boot.
func (c contract) bootID(t *testing.T, client *ssh.Client) string {
	t.Helper()
	o, stdout, stderr := c.runCommand(t, client, bootIDCommand)
	id := strings.TrimSpace(stdout)
	if o != (outcome{}) || id == "" {
		t.Fatalf("%s: %+v, stdout %q, stderr %q", bootIDCommand, o, stdout, stderr)
	}
	return id
}

// loginAfterReboot logs in once the guest runs a boot other than before: a
// login that reaches the guest while it is still shutting down does not
// count.
func (c contract) loginAfterReboot(t *testing.T, m started, before string) *ssh.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), c.cfg.Timeout)
	defer cancel()
	for {
		client := c.login(t, m)
		if c.bootID(t, client) != before {
			return client
		}
		client.Close()
		retry := time.NewTimer(readyRetryInterval)
		select {
		case <-retry.C:
		case <-ctx.Done():
			retry.Stop()
			t.Fatalf("the guest did not reboot within %v", c.cfg.Timeout)
		}
	}
}

func (c contract) crash(t *testing.T) {
	m := c.start(t)
	client := c.login(t, m)
	c.cfg.Crash(t, m.Machine)
	c.waitDone(t, m, "the crash")
	if err := <-m.waited; err == nil {
		t.Error("Wait after a crash = nil, want an error")
	} else {
		m.waited <- err
	}
	c.waitDropped(t, client, "the crash")
}

func (c contract) failedStart(t *testing.T) {
	m := c.cfg.NewFailing(t)
	ctx, cancel := context.WithTimeout(context.Background(), c.cfg.Timeout)
	defer cancel()
	if err := m.Start(ctx); err == nil {
		m.Stop(ctx)
		t.Fatal("Start of the failing machine returned nil")
	}
	select {
	case <-m.Done():
	default:
		t.Error("Done not closed when Start returned an error")
	}
	if err := m.Wait(); err == nil {
		t.Error("Wait after a failed start = nil, want the error")
	}
	if err := m.Stop(ctx); err != nil {
		t.Errorf("Stop after a failed start = %v, want nil", err)
	}
	c.checkDialFails(t, m)
}
