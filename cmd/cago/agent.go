package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"

	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/agent"
	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/platform"
	"github.com/CagoDev/cago/internal/qemu"
	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
	"github.com/sirupsen/logrus"
)

// Files of a virtual machine's log directory written by its agent.
const (
	agentLog  = "agent.log"
	serialLog = "serial.log"
	qemuLog   = "qemu.log"
)

// userKeyFile is the user's private key in the SSH directory of the data
// directory, which package app generates.
const userKeyFile = "id_ed25519"

// agentUsage describes the arguments of the agent subcommand.
const agentUsage = "usage: cago agent --home <data directory> <name>"

// isAgentCommand reports whether args, the arguments after the program
// name, run the hidden agent subcommand.
func isAgentCommand(args []string) bool {
	return len(args) > 0 && args[0] == agentCommand
}

// parseAgentArgs parses the arguments after "agent", as agentArgv makes
// them: the data directory, an absolute path used as it is, and the
// virtual machine name.
func parseAgentArgs(args []string) (home string, name vm.Name, err error) {
	if len(args) != 3 || args[0] != homeFlag {
		return "", vm.Name{}, errors.New(agentUsage)
	}
	if !filepath.IsAbs(args[1]) {
		return "", vm.Name{}, fmt.Errorf("data directory %q is not an absolute path", args[1])
	}
	name, err = vm.ParseName(args[2])
	if err != nil {
		return "", vm.Name{}, err
	}
	return args[1], name, nil
}

// runAgent runs the agent subcommand with args, the arguments after
// "agent", and returns the exit code. Problems are reported to stderr
// until the agent's log is open, and to the log afterwards. Cancelling ctx
// stops the virtual machine.
func runAgent(ctx context.Context, args []string, stderr io.Writer) int {
	home, name, err := parseAgentArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "cago agent: %v\n", err)
		return 2
	}
	st, err := store.Open(home)
	var spec vm.Spec
	if err == nil {
		spec, err = st.Load(name)
	}
	if err != nil {
		fmt.Fprintf(stderr, "cago agent: %v\n", err)
		return 1
	}
	logFile, err := openLog(st.VMPaths(name).Logs)
	if err != nil {
		fmt.Fprintf(stderr, "cago agent: %v\n", err)
		return 1
	}
	defer logFile.Close()
	log := slog.New(slog.NewJSONHandler(logFile, nil))
	// gvisor-tap-vsock logs through the global logrus logger.
	logrus.SetOutput(logFile)
	logrus.SetFormatter(&logrus.JSONFormatter{})
	logrus.SetLevel(logrus.WarnLevel)

	log.Info("agent starting", "vm", name.String(), "pid", os.Getpid())
	job, err := serveAgent(ctx, home, st, name, spec, log)
	if err != nil {
		log.Error("agent failed", "error", err.Error())
	} else {
		log.Info("agent stopped")
	}
	// The job must outlive the last log line: closing its last handle
	// terminates every process in it, the agent included. It is closed
	// when the process exits.
	runtime.KeepAlive(job)
	if err != nil {
		return 1
	}
	return 0
}

// openLog opens the agent log in the log directory logs for appending,
// creating both if needed.
func openLog(logs string) (*os.File, error) {
	if err := os.MkdirAll(logs, 0o755); err != nil {
		return nil, err
	}
	return os.OpenFile(filepath.Join(logs, agentLog), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
}

// serveAgent runs the virtual machine called name with spec until it has
// stopped. It returns the kill-on-close job that the agent process
// belongs to, if it was created; the caller keeps it open until the
// process exits, so that QEMU, which belongs to it too, ends with the
// agent however the agent exits. Processes started detached
// (platform.SpawnDetached) may leave the job: the agent of another virtual
// machine, started by cago -d from a hook, does not end with this one.
// QEMU and the host hooks do not ask to leave it.
//
// Failures before agent.Run, which records its own, are recorded in the
// runtime state if no other agent runs the virtual machine (see
// recordFailure); a failure to listen is not, since it usually means that
// another agent serves the virtual machine.
func serveAgent(ctx context.Context, home string, st *store.Store, name vm.Name, spec vm.Spec, log *slog.Logger) (*platform.Job, error) {
	job, err := platform.NewBreakawayJob()
	if err != nil {
		return nil, recordFailure(st, name, err)
	}
	if err := job.AssignCurrentProcess(); err != nil {
		return job, recordFailure(st, name, err)
	}
	cfg, err := agentConfig(st, name, spec)
	if err != nil {
		return job, recordFailure(st, name, err)
	}
	// Host hooks run with the agent's environment and may call cago -d
	// (hooks.md §7); package agent reads neither itself.
	exe, err := os.Executable()
	if err != nil {
		return job, recordFailure(st, name, l10n.Wrap(err, msgExecutable, nil))
	}
	cfg.Executable = exe
	cfg.HostEnv = os.Environ()
	ln, err := platform.ListenPipe(platform.PipeName(home, name.String()))
	if err != nil {
		return job, err
	}
	cfg.Listener = ln
	cfg.PID = os.Getpid()
	cfg.Logger = log
	return job, agent.Run(ctx, cfg)
}

// recordFailure records err, which ended the agent of the virtual machine
// called name before agent.Run, in the runtime state, with the virtual
// machine stopped, so that the client starting it can report why. It does
// so only if it can take the virtual machine's lock: otherwise another
// agent runs the virtual machine, or it is being created or deleted, and
// the state is not this agent's to write. It returns err, joined with any
// error from recording it.
func recordFailure(st *store.Store, name vm.Name, err error) error {
	if mkErr := os.MkdirAll(st.RunDir(), 0o755); mkErr != nil {
		return errors.Join(err, mkErr)
	}
	unlock, lockErr := platform.TryLock(st.VMPaths(name).Lock)
	if lockErr != nil {
		return err
	}
	defer unlock()
	return errors.Join(err, st.SaveState(name, store.State{State: vm.Stopped, Err: err}))
}

// agentConfig returns the agent configuration of the virtual machine
// called name with spec, without Listener, PID, Logger, HostEnv and
// Executable, which serveAgent fills in from the process. It reads the SSH
// keys; the rest of the preparation is left to Config.Prepare, which
// agent.Run calls holding the virtual machine's lock.
func agentConfig(st *store.Store, name vm.Name, spec vm.Spec) (agent.Config, error) {
	p := st.VMPaths(name)
	privateKey, err := os.ReadFile(filepath.Join(st.SSHDir(), userKeyFile))
	if err != nil {
		return agent.Config{}, l10n.Wrap(err, msgUserKey, nil)
	}
	hostKey, err := os.ReadFile(p.KnownHosts)
	if err != nil {
		return agent.Config{}, l10n.Wrap(err, msgHostKey, nil)
	}
	dir := bundledQEMUDir(st.RuntimeDir())
	return agent.Config{
		Name:       name,
		Store:      st,
		Machine:    qemu.New(machineConfig(dir, p, spec)),
		Spec:       spec,
		PrivateKey: privateKey,
		HostKey:    hostKey,
		Prepare: func(ctx context.Context) error {
			return prepareMachine(ctx, dir, p.Disk, spec.Disk)
		},
	}, nil
}

// prepareMachine checks that dir holds the bundled QEMU and grows disk to
// size (architecture §4.6.2). The disk must not be in use.
func prepareMachine(ctx context.Context, dir, disk string, size vm.Size) error {
	if err := checkQEMU(dir); err != nil {
		return err
	}
	if err := qemu.Verify(ctx, dir); err != nil {
		return err
	}
	return growDisk(ctx, size,
		func(ctx context.Context) (vm.Size, error) { return qemu.DiskSize(ctx, dir, disk) },
		func(ctx context.Context, size vm.Size) error { return qemu.ResizeDisk(ctx, dir, disk, size) })
}

// growDisk grows a disk to the configured size want if it is smaller, as
// reported by current, using resize. A disk of that size already is left
// alone; a larger one is an error (see diskGrowth).
func growDisk(ctx context.Context, want vm.Size, current func(context.Context) (vm.Size, error), resize func(context.Context, vm.Size) error) error {
	size, err := current(ctx)
	if err != nil {
		return err
	}
	grow, err := diskGrowth(size, want)
	if err != nil || !grow {
		return err
	}
	return resize(ctx, want)
}

// diskGrowth reports whether a disk of the virtual size current must grow
// to have the configured size want. A smaller configured size is an error:
// disks only grow.
func diskGrowth(current, want vm.Size) (bool, error) {
	if want < current {
		return false, l10n.NewError(msgDiskShrink, l10n.Data{"Current": current.String(), "Want": want.String()})
	}
	return want > current, nil
}

// The failures of the agent before it runs the virtual machine, which it
// records in the runtime state.
var (
	msgDiskShrink = &i18n.Message{
		ID:          "main.diskShrink",
		Description: "Error: the disk of the virtual machine is larger than its configuration asks for, and disks cannot be made smaller. Current and Want are sizes such as 20GiB.",
		Other:       "the disk cannot shrink: it has {{.Current}}, the configuration asks for {{.Want}}",
	}
	msgUserKey = &i18n.Message{
		ID:          "main.userKey",
		Description: "Error: the user's SSH key, with which cago logs in to the virtual machine, cannot be read. The reason follows after a colon.",
		Other:       "user SSH key",
	}
	msgExecutable = &i18n.Message{
		ID:          "main.executable",
		Description: "Error: the background process for the virtual machine could not find the path of its own program, cago.exe, which hooks need. The reason follows after a colon.",
		Other:       "find the path of the cago program",
	}
	msgHostKey = &i18n.Message{
		ID:          "main.hostKey",
		Description: "Error: the SSH host key of the virtual machine that cago recorded when creating it cannot be read. The reason follows after a colon.",
		Other:       "recorded SSH host key",
	}
)

// machineConfig returns the QEMU configuration of the virtual machine with
// the paths p and spec, run by the QEMU in dir.
func machineConfig(dir string, p store.VMPaths, spec vm.Spec) qemu.Config {
	return qemu.Config{
		Dir:            dir,
		Spec:           spec,
		Disk:           p.Disk,
		Seed:           p.CIData,
		SerialLog:      filepath.Join(p.Logs, serialLog),
		ErrorLog:       filepath.Join(p.Logs, qemuLog),
		MonotonicNanos: platform.MonotonicNanos,
	}
}
