package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/CagoDev/cago/internal/api"
	"github.com/CagoDev/cago/internal/guestssh"
	"github.com/CagoDev/cago/internal/mount"
	"github.com/CagoDev/cago/internal/platform"
	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
	"golang.org/x/crypto/ssh"
)

// Config describes the virtual machine an agent runs and how it serves it.
type Config struct {
	// Name is the virtual machine's name.
	Name vm.Name
	// Store is the data directory. The agent records the runtime state of
	// the virtual machine in it.
	Store *store.Store
	// Machine is the virtual machine, not yet started.
	Machine Machine
	// Listener is where the agent serves the api, in production a named
	// pipe. Run closes it.
	Listener net.Listener
	// PrivateKey is the private key of the guest user, as an OpenSSH PEM
	// block.
	PrivateKey []byte
	// HostKey is the guest's recorded SSH host key, as an authorized_keys
	// line. The guest must present exactly this key.
	HostKey []byte
	// PID is the process ID of the agent, recorded in the runtime state and
	// reported by Status.
	PID int
	// Logger receives the agent's log. Nil discards it.
	Logger *slog.Logger
	// Prepare, if not nil, is called with Run's context once Run holds the
	// virtual machine's lock and before anything else: before the api is
	// served, before the virtual machine is starting and before the
	// machine is started. It does the work that must happen under the
	// lock, such as checking the runtime and growing the disk. If it fails,
	// Run records the error in the store, with the virtual machine stopped,
	// and returns it.
	Prepare func(ctx context.Context) error

	// SSHTimeout bounds the wait for the guest's SSH server after the
	// machine has started. Zero means DefaultSSHTimeout.
	SSHTimeout time.Duration
	// CloudInitTimeout bounds the wait for cloud-init to finish once SSH is
	// reachable; the first boot installs packages. Zero means
	// DefaultCloudInitTimeout.
	CloudInitTimeout time.Duration
	// StopTimeout bounds stopping: first the mounts, which get at most half
	// of it, then the shutdown of the machine. If the machine has not exited
	// by then, Run gives up waiting and returns an error; the caller ends
	// the machine with the agent process (in production, through the job
	// object that QEMU belongs to). Zero means DefaultStopTimeout.
	StopTimeout time.Duration

	// startMount starts a mount; nil means mount.Start. Tests replace it
	// to hold mount starts.
	startMount func(ctx context.Context, client *ssh.Client, hostDir, guestDir string) (*mount.Mount, error)
}

// DefaultSSHTimeout is the default of Config.SSHTimeout.
const DefaultSSHTimeout = 5 * time.Minute

// DefaultCloudInitTimeout is the default of Config.CloudInitTimeout.
const DefaultCloudInitTimeout = 15 * time.Minute

// DefaultStopTimeout is the default of Config.StopTimeout.
const DefaultStopTimeout = time.Minute

// Timing of the wait for the guest's SSH server.
const (
	// sshAttemptTimeout bounds one attempt to connect and log in.
	sshAttemptTimeout = 30 * time.Second
	// sshRetryInterval is the pause between attempts.
	sshRetryInterval = time.Second
)

// validate reports a configuration that lacks what Run needs.
func (cfg Config) validate() error {
	switch {
	case cfg.Name.IsZero():
		return errors.New("agent: no virtual machine name")
	case cfg.Store == nil:
		return errors.New("agent: no store")
	case cfg.Machine == nil:
		return errors.New("agent: no machine")
	case len(cfg.PrivateKey) == 0:
		return errors.New("agent: no SSH private key")
	case len(cfg.HostKey) == 0:
		return errors.New("agent: no recorded SSH host key")
	}
	return nil
}

// withDefaults returns cfg with zero values replaced by their defaults.
func (cfg Config) withDefaults() Config {
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.SSHTimeout == 0 {
		cfg.SSHTimeout = DefaultSSHTimeout
	}
	if cfg.CloudInitTimeout == 0 {
		cfg.CloudInitTimeout = DefaultCloudInitTimeout
	}
	if cfg.StopTimeout == 0 {
		cfg.StopTimeout = DefaultStopTimeout
	}
	if cfg.startMount == nil {
		cfg.startMount = mount.Start
	}
	return cfg
}

// shutdownGrace is how long requests in flight may take to finish once the
// virtual machine has stopped.
const shutdownGrace = 5 * time.Second

// readHeaderTimeout bounds how long a client may take to send a request's
// header, so that a client that connects and sends nothing does not hold a
// connection forever.
const readHeaderTimeout = 10 * time.Second

// watchBuffer is how many events a watcher may fall behind before its
// stream is ended.
const watchBuffer = 64

// agent is one run of Run. It implements api.Backend.
type agent struct {
	cfg Config
	log *slog.Logger
	hub *hub

	// stopCtx is cancelled, by requestStop, once a stop has been requested.
	stopCtx     context.Context
	requestStop context.CancelFunc

	// mountCtx is the context of every mount; stopMounting ends them.
	mountCtx     context.Context
	stopMounting context.CancelFunc
	mounting     sync.WaitGroup // goroutines of mounts

	reconnect sync.Mutex     // serialises reconnecting in sshClient
	watching  sync.WaitGroup // goroutines watching SSH connections

	mu          sync.Mutex
	tearingDown bool // see beginTeardown
	final       bool // Run has let go of the virtual machine; see Run
	state       vm.State
	// lastErr describes why the virtual machine failed. It is kept until the
	// next start, also once the virtual machine has stopped.
	lastErr string
	// unreported is the part of lastErr that no state change has carried
	// yet; the final one does.
	unreported string
	ssh        *guestConn // the agent's own connection to the guest, or nil
	// mounts are the active mounts by host directory, as first requested.
	mounts map[string]*mount.Mount
	// pending are the mounts being started, by host directory.
	pending map[string]*mountCall
}

// Run runs the virtual machine of cfg until it has stopped, serving the api
// on cfg.Listener from the start, so that clients can follow the boot.
//
// Only one agent runs a virtual machine at a time: if another holds the
// virtual machine's lock (the store's VMPaths(name).Lock), Run returns an
// error wrapping platform.ErrLocked. Holding the lock, Run calls
// Config.Prepare, then serves the api and starts the virtual machine. The state is recorded in the store on every
// change. Cancelling ctx stops the virtual machine, as a client's Stop does.
//
// Run returns nil once the virtual machine has stopped cleanly, because a
// stop was requested (whatever the machine did after that, such as a start
// that the stop cancelled) or the guest powered off after it was ready, and
// otherwise the error that ended it, for example a failed boot, a guest that
// shut down during boot, a crash or a shutdown that took longer than
// Config.StopTimeout. That error is also recorded in the store, with the
// stopped state, until the next start. Run closes cfg.Listener in any case.
func Run(ctx context.Context, cfg Config) error {
	if cfg.Listener == nil {
		return errors.New("agent: no listener")
	}
	defer cfg.Listener.Close()
	if err := cfg.validate(); err != nil {
		return err
	}
	unlock, err := lock(cfg.Store, cfg.Name)
	if err != nil {
		return err
	}
	defer unlock()
	if cfg.Prepare != nil {
		if err := cfg.Prepare(ctx); err != nil {
			err = fmt.Errorf("prepare virtual machine %s: %w", cfg.Name, err)
			if saveErr := cfg.Store.SaveState(cfg.Name, store.State{State: vm.Stopped, Error: err.Error()}); saveErr != nil {
				err = fmt.Errorf("%w; %w", err, saveErr)
			}
			return err
		}
	}

	cfg = cfg.withDefaults()
	a := &agent{cfg: cfg, log: cfg.Logger, hub: newHub(watchBuffer), mounts: make(map[string]*mount.Mount), pending: make(map[string]*mountCall)}
	a.stopCtx, a.requestStop = context.WithCancel(context.Background())
	a.mountCtx, a.stopMounting = context.WithCancel(context.Background())
	defer a.requestStop()
	// Starting before serving: every request sees a virtual machine that is
	// starting or later, so a stop is never taken for one before the start.
	a.apply(vm.StartRequested())

	srv := &http.Server{
		Handler:           api.NewHandler(a),
		ReadHeaderTimeout: readHeaderTimeout,
		ErrorLog:          slog.NewLogLogger(cfg.Logger.Handler(), slog.LevelWarn),
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = srv.Serve(cfg.Listener)
	}()

	// Cancelling ctx requests a stop, like a client does.
	stopOnCancel := context.AfterFunc(ctx, func() { _ = a.Stop(context.Background()) })

	result := a.run()
	if err := a.teardown(); err != nil {
		a.recordError(err)
		if result == nil {
			result = err
		}
	}
	stopOnCancel()

	// The order of the end matters to clients:
	//  1. The final state change reaches the watchers; state.json still
	//     names this agent, which holds the virtual machine.
	//  2. The event streams end and the server stops, after requests in
	//     flight have had a moment to finish.
	//  3. state.json records the stopped virtual machine, without an agent.
	//  4. The lock is released (by the deferred unlock), so another agent
	//     may start. Recording the state after the release instead could
	//     overwrite the state of an agent that has started meanwhile.
	a.apply(vm.Exited())
	a.hub.close()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		_ = srv.Close()
	}
	<-served
	a.mu.Lock()
	a.final = true
	a.saveStateLocked()
	a.mu.Unlock()
	return result
}

// connLostError is a boot failure that may mean that the machine is
// exiting: the connection to the guest dropped, or cloud-init was killed, as
// programs are when the guest shuts down.
type connLostError struct{ err error }

func (e *connLostError) Error() string { return e.err.Error() }
func (e *connLostError) Unwrap() error { return e.err }

// exitGrace is how long a failed boot waits for the machine to report that it
// exited, which would explain the failure.
const exitGrace = 2 * time.Second

// errShutDownDuringBoot is the failure of a guest that shut down by itself
// before it was ready.
var errShutDownDuringBoot = errors.New("the guest shut down during boot")

// run boots the virtual machine and keeps it running until a stop is
// requested, the boot fails or the machine exits by itself. It returns why
// the virtual machine is ending: nil for a requested stop or a clean
// shutdown of the guest, otherwise the failure. It applies the failure, and
// if the machine has exited also Exited, so that from then on the virtual
// machine is no longer running. Either way, it marks the agent as tearing
// down before it returns.
func (a *agent) run() error {
	defer a.beginTeardown()
	m := a.cfg.Machine
	bootCtx, cancelBoot := context.WithCancel(a.stopCtx)
	defer cancelBoot()
	go func() {
		select {
		case <-m.Done():
			cancelBoot()
		case <-bootCtx.Done():
		}
	}()

	client, err := a.boot(bootCtx)
	ready := false
	if err == nil {
		if a.setClient(client) != nil {
			a.apply(vm.Ready())
			ready = true
		}
		select {
		case <-a.stopCtx.Done():
		case <-m.Done():
		}
	} else if lost := (*connLostError)(nil); errors.As(err, &lost) && a.stopCtx.Err() == nil {
		// A boot whose connection dropped often means that the machine is
		// going down; its exit then explains the failure better than the
		// connection error does. Until then, the boot has failed, also if
		// a stop comes meanwhile.
		a.recordError(err)
		exit := time.NewTimer(exitGrace)
		select {
		case <-m.Done():
		case <-exit.C:
		case <-a.stopCtx.Done():
			exit.Stop()
			return err
		}
		exit.Stop()
	}
	if a.stopCtx.Err() != nil {
		// A stop was requested: whatever the machine did since, for example
		// a start that the stop cancelled, is the stop's doing.
		return nil
	}
	select {
	case <-m.Done():
		// The machine ended by itself; this also explains a failed boot.
		err := m.Wait()
		if err == nil && !ready {
			err = errShutDownDuringBoot
		}
		if err != nil {
			a.apply(vm.Failed(err))
		}
		a.apply(vm.Exited())
		return err
	default:
	}
	a.apply(vm.Failed(err))
	return err
}

// beginTeardown marks the agent as tearing down: from now on it accepts no
// new work (mounts, SSH connections, reconnects), so that teardown can wait
// for the work in progress.
func (a *agent) beginTeardown() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.tearingDown = true
}

// teardown stops everything that uses the machine, then the machine, and
// returns an error if the machine did not exit within Config.StopTimeout.
// The mounts get at most half of that time to end: a mount stuck, for
// example, in a host file operation must not keep the guest running.
func (a *agent) teardown() error {
	ctx, cancel := context.WithTimeout(context.Background(), a.cfg.StopTimeout)
	defer cancel()
	// Closing the connection right away also ends mounts whose sessions
	// would otherwise wait for a guest that no longer answers.
	a.stopMounting()
	a.mu.Lock()
	client := a.ssh
	a.ssh = nil
	a.mu.Unlock()
	if client != nil {
		client.Close()
	}
	if !waitTimeout(&a.mounting, a.cfg.StopTimeout/2) {
		a.log.Warn("mounts did not end in time; stopping the virtual machine anyway")
	}
	a.watching.Wait()
	if err := a.cfg.Machine.Stop(ctx); err != nil {
		a.log.Error("stop the virtual machine", "err", err)
		return fmt.Errorf("stop the virtual machine: %w", err)
	}
	return nil
}

// waitTimeout waits for wg, at most d, and reports whether it is done.
func waitTimeout(wg *sync.WaitGroup, d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// lock takes the lock that allows one agent per virtual machine, the
// store's VMPaths(name).Lock.
func lock(st *store.Store, name vm.Name) (unlock func() error, err error) {
	if err := os.MkdirAll(st.RunDir(), 0o755); err != nil {
		return nil, fmt.Errorf("agent for %s: %w", name, err)
	}
	unlock, err = platform.TryLock(st.VMPaths(name).Lock)
	if err != nil {
		return nil, fmt.Errorf("agent for %s: %w", name, err)
	}
	return unlock, nil
}

// boot starts the machine and waits until the guest is ready.
func (a *agent) boot(ctx context.Context) (*guestssh.Client, error) {
	a.progress(vm.StageStartingVM)
	if err := a.cfg.Machine.Start(ctx); err != nil {
		return nil, err
	}
	a.progress(vm.StageWaitingForSSH)
	client, err := a.waitSSH(ctx)
	if err != nil {
		return nil, err
	}
	a.progress(vm.StageProvisioning)
	if err := a.waitCloudInit(ctx, client); err != nil {
		client.Close()
		return nil, err
	}
	return client, nil
}

// waitCloudInit waits until cloud-init has finished in the guest, at most
// Config.CloudInitTimeout. Exit status 2 means that cloud-init finished with
// recoverable errors: the guest is usable, so that is only logged.
func (a *agent) waitCloudInit(ctx context.Context, client *guestssh.Client) error {
	ctx, cancel := context.WithTimeout(ctx, a.cfg.CloudInitTimeout)
	defer cancel()
	var out tailBuffer
	status, err := client.Exec(ctx, "cloud-init status --wait", guestssh.Options{Stdout: &out, Stderr: &out})
	switch {
	case err != nil && ctx.Err() == nil:
		return &connLostError{fmt.Errorf("wait for cloud-init: %w", err)}
	case err != nil:
		return fmt.Errorf("wait for cloud-init: %w", err)
	case status.Code == 0:
		return nil
	case status.Code == 2:
		a.log.Warn("cloud-init finished with recoverable errors", "output", out.String())
		return nil
	case status.Signal != "" || status.Code > 128:
		// Killed, as programs are when the guest shuts down.
		return &connLostError{fmt.Errorf("cloud-init was killed (exit status %d): %s", status.Code, out.String())}
	}
	return fmt.Errorf("cloud-init failed with exit status %d: %s", status.Code, out.String())
}

// waitSSH connects to the guest's SSH server, retrying while the guest
// boots, until Config.SSHTimeout has passed. Any failure to connect or log in
// is retried, except a host key that differs from the recorded one: a guest
// presenting another key may be an impostor.
func (a *agent) waitSSH(ctx context.Context) (*guestssh.Client, error) {
	ctx, cancel := context.WithTimeout(ctx, a.cfg.SSHTimeout)
	defer cancel()
	for {
		client, err := a.connect(ctx)
		if err == nil {
			return client, nil
		}
		if errors.Is(err, guestssh.ErrHostKeyMismatch) || errors.Is(err, guestssh.ErrNoKnownHostKey) {
			return nil, fmt.Errorf("connect to the guest: %w", err)
		}
		a.log.Debug("guest SSH server not ready", "err", err)
		retry := time.NewTimer(sshRetryInterval)
		select {
		case <-retry.C:
		case <-ctx.Done():
			retry.Stop()
			return nil, fmt.Errorf("guest SSH server not ready after %v: %w", a.cfg.SSHTimeout, err)
		}
	}
}

// connect makes one attempt to connect to the guest's SSH server and log in.
func (a *agent) connect(ctx context.Context) (*guestssh.Client, error) {
	ctx, cancel := context.WithTimeout(ctx, sshAttemptTimeout)
	defer cancel()
	conn, err := a.cfg.Machine.DialGuest(ctx, 22)
	if err != nil {
		return nil, err
	}
	return guestssh.Connect(ctx, conn, guestssh.Config{PrivateKey: a.cfg.PrivateKey, KnownHostKey: a.cfg.HostKey})
}

// progress publishes that the boot has reached stage.
// Nothing is published once the virtual machine has stopped starting.
func (a *agent) progress(stage vm.Stage) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state != vm.Starting {
		return
	}
	a.log.Info("boot", "stage", stage)
	a.hub.publish(vm.Progress{Stage: stage})
}

// apply feeds in to the state machine, records the new state and publishes
// the resulting events.
func (a *agent) apply(in vm.Input) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.applyLocked(in)
}

// applyLocked is apply with a.mu held.
func (a *agent) applyLocked(in vm.Input) {
	next, events, err := a.state.Apply(in)
	if err != nil {
		a.log.Error("state machine", "err", err)
		return
	}
	if next == a.state {
		return
	}
	a.state = next
	if next == vm.Starting {
		a.lastErr = ""
	}
	for i, ev := range events {
		if sc, ok := ev.(vm.StateChanged); ok {
			if next == vm.Stopped {
				// Errors without a state change of their own, such as one
				// while stopping, are reported with the final state.
				if sc.Error == "" {
					sc.Error = a.unreported
					events[i] = sc
				}
				a.unreported = ""
			}
			if sc.Error != "" {
				// It replaces what was recorded before.
				a.unreported = ""
				a.lastErr = sc.Error
			}
			if sc.Error != "" {
				a.log.Error("state changed", "from", sc.From, "to", sc.To, "err", sc.Error)
			} else {
				a.log.Info("state changed", "from", sc.From, "to", sc.To)
			}
		}
	}
	a.saveStateLocked()
	a.hub.publish(events...)
}

// recordError adds err, which happened without a state change, for example
// while stopping, to the recorded failure.
func (a *agent) recordError(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lastErr == "" {
		a.lastErr = err.Error()
	} else {
		a.lastErr += "; " + err.Error()
	}
	if a.unreported == "" {
		a.unreported = err.Error()
	} else {
		a.unreported += "; " + err.Error()
	}
	a.saveStateLocked()
}

// saveStateLocked records the current state in the store. a.mu must be
// held.
func (a *agent) saveStateLocked() {
	// A stopped virtual machine has no agent. Until it has let go of the
	// virtual machine, this agent records the state before (see Run).
	if a.state == vm.Stopped && !a.final {
		return
	}
	pid := a.cfg.PID
	if a.state == vm.Stopped {
		pid = 0
	}
	st := store.State{State: a.state, PID: pid, Error: a.lastErr}
	if err := a.cfg.Store.SaveState(a.cfg.Name, st); err != nil {
		a.log.Error("record state", "err", err)
	}
}

// Status implements api.Backend.
func (a *agent) Status() api.Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	return api.Status{State: a.state, Error: a.lastErr, PID: a.cfg.PID}
}

// Watch implements api.Backend.
func (a *agent) Watch(ctx context.Context) (vm.State, <-chan vm.Event) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state, a.hub.subscribe(ctx)
}

// Stop implements api.Backend. It always accepts the request: while the
// virtual machine is starting or running it starts stopping it, and
// otherwise it is stopping or stopped already. Run then stops the virtual
// machine.
func (a *agent) Stop(context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state == vm.Starting || a.state == vm.Running {
		a.applyLocked(vm.StopRequested())
	}
	a.requestStop()
	return nil
}

// DialSSH implements api.Backend.
func (a *agent) DialSSH(ctx context.Context) (net.Conn, error) {
	if err := a.checkRunning(); err != nil {
		return nil, fmt.Errorf("connect to the guest's SSH server: %w", err)
	}
	return a.cfg.Machine.DialGuest(ctx, 22)
}

// checkRunning returns an error wrapping api.ErrNotRunning unless the
// virtual machine is running.
func (a *agent) checkRunning() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.checkRunningLocked()
}

// checkRunningLocked is checkRunning with a.mu held.
func (a *agent) checkRunningLocked() error {
	switch {
	case a.state != vm.Running:
		return fmt.Errorf("%w (it is %v)", api.ErrNotRunning, a.state)
	case a.tearingDown:
		return fmt.Errorf("%w (it is shutting down)", api.ErrNotRunning)
	}
	return nil
}
