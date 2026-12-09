package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/api"
	"github.com/CagoDev/cago/internal/guestssh"
	"github.com/CagoDev/cago/internal/l10n"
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

	// Spec is the specification of the virtual machine, as in its vm.yaml.
	// Hooks receive it in CAGO_VM_CPUS, CAGO_VM_MEMORY and CAGO_VM_DISK
	// (hooks.md §7); the machine itself is configured by Machine.
	Spec vm.Spec
	// HostEnv is the environment of the agent process, as "NAME=value"
	// entries. Host hooks run with it and the CAGO_ variables of hooks.md
	// §7, which replace entries of the same name. The agent does not read
	// its own environment, so that tests can give it one.
	HostEnv []string
	// Executable is the absolute path of cago.exe, which host hooks receive
	// in CAGO_EXE to call cago -d.
	Executable string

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
	// object that QEMU belongs to). Zero means DefaultStopTimeout. The
	// pre-stop hooks before and the post-stop hooks after have budgets of
	// their own, vm.StopHookBudget each (hooks.md §8).
	StopTimeout time.Duration

	// startMount starts a mount; nil means mount.Start. Tests replace it
	// to hold mount starts.
	startMount func(ctx context.Context, client *ssh.Client, hostDir, guestDir string) (*mount.Mount, error)
	// runHost runs the process of a host hook and returns its exit status
	// and, if not nil, what the hook left running, which the agent closes
	// once the virtual machine has stopped; nil means runProcess. It must
	// end the process, and everything it has started in its job, once ctx
	// ends, and then return ctx's error, with leftovers also then if
	// something outside the job remains; any other error means that the
	// process could not be started. Tests in synctest bubbles, which cannot
	// wait for real processes, replace it.
	runHost func(ctx context.Context, cmd hostCommand) (status int, leftovers io.Closer, err error)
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
	if cfg.runHost == nil {
		cfg.runHost = runProcess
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

	// hooks are the hooks of the virtual machine, read once Prepare has
	// succeeded; firstBoot reports whether its first-boot marker was
	// pending then (hooks.md §3).
	hooks     vm.Hooks
	firstBoot bool

	// readyCtx is the context of the ready hooks; stopReady, called when
	// teardown begins, ends them.
	readyCtx   context.Context
	stopReady  context.CancelFunc
	readyHooks sync.WaitGroup // goroutine of the ready hooks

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
	// lastErr is why the virtual machine failed, or nil. It is kept until
	// the next start, also once the virtual machine has stopped. Several
	// failures are combined with errors.Join.
	lastErr error
	// unreported is the part of lastErr that no state change has carried
	// yet, or nil; the final one does.
	unreported error
	ssh        *guestConn // the agent's own connection to the guest, or nil
	// leftovers are what host hooks left running, ended once the virtual
	// machine has stopped.
	leftovers []io.Closer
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
// Config.Prepare and reads the hooks of the virtual machine (hooks.md), then
// serves the api and starts the virtual machine, running the hooks at their
// points. The state is recorded in the store on every change. Cancelling ctx
// stops the virtual machine, as a client's Stop does.
//
// Run returns nil once the virtual machine has stopped cleanly, because a
// stop was requested (whatever the machine did after that, such as a start
// that the stop cancelled) or the guest powered off after it was ready, and
// otherwise the error that ended it, for example a failed boot (a hook that
// blocked the start among them), a guest that shut down during boot, a crash
// or a shutdown that took longer than Config.StopTimeout. A failure to read
// the hooks is handled as one of Prepare. That error is also recorded in the
// store, with the stopped state, until the next start. Run closes
// cfg.Listener in any case.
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
			return failPreparing(cfg, err)
		}
	}
	// The hooks are read on every start, so that changes take effect at the
	// next one (hooks.md §4); whether this is the first boot is decided
	// once, here, so that every hook of this run sees the same answer.
	hooks, err := cfg.Store.LoadHooks(cfg.Name)
	if err != nil {
		return failPreparing(cfg, err)
	}
	firstBoot, err := cfg.Store.FirstBootPending(cfg.Name)
	if err != nil {
		return failPreparing(cfg, err)
	}

	cfg = cfg.withDefaults()
	a := &agent{
		cfg: cfg, log: cfg.Logger, hub: newHub(watchBuffer),
		hooks: hooks, firstBoot: firstBoot,
		mounts: make(map[string]*mount.Mount), pending: make(map[string]*mountCall),
	}
	a.stopCtx, a.requestStop = context.WithCancel(context.Background())
	a.mountCtx, a.stopMounting = context.WithCancel(context.Background())
	a.readyCtx, a.stopReady = context.WithCancel(context.Background())
	defer a.requestStop()
	defer a.stopReady()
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

	end, result := a.run()
	if err := a.teardown(end.preStop); err != nil {
		a.recordError(err)
		if result == nil {
			result = err
		}
	}
	stopOnCancel()

	// The order of the end matters to clients:
	//  0. The post-stop hooks run once the machine has exited, or teardown
	//     has given up on it, whatever the reason, while the virtual
	//     machine is still stopping and this agent still holds its lock,
	//     so that they never overlap with the next start (hooks.md §2).
	//     Then what host hooks left running ends (hooks.md §5).
	//  1. The final state change reaches the watchers; state.json still
	//     names this agent, which holds the virtual machine.
	//  2. The event streams end and the server stops, after requests in
	//     flight have had a moment to finish.
	//  3. state.json records the stopped virtual machine, without an agent.
	//  4. The lock is released (by the deferred unlock), so another agent
	//     may start. Recording the state after the release instead could
	//     overwrite the state of an agent that has started meanwhile.
	a.runStopHooks(vm.HookPostStop, postStopEnv(result, end.requested)...)
	a.endLeftovers()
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

// failPreparing records err, a failure of the preparation under the lock
// (Config.Prepare, or reading the hooks), in the store, with the virtual
// machine stopped, and returns it: the virtual machine never started.
func failPreparing(cfg Config, err error) error {
	err = l10n.Wrap(err, msgPrepare, l10n.Data{"Name": cfg.Name.String()})
	if saveErr := cfg.Store.SaveState(cfg.Name, store.State{State: vm.Stopped, Err: err}); saveErr != nil {
		err = fmt.Errorf("%w; %w", err, saveErr)
	}
	return err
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
var errShutDownDuringBoot = l10n.NewError(msgShutDownDuringBoot, nil)

// The failures of the virtual machine that the agent reports to clients and
// records in the runtime state.
var (
	msgPrepare = &i18n.Message{
		ID:          "agent.prepare",
		Description: "Error: the work before starting the virtual machine Name, such as checking QEMU and growing the disk, failed. The reason follows after a colon.",
		Other:       "prepare virtual machine {{.Name}}",
	}
	msgShutDownDuringBoot = &i18n.Message{
		ID:          "agent.guestShutDown",
		Description: "Error: the system in the virtual machine shut down by itself before it was ready.",
		Other:       "the guest shut down during boot",
	}
	msgWaitCloudInit = &i18n.Message{
		ID:          "agent.waitCloudInit",
		Description: "Error: waiting for cloud-init, which sets up the virtual machine on its first boot, failed. The reason follows after a colon.",
		Other:       "wait for cloud-init",
	}
	msgCloudInitKilled = &i18n.Message{
		ID:          "agent.cloudInitKilled",
		Description: "Error: cloud-init in the virtual machine was killed, as when the system shuts down. Status is the exit status, a number; Output is the end of what cloud-init printed, possibly several lines.",
		Other:       "cloud-init was killed (exit status {{.Status}}): {{.Output}}",
	}
	msgCloudInitFailed = &i18n.Message{
		ID:          "agent.cloudInitFailed",
		Description: "Error: cloud-init in the virtual machine failed. Status is the exit status, a number; Output is the end of what cloud-init printed, possibly several lines.",
		Other:       "cloud-init failed with exit status {{.Status}}: {{.Output}}",
	}
	msgConnectGuest = &i18n.Message{
		ID:          "agent.connectGuest",
		Description: "Error: the agent could not connect to the system in the virtual machine. The reason follows after a colon.",
		Other:       "connect to the guest",
	}
	msgSSHNotReady = &i18n.Message{
		ID:          "agent.sshNotReady",
		Description: "Error: the SSH server in the virtual machine did not answer within Timeout, a Go duration such as 5m0s. The last reason follows after a colon.",
		Other:       "guest SSH server not ready after {{.Timeout}}",
	}
	msgStopMachine = &i18n.Message{
		ID:          "agent.stopMachine",
		Description: "Error: stopping the virtual machine failed. The reason follows after a colon.",
		Other:       "stop the virtual machine",
	}
	msgAgentFor = &i18n.Message{
		ID:          "agent.agentFor",
		Description: "Error: the background process for the virtual machine Name could not take charge of it, for example because another one runs it. The reason follows after a colon.",
		Other:       "agent for {{.Name}}",
	}
	msgConnectSSHServer = &i18n.Message{
		ID:          "agent.connectSSHServer",
		Description: "Error: a connection to the SSH server in the virtual machine could not be made. The reason follows after a colon.",
		Other:       "connect to the guest's SSH server",
	}
	msgNotRunningState = &i18n.Message{
		ID:          "agent.notRunningState",
		Description: "Error: an operation needs a running virtual machine. State is the state the virtual machine is in, as a fixed English word: stopped, starting or stopping.",
		Other:       "virtual machine is not running (it is {{.State}})",
	}
	msgShuttingDown = &i18n.Message{
		ID:          "agent.shuttingDown",
		Description: "Error: an operation needs a running virtual machine, and the virtual machine is shutting down.",
		Other:       "virtual machine is not running (it is shutting down)",
	}
	msgMount = &i18n.Message{
		ID:          "agent.mount",
		Description: "Error: the host directory Dir, a Windows path, could not be made available in the virtual machine. The reason follows after a colon.",
		Other:       "mount {{.Dir}}",
	}
	msgMountNotReady = &i18n.Message{
		ID:          "agent.mountNotReady",
		Description: "Error: making a host directory available in the virtual machine took longer than Timeout, a Go duration such as 1m0s.",
		Other:       "the mount was not ready within {{.Timeout}}",
	}
)

// run boots the virtual machine and keeps it running until a stop is
// requested, the boot fails or the machine exits by itself. It returns why
// the virtual machine is ending: nil for a requested stop or a clean
// shutdown of the guest, otherwise the failure, and how it ended, for the
// stop hooks. It applies the failure, and if the machine has exited also
// Exited, so that from then on the virtual machine is no longer running;
// with post-stop hooks, the virtual machine is stopping instead until they
// have run (see machineExited). Either way, it marks the agent as tearing
// down before it returns.
func (a *agent) run() (ending, error) {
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
			a.startReadyHooks()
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
			return ending{}, err
		}
		exit.Stop()
	}
	if a.stopCtx.Err() != nil {
		// A stop was requested: whatever the machine did since, for example
		// a start that the stop cancelled, is the stop's doing. The pre-stop
		// hooks run only for a virtual machine that was running and still
		// is (hooks.md §2).
		end := ending{requested: true}
		select {
		case <-m.Done():
		default:
			end.preStop = ready
		}
		return end, nil
	}
	select {
	case <-m.Done():
		// The machine ended by itself; this also explains a failed boot.
		err := m.Wait()
		if err == nil && !ready {
			err = errShutDownDuringBoot
		}
		a.machineExited(err)
		return ending{}, err
	default:
	}
	a.apply(vm.Failed(err))
	return ending{}, err
}

// ending is how run ended, as far as the stop hooks are concerned.
type ending struct {
	// requested reports that the virtual machine ends because a stop was
	// requested.
	requested bool
	// preStop reports that the pre-stop hooks are to run: the stop was
	// requested while the virtual machine was running.
	preStop bool
}

// machineExited records that the machine has exited by itself, with err,
// the failure, or nil for a clean shutdown of a guest that was ready. The
// virtual machine is then stopped at once, unless post-stop hooks are still
// to run: until they have, it is stopping (Run applies Exited after them).
func (a *agent) machineExited(err error) {
	postStop := len(a.hooks.At(vm.HookPostStop)) > 0
	switch {
	case err != nil:
		a.apply(vm.Failed(err))
	case postStop:
		// The transition of a stop, without one having been requested.
		a.apply(vm.StopRequested())
	}
	if !postStop {
		a.apply(vm.Exited())
	}
}

// postStopEnv returns the variables that only post-stop hooks have
// (hooks.md §7), for a virtual machine that ended with result, the error
// Run returns, after a stop if requested. Every failure, also one of the
// shutdown after a requested stop, is reported as failed, so that
// CAGO_ERROR is set exactly when CAGO_STOP_REASON is failed.
func postStopEnv(result error, requested bool) []envVar {
	reason, text := stopGuestShutdown, ""
	switch {
	case result != nil:
		reason, text = stopFailed, result.Error()
	case requested:
		reason = stopRequested
	}
	return []envVar{{"CAGO_STOP_REASON", reason}, {"CAGO_ERROR", text}}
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
//
// The ready hooks end first. Then, with preStop, the pre-stop hooks run,
// while the agent still has its connection to the guest and the mounts
// work; they have a budget of their own (hooks.md §8), so StopTimeout
// starts after them.
func (a *agent) teardown(preStop bool) error {
	a.stopReadyHooks()
	if preStop {
		a.runStopHooks(vm.HookPreStop)
	}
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
		return l10n.Wrap(err, msgStopMachine, nil)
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
		return nil, l10n.Wrap(err, msgAgentFor, l10n.Data{"Name": name.String()})
	}
	unlock, err = platform.TryLock(st.VMPaths(name).Lock)
	if err != nil {
		return nil, l10n.Wrap(err, msgAgentFor, l10n.Data{"Name": name.String()})
	}
	return unlock, nil
}

// boot starts the machine and waits until the guest is ready: the pre-start
// hooks before the machine starts, cloud-init, then the first-boot and boot
// hooks. A hook that fails fails the boot (hooks.md §2.1); ending ctx ends
// the hook that is running.
func (a *agent) boot(ctx context.Context) (*guestssh.Client, error) {
	// No progress is reported for pre-start: its stage would come before
	// those that clients may have seen already from the start of the
	// virtual machine, such as creating the disk.
	if err := a.runHooks(ctx, vm.HookPreStart, false); err != nil {
		return nil, err
	}
	a.progress(vm.Progress{Stage: vm.StageStartingVM})
	if err := a.cfg.Machine.Start(ctx); err != nil {
		return nil, err
	}
	a.progress(vm.Progress{Stage: vm.StageWaitingForSSH})
	client, err := a.waitSSH(ctx)
	if err != nil {
		return nil, err
	}
	a.progress(vm.Progress{Stage: vm.StageProvisioning})
	if err := a.waitCloudInit(ctx, client); err != nil {
		client.Close()
		return nil, err
	}
	if err := a.bootHooks(ctx); err != nil {
		client.Close()
		return nil, err
	}
	return client, nil
}

// bootHooks runs the first-boot hooks, if the first-boot marker was pending,
// then the boot hooks. Once the first-boot hooks have all succeeded, or if
// there are none, the marker is removed (hooks.md §3), before the boot hooks
// run, so that a boot hook that fails does not make them run again.
func (a *agent) bootHooks(ctx context.Context) error {
	if a.firstBoot {
		if err := a.runHooks(ctx, vm.HookFirstBoot, true); err != nil {
			return err
		}
		if err := a.cfg.Store.ClearFirstBootPending(a.cfg.Name); err != nil {
			// The first-boot hooks will run again at the next start,
			// which they must allow for anyway.
			a.log.Error("clear the first-boot marker", "err", err)
		}
	}
	return a.runHooks(ctx, vm.HookBoot, true)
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
		return &connLostError{l10n.Wrap(err, msgWaitCloudInit, nil)}
	case err != nil:
		return l10n.Wrap(err, msgWaitCloudInit, nil)
	case status.Code == 0:
		return nil
	case status.Code == 2:
		a.log.Warn("cloud-init finished with recoverable errors", "output", out.String())
		return nil
	}
	data := l10n.Data{"Status": strconv.Itoa(status.Code), "Output": out.String()}
	if status.Signal != "" || status.Code > 128 {
		// Killed, as programs are when the guest shuts down.
		return &connLostError{l10n.NewError(msgCloudInitKilled, data)}
	}
	return l10n.NewError(msgCloudInitFailed, data)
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
			return nil, l10n.Wrap(err, msgConnectGuest, nil)
		}
		a.log.Debug("guest SSH server not ready", "err", err)
		retry := time.NewTimer(sshRetryInterval)
		select {
		case <-retry.C:
		case <-ctx.Done():
			retry.Stop()
			return nil, l10n.Wrap(err, msgSSHNotReady, l10n.Data{"Timeout": a.cfg.SSHTimeout.String()})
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

// progress publishes that the boot has reached p.Stage, and for
// vm.StageRunningHooks which hook it runs (p.Hook).
// Nothing is published once the virtual machine has stopped starting.
func (a *agent) progress(p vm.Progress) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state != vm.Starting {
		return
	}
	if p.Hook != "" {
		a.log.Info("boot", "stage", p.Stage, "hook", p.Hook)
	} else {
		a.log.Info("boot", "stage", p.Stage)
	}
	a.hub.publish(p)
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
		a.lastErr = nil
	}
	for i, ev := range events {
		if sc, ok := ev.(vm.StateChanged); ok {
			if next == vm.Stopped {
				// Errors without a state change of their own, such as one
				// while stopping, are reported with the final state.
				if sc.Err == nil {
					sc.Err = a.unreported
					events[i] = sc
				}
				a.unreported = nil
			}
			if sc.Err != nil {
				// It replaces what was recorded before.
				a.unreported = nil
				a.lastErr = sc.Err
			}
			if sc.Err != nil {
				a.log.Error("state changed", "from", sc.From, "to", sc.To, "err", sc.Err.Error())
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
	a.lastErr = joinErr(a.lastErr, err)
	a.unreported = joinErr(a.unreported, err)
	a.saveStateLocked()
}

// joinErr adds err to errs, the failures so far, if any: the result is
// err alone, or both combined with errors.Join, so that each is shown on a
// line of its own.
func joinErr(errs, err error) error {
	if errs == nil {
		return err
	}
	return errors.Join(errs, err)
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
	st := store.State{State: a.state, PID: pid, Err: a.lastErr}
	if err := a.cfg.Store.SaveState(a.cfg.Name, st); err != nil {
		a.log.Error("record state", "err", err)
	}
}

// Status implements api.Backend.
func (a *agent) Status() api.Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	return api.Status{State: a.state, Err: a.lastErr, PID: a.cfg.PID}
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
		return nil, l10n.Wrap(err, msgConnectSSHServer, nil)
	}
	return a.cfg.Machine.DialGuest(ctx, 22)
}

// checkRunning returns an error matching api.ErrNotRunning unless the
// virtual machine is running.
func (a *agent) checkRunning() error { return a.checkRunningBecause(nil) }

// checkRunningBecause is checkRunning, but the error, if any, also gives
// cause, if not nil, as what the virtual machine no longer running has
// ended: its message is followed by that of cause.
func (a *agent) checkRunningBecause(cause error) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.notRunningLocked(cause)
}

// checkRunningLocked is checkRunning with a.mu held.
func (a *agent) checkRunningLocked() error { return a.notRunningLocked(nil) }

// notRunningLocked is checkRunningBecause with a.mu held.
func (a *agent) notRunningLocked(cause error) error {
	switch {
	case a.state != vm.Running:
		return &notRunningError{l10n.Wrap(cause, msgNotRunningState, l10n.Data{"State": a.state.String()})}
	case a.tearingDown:
		return &notRunningError{l10n.Wrap(cause, msgShuttingDown, nil)}
	}
	return nil
}

// notRunningError is an error, whose message says that the virtual machine
// is not running, that matches api.ErrNotRunning with errors.Is. It adds no
// text of its own, so that Localizer.Error translates the error it wraps.
type notRunningError struct{ err error }

func (e *notRunningError) Error() string { return e.err.Error() }

// Unwrap returns the error that says that the virtual machine is not
// running.
func (e *notRunningError) Unwrap() error { return e.err }

// Is reports whether target is api.ErrNotRunning.
func (e *notRunningError) Is(target error) bool { return target == api.ErrNotRunning }
