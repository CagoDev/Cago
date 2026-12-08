// Package qemu runs a virtual machine in the QEMU bundled with Cago.
//
// A [Machine] starts qemu-system-x86_64 with the WHPX accelerator, falling
// back to TCG, connects the virtual machine's network card to a user-mode
// network of package netstack, and controls QEMU through QMP. [CreateDisk]
// and [ResizeDisk] manage the system disk with qemu-img, and [Verify]
// checks that a directory holds the bundled QEMU.
//
// QEMU never listens on a port: any local process could control the virtual
// machine or join its network through it. QMP runs over QEMU's standard
// input and output. For the network card, the agent listens on a random port
// of 127.0.0.1 and QEMU connects to it as a client. The listener takes only
// a connection that the QEMU process owns: other processes' connections are
// closed at once, and the listener is closed as soon as QEMU's connection
// has arrived or the start has given up.
package qemu

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/CagoDev/cago/internal/netstack"
	"github.com/CagoDev/cago/internal/platform"
	"github.com/CagoDev/cago/internal/vm"
)

// startTimeout bounds the parts of a start that wait for QEMU: the QMP
// greeting, the network connection and the first QMP command. QEMU does
// all of them early in its initialization, so it has hung if it takes
// longer.
const startTimeout = 60 * time.Second

// commandTimeout bounds the wait for QEMU's reply to system_powerdown.
const commandTimeout = 5 * time.Second

// powerdownInterval is how often Stop repeats system_powerdown while it
// waits for the guest to power off. A guest misses the ACPI event while it
// reboots or before its init system handles the power button.
const powerdownInterval = 10 * time.Second

// quitTimeout is how long Stop waits for QEMU to exit after quit before it
// kills QEMU.
const quitTimeout = 10 * time.Second

var (
	// errNotStarted is returned by methods that need a started machine.
	errNotStarted = errors.New("qemu: machine not started")
	// errExited ends a start that is cut short because QEMU exited.
	errExited = errors.New("qemu: exited while starting")
	// errStartTimeout ends a start that takes longer than startTimeout.
	errStartTimeout = errors.New("timed out")
	// errStopped ends a start that is cut short by Stop.
	errStopped = errors.New("qemu: stopped while starting")
)

// Config describes a virtual machine to run.
type Config struct {
	// Dir is the directory of the bundled QEMU, which holds
	// qemu-system-x86_64, qemu-img and the firmware directory share.
	Dir string
	// Spec gives the number of CPUs and the memory size. The disk size is
	// not used: the disk is created with [CreateDisk] and grown with
	// [ResizeDisk].
	Spec vm.Spec
	// Disk is the qcow2 system disk.
	Disk string
	// Seed is the cloud-init NoCloud seed image (ISO 9660, label cidata). It
	// is attached read-only.
	Seed string
	// SerialLog receives the output of the serial console. QEMU truncates
	// it when it starts.
	SerialLog string
	// ErrorLog receives QEMU's standard error. It is appended to.
	ErrorLog string
	// MonotonicNanos is the monotonic clock of the network stack; see
	// netstack.Options. If nil, Go's monotonic clock is used.
	MonotonicNanos func() int64
}

// Machine is a virtual machine run by QEMU. A Machine is started once; its
// methods are safe for concurrent use.
type Machine struct {
	cfg Config

	mu          sync.Mutex
	started     bool                    // Start has been called
	starting    bool                    // Start has not returned successfully yet
	stopped     bool                    // Stop has been called after Start
	exiting     bool                    // QEMU has exited; m is being cleaned up
	cancelStart context.CancelCauseFunc // ends the start in progress, if any
	startErr    error                   // why the start failed
	qmp         *qmpClient              // nil until QMP is connected
	accel       string                  // accelerator in use, if QEMU reported it
	network     *netstack.Network       // set by Start before QEMU starts
	kill        func() error            // set by Start once QEMU has started
	pid         int                     // QEMU's process ID, set with kill
	killOnce    sync.Once               // QEMU is killed once at most
	startDone   chan struct{}           // closed by run once it has recorded its result

	// peerPID returns the process at the other end of a loopback
	// connection; platform.LoopbackPeerPID except in tests.
	peerPID func(net.Conn) (int, error)

	serving sync.WaitGroup // the goroutine serving the network connection

	processExited chan struct{} // closed when QEMU has exited
	done          chan struct{} // closed when QEMU has exited and m is cleaned up
	exitErr       error         // set before done is closed
}

// New returns a Machine for cfg. It does not start QEMU.
func New(cfg Config) *Machine {
	return &Machine{
		cfg:           cfg,
		processExited: make(chan struct{}),
		done:          make(chan struct{}),
		peerPID:       platform.LoopbackPeerPID,
	}
}

// Start starts QEMU and returns once QEMU is connected to QMP and to the
// network. It does not wait for the guest to boot. If the start fails or ctx
// ends first, QEMU is killed and everything is cleaned up; Wait then returns
// the same error. QEMU exiting during the start is a failure, whatever its
// exit status. If Stop is called during the start, Start returns an error
// and Wait returns nil, as after any requested stop.
//
// Start can be called once.
func (m *Machine) Start(ctx context.Context) error {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return errors.New("qemu: machine already started")
	}
	m.started = true
	m.starting = true
	m.mu.Unlock()

	cmd, netLn, qmpConn, err := m.launch(ctx)
	if err != nil {
		m.mu.Lock()
		m.startErr = err
		m.mu.Unlock()
		m.exited(nil)
		return err
	}
	m.mu.Lock()
	m.kill = cmd.Process.Kill
	m.pid = cmd.Process.Pid
	m.mu.Unlock()
	go func() { m.exited(cmd.Wait()) }()
	return m.run(ctx, netLn, qmpConn)
}

// launch creates the network and the listener for QEMU's network
// connection and starts the QEMU process, with QMP on its standard input
// and output. On failure it releases what it created.
func (m *Machine) launch(ctx context.Context) (cmd *exec.Cmd, netLn net.Listener, qmpConn io.ReadWriteCloser, err error) {
	paths := []*string{&m.cfg.Dir, &m.cfg.Disk, &m.cfg.Seed, &m.cfg.SerialLog, &m.cfg.ErrorLog}
	for _, p := range paths {
		if *p == "" {
			continue // rejected by commandLine
		}
		if *p, err = filepath.Abs(*p); err != nil {
			return nil, nil, nil, fmt.Errorf("qemu: start: %w", err)
		}
	}

	network, err := netstack.New(netstack.Options{MonotonicNanos: m.cfg.MonotonicNanos})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("qemu: start: %w", err)
	}
	// exited closes the network from now on.
	m.mu.Lock()
	m.network = network
	m.mu.Unlock()

	netLn, err = listenLoopback(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	cmd, qmpConn, err = m.startProcess(network.GuestMAC(), port(netLn))
	if err != nil {
		_ = netLn.Close()
		return nil, nil, nil, err
	}
	return cmd, netLn, qmpConn, nil
}

// listenLoopback listens on a random TCP port of 127.0.0.1. This is the
// only place in Cago that listens on a network port (code-structure.md
// §3.3); the listener accepts QEMU's network connection only.
func listenLoopback(ctx context.Context) (net.Listener, error) {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("qemu: start: %w", err)
	}
	return ln, nil
}

// port returns the port of a listener of listenLoopback.
func port(ln net.Listener) uint16 {
	return uint16(ln.Addr().(*net.TCPAddr).Port)
}

// startProcess starts QEMU, which connects its network card to netPort. It
// returns the process and the QMP connection over the process's standard
// input and output.
func (m *Machine) startProcess(mac net.HardwareAddr, netPort uint16) (*exec.Cmd, io.ReadWriteCloser, error) {
	args, err := commandLine(launch{
		dir:       m.cfg.Dir,
		spec:      m.cfg.Spec,
		disk:      m.cfg.Disk,
		seed:      m.cfg.Seed,
		serialLog: m.cfg.SerialLog,
		mac:       mac,
		netPort:   netPort,
	})
	if err != nil {
		return nil, nil, err
	}
	if m.cfg.ErrorLog == "" {
		return nil, nil, errors.New("qemu: start: no error log")
	}
	errLog, err := os.OpenFile(m.cfg.ErrorLog, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("qemu: start: %w", err)
	}
	// QEMU has handles of its own once it has started.
	defer errLog.Close()
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, nil, fmt.Errorf("qemu: start: %w", err)
	}
	defer stdinR.Close()
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		_ = stdinW.Close()
		return nil, nil, fmt.Errorf("qemu: start: %w", err)
	}
	defer stdoutW.Close()

	cmd := exec.Command(filepath.Join(m.cfg.Dir, systemExe), args...)
	cmd.Stdin = stdinR
	cmd.Stdout = stdoutW
	cmd.Stderr = errLog
	cmd.SysProcAttr = sysProcAttr()
	if err := cmd.Start(); err != nil {
		_, _ = stdinW.Close(), stdoutR.Close()
		return nil, nil, fmt.Errorf("qemu: start: %w", err)
	}
	return cmd, pipeConn{r: stdoutR, w: stdinW}, nil
}

// pipeConn is a connection made of a pair of pipes.
type pipeConn struct {
	r io.ReadCloser
	w io.WriteCloser
}

func (p pipeConn) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p pipeConn) Write(b []byte) (int, error) { return p.w.Write(b) }

// Close closes both pipes without waiting for a pending read.
//
// On Windows, closing a pipe usually interrupts a pending read, but not
// always: if Close comes just before the read enters the system call, Close
// waits until the read returns. The read end is therefore closed in the
// background. The read returns at the latest when QEMU's end closes, which
// it does when QEMU exits or is killed; the machine kills QEMU whenever it
// gives up on it.
func (p pipeConn) Close() error {
	err := p.w.Close()
	go func() { _ = p.r.Close() }()
	return err
}

// run completes the start of a launched QEMU: it negotiates QMP on qmpConn
// and accepts QEMU's network connection on netLn; it owns both. If that
// fails, or Stop is called first, it kills QEMU and waits until m is cleaned
// up.
func (m *Machine) run(ctx context.Context, netLn net.Listener, qmpConn io.ReadWriteCloser) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	m.mu.Lock()
	stopped := m.stopped
	m.cancelStart = cancel
	startDone := make(chan struct{})
	m.startDone = startDone
	m.mu.Unlock()

	var err error
	if stopped {
		_, _ = netLn.Close(), qmpConn.Close()
		err = errStopped
	} else {
		err = m.connect(ctx, netLn, qmpConn)
	}
	m.mu.Lock()
	m.cancelStart = nil
	if err == nil && m.exiting {
		err = errExited
	}
	if err == nil && m.stopped {
		err = errStopped
	}
	if err == nil {
		m.starting = false
	}
	if errors.Is(context.Cause(ctx), errStopped) {
		err = errStopped
	}
	if err != nil && !errors.Is(err, errStopped) && !errors.Is(err, errExited) {
		m.startErr = err
	}
	m.mu.Unlock()
	// exited waits for this, so that Start and Wait report the same error.
	close(startDone)
	if err == nil {
		return nil
	}

	_ = m.killQEMU() // fails only if QEMU has exited already
	<-m.done
	if errors.Is(err, errExited) && m.exitErr != nil {
		return m.exitErr
	}
	return err
}

// connect negotiates QMP on qmpConn, accepts QEMU's network connection on
// netLn and serves it, and asks QEMU which accelerator it uses. It owns
// netLn and qmpConn. It is cut short if QEMU exits.
func (m *Machine) connect(ctx context.Context, netLn net.Listener, qmpConn io.ReadWriteCloser) error {
	ctx, cancelTimeout := context.WithTimeoutCause(ctx, startTimeout, errStartTimeout)
	defer cancelTimeout()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go func() {
		select {
		case <-m.processExited:
			cancel(errExited)
		case <-ctx.Done():
		}
	}()
	// Giving up on QEMU means killing it: closing a pipe does not always
	// interrupt a pending read (see pipeConn.Close), but QEMU's exit does.
	// The deferred stop runs before the deferred cancels above.
	stopKill := context.AfterFunc(ctx, func() { _ = m.killQEMU() })
	defer stopKill()

	qmp, err := newQMPClient(ctx, qmpConn)
	if err != nil {
		_ = netLn.Close()
		return stepError(ctx, "QEMU sent no QMP greeting", err)
	}
	m.mu.Lock()
	exiting := m.exiting
	if !exiting {
		m.qmp = qmp
	}
	m.mu.Unlock()
	if exiting {
		_ = qmp.close()
		_ = netLn.Close()
		return errExited
	}

	// Any local process can connect to the port; only QEMU's connection is
	// taken.
	m.mu.Lock()
	pid := m.pid
	m.mu.Unlock()
	netConn, err := acceptFrom(ctx, netLn, pid, m.peerPID)
	if err != nil {
		return stepError(ctx, "QEMU did not connect its network card", fmt.Errorf("qemu: connect network: %w", err))
	}
	// exited waits for the serving goroutine, so it must not be started
	// once exited runs.
	m.mu.Lock()
	exiting = m.exiting
	if !exiting {
		m.serving.Go(func() { _ = m.network.ServeQEMU(context.Background(), netConn) })
	}
	m.mu.Unlock()
	if exiting {
		_ = netConn.Close()
		return errExited
	}

	accel, err := queryAccelerator(ctx, qmp)
	if err != nil {
		return stepError(ctx, "QEMU did not answer query-accelerators", err)
	}
	m.mu.Lock()
	m.accel = accel
	m.mu.Unlock()
	return nil
}

// stepError returns the error of a step of connect that failed with err:
// if the step ran out of time, an error that names the step.
func stepError(ctx context.Context, step string, err error) error {
	if errors.Is(context.Cause(ctx), errStartTimeout) {
		return fmt.Errorf("qemu: start: %s within %v: %w", step, startTimeout, errStartTimeout)
	}
	return startError(ctx, err)
}

// startError returns errExited instead of err if QEMU exited.
func startError(ctx context.Context, err error) error {
	if errors.Is(context.Cause(ctx), errExited) {
		return errExited
	}
	return err
}

// queryAccelerator returns the accelerator QEMU uses, such as "whpx" or
// "tcg". It returns "" if QEMU cannot tell (query-accelerators is new in
// QEMU 10.2).
func queryAccelerator(ctx context.Context, qmp *qmpClient) (string, error) {
	var info struct {
		Enabled string `json:"enabled"`
	}
	err := qmp.execute(ctx, "query-accelerators", nil, &info)
	if qerr := (*qmpError)(nil); errors.As(err, &qerr) && qerr.Class == "CommandNotFound" {
		return "", nil
	}
	return info.Enabled, err
}

// Accelerator returns the accelerator that QEMU uses, "whpx" or "tcg", once
// Start has returned successfully. QEMU falls back to TCG, which is much
// slower, when WHPX is not available. It returns "" if QEMU did not report
// it.
func (m *Machine) Accelerator() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.accel
}

// Stop shuts the virtual machine down. It asks the guest to power off and
// waits for QEMU to exit until ctx ends, repeating the request every 10
// seconds in case the guest missed it, as it does while it reboots; then it
// tells QEMU to quit and, if QEMU has not exited after a few seconds
// either, kills it. A start in
// progress is cancelled instead. Stop returns once QEMU has exited and the
// machine is cleaned up. Stopping a machine that is not running is not an
// error.
func (m *Machine) Stop(ctx context.Context) error {
	m.mu.Lock()
	if !m.started {
		m.mu.Unlock()
		return nil
	}
	m.stopped = true
	qmp, cancelStart := m.qmp, m.cancelStart
	m.mu.Unlock()
	select {
	case <-m.done:
		return nil
	default:
	}
	if cancelStart != nil || qmp == nil {
		// Start is in progress; it kills QEMU when it sees the stop.
		if cancelStart != nil {
			cancelStart(errStopped)
		}
		<-m.done
		return nil
	}

	// The commands have time limits of their own: only the wait for the
	// guest is bound to ctx, so that QEMU is asked to shut down cleanly even
	// when ctx has ended already. A failed powerdown is not fatal: the next
	// one or quit follows.
	powerdown := func() {
		powerdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commandTimeout)
		defer cancel()
		_ = qmp.execute(powerdownCtx, "system_powerdown", nil, nil)
	}
	powerdown()
	ticker := time.NewTicker(powerdownInterval)
	defer ticker.Stop()
wait:
	for {
		select {
		case <-m.done:
			return nil
		case <-ctx.Done():
			break wait
		case <-ticker.C:
			powerdown()
		}
	}

	// QEMU may exit before it replies to quit.
	quitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), quitTimeout)
	defer cancel()
	_ = qmp.execute(quitCtx, "quit", nil, nil)
	select {
	case <-m.done:
		return nil
	case <-quitCtx.Done():
	}

	if err := m.killQEMU(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("qemu: kill: %w", err)
	}
	<-m.done
	return nil
}

// Wait waits for QEMU to exit. It returns nil if QEMU exited because the
// guest powered off or because of Stop, and an error otherwise.
func (m *Machine) Wait() error {
	m.mu.Lock()
	started := m.started
	m.mu.Unlock()
	if !started {
		return errNotStarted
	}
	<-m.done
	return m.exitErr
}

// DialGuest connects to a TCP port of the guest through the virtual
// network. The host does not listen on any port for it.
func (m *Machine) DialGuest(ctx context.Context, port uint16) (net.Conn, error) {
	m.mu.Lock()
	network := m.network
	m.mu.Unlock()
	if network == nil {
		return nil, errNotStarted
	}
	return network.DialGuest(ctx, port)
}

// Done returns a channel that is closed when QEMU has exited and the
// resources of the machine are released.
func (m *Machine) Done() <-chan struct{} {
	return m.done
}

// killQEMU kills QEMU unless it has been killed already.
func (m *Machine) killQEMU() error {
	m.mu.Lock()
	kill := m.kill
	m.mu.Unlock()
	var err error
	m.killOnce.Do(func() { err = kill() })
	return err
}

// exited releases the resources of the machine after QEMU has exited with
// waitErr, the result of waiting for the process, or after a start that
// failed before QEMU was started. It is called once.
func (m *Machine) exited(waitErr error) {
	m.mu.Lock()
	m.exiting = true
	startDone := m.startDone
	m.mu.Unlock()
	close(m.processExited)
	if startDone != nil {
		// A start in progress gives up once it sees processExited.
		<-startDone
	}
	m.mu.Lock()
	qmp, network, stopped, starting, startErr := m.qmp, m.network, m.stopped, m.starting, m.startErr
	m.mu.Unlock()
	if qmp != nil {
		_ = qmp.close()
	}
	if network != nil {
		// Close disconnects QEMU's network connection, which ends the
		// goroutine serving it.
		_ = network.Close()
	}
	m.serving.Wait()
	switch {
	case startErr != nil:
		m.exitErr = startErr
	case starting && !stopped:
		// Start returns this error too.
		if waitErr == nil {
			waitErr = errors.New("exit status 0")
		}
		m.exitErr = fmt.Errorf("%w: %v (see %s)", errExited, waitErr, m.cfg.ErrorLog)
	case waitErr != nil && !stopped:
		m.exitErr = fmt.Errorf("qemu: exited unexpectedly: %w (see %s)", waitErr, m.cfg.ErrorLog)
	}
	close(m.done)
}
