package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/crypto/ssh"

	"github.com/CagoDev/cago/internal/guestssh"
	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

// Hooks (hooks.md) are run by the agent at fixed moments of the life of the
// virtual machine:
//
//   - pre-start: in boot, before the machine is started;
//   - first-boot (while the marker is pending) and boot: in boot, once
//     cloud-init has finished and before the virtual machine is ready;
//   - ready: in the background once it is running, until teardown begins;
//   - pre-stop: in teardown, if a stop was requested while it was running,
//     before the agent lets go of the guest;
//   - post-stop: in Run, once the machine has exited, before the virtual
//     machine is stopped.
//
// The hooks of one point run one after the other; the first that fails ends
// the point.

// hooksLog is the file of the log directory that receives the output of the
// hooks, framed by a line of the agent before and after every hook.
const hooksLog = "hooks.log"

// maxReason is how much of a hook's message file is read (hooks.md §2.1).
const maxReason = 1024

// guestMessageTimeout bounds reading and removing a guest hook's message
// file once the hook has ended.
const guestMessageTimeout = 10 * time.Second

// guestHome is the home directory of the guest user.
const guestHome = "/home/" + guestssh.User

// Stop reasons given to post-stop hooks in CAGO_STOP_REASON (hooks.md §7).
const (
	stopRequested     = "requested"
	stopGuestShutdown = "guest-shutdown"
	stopFailed        = "failed"
)

// The failures of hooks. A failure of a hook that blocks the start (hooks.md
// §2.1) is the failure of the boot; the others are only logged.
var (
	msgHookBlocked = &i18n.Message{
		ID:          "agent.hookBlocked",
		Description: "Error: a hook, a command the user configured to run at a moment of the life of the virtual machine, stopped the start on purpose. Name is the hook's name and Point the moment it runs at, such as pre-start, both as written in the hook configuration; do not translate them. Reason is the hook's own explanation, shown as the hook wrote it.",
		Other:       "hook {{.Name}} ({{.Point}}) blocked the start: {{.Reason}}",
	}
	msgHookFailed = &i18n.Message{
		ID:          "agent.hookFailed",
		Description: "Error: a hook, a command the user configured to run at a moment of the life of the virtual machine, failed. Name is the hook's name and Point the moment it runs at, such as boot, both as written in the hook configuration; do not translate them. Status is the exit status, a number; Output is the end of what the hook printed, possibly several lines.",
		Other:       "hook {{.Name}} ({{.Point}}) failed with exit status {{.Status}}: {{.Output}}",
	}
	msgHookFailedSilently = &i18n.Message{
		ID:          "agent.hookFailedSilently",
		Description: "Error: a hook, a command the user configured to run at a moment of the life of the virtual machine, failed without printing anything. Name is the hook's name and Point the moment it runs at, such as boot, both as written in the hook configuration; do not translate them. Status is the exit status, a number.",
		Other:       "hook {{.Name}} ({{.Point}}) failed with exit status {{.Status}}",
	}
	msgHookTimeout = &i18n.Message{
		ID:          "agent.hookTimeout",
		Description: "Error: a hook, a command the user configured to run at a moment of the life of the virtual machine, was still running after its time limit and was ended. Name is the hook's name and Point the moment it runs at, such as boot, both as written in the hook configuration; do not translate them. Timeout is a Go duration such as 10m0s.",
		Other:       "hook {{.Name}} ({{.Point}}) did not finish within {{.Timeout}}",
	}
	msgHookStart = &i18n.Message{
		ID:          "agent.hookStart",
		Description: "Error: a hook, a command the user configured to run at a moment of the life of the virtual machine, could not be started. Name is the hook's name and Point the moment it runs at, such as pre-start, both as written in the hook configuration; do not translate them. The reason follows after a colon.",
		Other:       "start hook {{.Name}} ({{.Point}})",
	}
	msgHookDriveRelative = &i18n.Message{
		ID:          "agent.hookDriveRelative",
		Description: "Error: the program of a hook is a Windows path relative to the current directory of a drive, such as C:hook.exe or \\hooks\\hook.exe, which is not allowed. Program is that path; Dir is the configuration directory of the virtual machine, a Windows path.",
		Other:       "the program {{.Program}} is relative to the current directory of a drive; use an absolute path, or a path relative to {{.Dir}}",
	}
	msgHookConnLost = &i18n.Message{
		ID:          "agent.hookConnLost",
		Description: "Error: a hook running in the virtual machine lost its connection to the virtual machine before it ended, as when the system in the virtual machine shuts down. Name is the hook's name and Point the moment it runs at, such as boot, both as written in the hook configuration; do not translate them. The reason follows after a colon.",
		Other:       "hook {{.Name}} ({{.Point}}) lost the connection to the guest",
	}
)

// hookData returns the template data naming hook h at p.
func hookData(p vm.HookPoint, h vm.Hook) l10n.Data {
	return l10n.Data{"Name": h.Name, "Point": p.String()}
}

// envVar is one environment variable of a hook.
type envVar struct{ name, value string }

// runHooks runs the hooks at p one after the other, with the additional
// variables extra, and returns the failure of the first that fails, if any;
// the hooks after it do not run. With progress set, each hook is reported as
// a boot stage before it runs (hooks.md §6). Once ctx has ended no further
// hook starts.
func (a *agent) runHooks(ctx context.Context, p vm.HookPoint, progress bool, extra ...envVar) error {
	for _, h := range a.hooks.At(p) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if progress {
			a.progress(vm.Progress{Stage: vm.StageRunningHooks, Hook: h.Name})
		}
		if err := a.runHook(ctx, p, h, extra); err != nil {
			return err
		}
	}
	return nil
}

// runStopHooks runs the hooks at p, pre-stop or post-stop, within
// vm.StopHookBudget for all of them (hooks.md §8). They cannot stop
// anything: a failure is only logged.
func (a *agent) runStopHooks(p vm.HookPoint, extra ...envVar) {
	if len(a.hooks.At(p)) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), vm.StopHookBudget)
	defer cancel()
	if err := a.runHooks(ctx, p, false, extra...); err != nil {
		a.log.Warn("hooks ended", "point", p.String(), "err", err.Error())
	}
}

// startReadyHooks runs the ready hooks in the background, until they are
// done or teardown cancels them (see stopReadyHooks). Their failures are only
// logged.
func (a *agent) startReadyHooks() {
	if len(a.hooks.At(vm.HookReady)) == 0 {
		return
	}
	a.readyHooks.Add(1)
	go func() {
		defer a.readyHooks.Done()
		if err := a.runHooks(a.readyCtx, vm.HookReady, false); err != nil {
			a.log.Warn("hooks ended", "point", vm.HookReady.String(), "err", err.Error())
		}
	}()
}

// stopReadyHooks ends the ready hooks that are still running and waits for
// them (hooks.md §2: they end as the stop begins).
func (a *agent) stopReadyHooks() {
	a.stopReady()
	a.readyHooks.Wait()
}

// hookOutcome is how the program of a hook ended, as far as it ran.
type hookOutcome struct {
	status int    // exit status
	reason string // the cleaned content of the message file, or ""
}

// runHook runs h at p with the additional variables extra, at most for its
// timeout at p or until ctx's deadline, the budget of the stop hooks, if
// that comes first, and returns why it failed, or nil. Its output, framed by
// a line before and after, is appended to the hooks log.
func (a *agent) runHook(ctx context.Context, p vm.HookPoint, h vm.Hook, extra []envVar) error {
	timeout := h.TimeoutAt(p)
	if deadline, ok := ctx.Deadline(); ok {
		// The time the hook actually has, which a timeout reports.
		timeout = min(timeout, time.Until(deadline).Round(time.Millisecond))
	}
	hookCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	logFile := a.openHooksLog()
	if logFile != nil {
		defer logFile.Close()
	}
	out := &hookOutput{log: logFile}
	out.note(fmt.Sprintf("%s %s: start", p, h.Name))
	a.log.Info("hook", "point", p.String(), "hook", h.Name)

	var (
		o   hookOutcome
		err error
	)
	if h.Host != nil {
		o, err = a.runHostHook(hookCtx, p, h, extra, out)
	} else {
		o, err = a.runGuestHook(ctx, hookCtx, p, h, extra, out)
	}
	data := hookData(p, h)
	switch {
	case err != nil && errors.Is(hookCtx.Err(), context.DeadlineExceeded):
		data["Timeout"] = timeout.String()
		err = l10n.NewError(msgHookTimeout, data)
	case err != nil && ctx.Err() != nil:
		err = fmt.Errorf("hook %s (%s) cancelled: %w", h.Name, p, ctx.Err())
	case err != nil:
	case o.status == 0:
	case o.reason != "" && p.BlocksStart():
		data["Reason"] = o.reason
		err = l10n.NewError(msgHookBlocked, data)
	default:
		data["Status"] = strconv.Itoa(o.status)
		if tail := out.tail.String(); tail != "" {
			data["Output"] = tail
			err = l10n.NewError(msgHookFailed, data)
		} else {
			err = l10n.NewError(msgHookFailedSilently, data)
		}
	}

	result := "ok"
	if err != nil {
		result = "failed: " + err.Error()
	}
	if o.reason != "" && !p.BlocksStart() {
		// Only the log shows the message of a hook that cannot block.
		result += "; message: " + o.reason
	}
	out.note(fmt.Sprintf("%s %s: %s", p, h.Name, result))
	if err != nil {
		a.log.Warn("hook failed", "point", p.String(), "hook", h.Name, "err", err.Error())
	}
	return err
}

// openHooksLog opens the hooks log for appending, or returns nil, after
// logging why, if it cannot: the hooks run all the same.
func (a *agent) openHooksLog() *os.File {
	logs := a.cfg.Store.VMPaths(a.cfg.Name).Logs
	if err := os.MkdirAll(logs, 0o755); err != nil {
		a.log.Error("open the hooks log", "err", err)
		return nil
	}
	f, err := os.OpenFile(filepath.Join(logs, hooksLog), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		a.log.Error("open the hooks log", "err", err)
		return nil
	}
	return f
}

// hookOutput receives the output of a hook: it appends it to the hooks log,
// if open, and keeps its end for the error message. Writing never fails, so
// that a log that cannot be written does not end the hook.
type hookOutput struct {
	mu   sync.Mutex
	log  io.Writer // nil if the log could not be opened
	tail tailBuffer
}

func (o *hookOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.log != nil {
		_, _ = o.log.Write(p)
	}
	return o.tail.Write(p)
}

// note writes a line of the agent, with the time, to the log only.
func (o *hookOutput) note(line string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.log != nil {
		fmt.Fprintf(o.log, "--- %s %s\n", time.Now().Format(time.RFC3339), line)
	}
}

// hookEnv returns the variables of hooks.md §7 for h at p that every hook
// has, with message as the path of its message file, followed by extra.
func (a *agent) hookEnv(p vm.HookPoint, h vm.Hook, message string, extra []envVar) []envVar {
	firstBoot := "0"
	if a.firstBoot {
		firstBoot = "1"
	}
	spec := a.cfg.Spec
	env := []envVar{
		{"CAGO_HOOK", p.String()},
		{"CAGO_HOOK_NAME", h.Name},
		{"CAGO_HOOK_MESSAGE", message},
		{"CAGO_VM", a.cfg.Name.String()},
		{"CAGO_FIRST_BOOT", firstBoot},
		{"CAGO_VM_CPUS", strconv.Itoa(spec.CPUs)},
		{"CAGO_VM_MEMORY", spec.Memory.String()},
		{"CAGO_VM_DISK", spec.Disk.String()},
	}
	return append(env, extra...)
}

// hostEnv returns the variables of hooks.md §7 that only host hooks have.
func (a *agent) hostEnv() []envVar {
	paths := a.cfg.Store.VMPaths(a.cfg.Name)
	return []envVar{
		{"CAGO_EXE", a.cfg.Executable},
		{"CAGO_HOME", a.cfg.Store.Home()},
		{"CAGO_VM_CONFIG_DIR", paths.ConfigDir},
		{"CAGO_VM_DATA_DIR", paths.DataDir},
		{"CAGO_VM_LOG_DIR", paths.Logs},
		{"CAGO_GUEST_USER", guestssh.User},
		{"CAGO_GUEST_HOME", guestHome},
	}
}

// mergeEnv returns base, "NAME=value" entries, with vars set: an entry of
// base with the name of one of vars is left out, so that vars win. On
// Windows names are compared without regard to case, as the system does.
func mergeEnv(base []string, vars []envVar) []string {
	set := make(map[string]bool, len(vars))
	for _, v := range vars {
		set[envKey(v.name)] = true
	}
	env := make([]string, 0, len(base)+len(vars))
	for _, kv := range base {
		if !set[envKey(envName(kv))] {
			env = append(env, kv)
		}
	}
	for _, v := range vars {
		env = append(env, v.name+"="+v.value)
	}
	return env
}

// envName returns the name of the environment entry kv, "NAME=value". On
// Windows a name may start with '=', as those of the current directories
// of drives (=C:=C:\dir) do.
func envName(kv string) string {
	start := 0
	if strings.HasPrefix(kv, "=") {
		start = 1
	}
	if i := strings.IndexByte(kv[start:], '='); i >= 0 {
		return kv[:start+i]
	}
	return kv
}

// envKey returns the form of the variable name under which it is compared.
func envKey(name string) string {
	if runtime.GOOS == "windows" {
		return strings.ToUpper(name)
	}
	return name
}

// cleanReason returns the reason of a message file with the content data:
// its first maxReason bytes, without an incomplete character at the end, a
// byte order mark or surrounding white space, and with control characters,
// line breaks included, replaced by spaces (hooks.md §2.1).
func cleanReason(data []byte) string {
	if len(data) > maxReason {
		data = data[:maxReason]
		// The cut may have split the last character.
		for i := len(data) - 1; i >= 0 && i >= len(data)-utf8.UTFMax; i-- {
			if utf8.RuneStart(data[i]) {
				if !utf8.FullRune(data[i:]) {
					data = data[:i]
				}
				break
			}
		}
	}
	data = bytes.TrimPrefix(data, []byte("\uFEFF"))
	s := strings.ToValidUTF8(string(data), "\uFFFD")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}

// hostCommand is the process of a host hook, as Config.runHost runs it.
type hostCommand struct {
	// Path is the program, resolved as hooks.md §4 describes.
	Path string
	// Args are the arguments after the program.
	Args []string
	// Dir is the working directory.
	Dir string
	// Env is the whole environment, as "NAME=value" entries.
	Env []string
	// Output receives standard output and standard error. Standard input
	// is empty.
	Output io.Writer
}

// runHostHook runs the host hook h at p until it ends or ctx ends. An error
// means that it could not be started, or that ctx ended.
func (a *agent) runHostHook(ctx context.Context, p vm.HookPoint, h vm.Hook, extra []envVar, out io.Writer) (hookOutcome, error) {
	paths := a.cfg.Store.VMPaths(a.cfg.Name)
	startErr := func(err error) error { return l10n.Wrap(err, msgHookStart, hookData(p, h)) }
	program, err := hostProgram(paths.ConfigDir, h.Host[0])
	if err != nil {
		return hookOutcome{}, startErr(err)
	}
	message, err := os.CreateTemp(paths.DataDir, "hook-message-*")
	if err != nil {
		return hookOutcome{}, startErr(err)
	}
	messagePath := message.Name()
	message.Close()
	// Removed whatever the hook did, also when it timed out or was ended
	// (hooks.md §5).
	defer func() {
		if err := os.Remove(messagePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			a.log.Warn("remove the message file of a hook", "hook", h.Name, "err", err)
		}
	}()

	vars := append(a.hookEnv(p, h, messagePath, extra), a.hostEnv()...)
	status, leftovers, err := a.cfg.runHost(ctx, hostCommand{
		Path:   program,
		Args:   h.Host[1:],
		Dir:    paths.ConfigDir,
		Env:    mergeEnv(a.cfg.HostEnv, vars),
		Output: out,
	})
	if leftovers != nil {
		a.keepLeftovers(leftovers)
	}
	if err != nil {
		if ctx.Err() != nil {
			return hookOutcome{}, ctx.Err()
		}
		return hookOutcome{}, startErr(err)
	}
	return hookOutcome{status: status, reason: readReason(messagePath)}, nil
}

// readReason returns the cleaned reason in the message file at path, or ""
// if there is none.
func readReason(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	// One byte more than is kept tells cleanReason that the text goes on.
	data, _ := io.ReadAll(io.LimitReader(f, maxReason+1))
	return cleanReason(data)
}

// hostProgram resolves program, the first element of a host hook's command
// (hooks.md §4): an absolute path is used as it is, a relative path with a
// separator is relative to configDir, and a bare name is looked up in PATH,
// never in the current directory (exec.LookPath refuses that). On Windows a
// path relative to the current directory of a drive (C:hook.exe, or
// \hooks\hook.exe on the current drive) is refused: it would depend on the
// agent's working directory.
func hostProgram(configDir, program string) (string, error) {
	switch {
	case filepath.IsAbs(program):
		return program, nil
	case filepath.VolumeName(program) != "" || (program != "" && os.IsPathSeparator(program[0])):
		return "", l10n.NewError(msgHookDriveRelative, l10n.Data{"Program": program, "Dir": configDir})
	case strings.ContainsFunc(program, func(r rune) bool { return r < utf8.RuneSelf && os.IsPathSeparator(byte(r)) }):
		return filepath.Join(configDir, program), nil
	}
	return exec.LookPath(program)
}

// keepLeftovers keeps what a host hook left running, until the virtual
// machine has stopped (see endLeftovers).
func (a *agent) keepLeftovers(c io.Closer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.leftovers = append(a.leftovers, c)
}

// endLeftovers ends what the host hooks left running (hooks.md §5).
func (a *agent) endLeftovers() {
	a.mu.Lock()
	leftovers := a.leftovers
	a.leftovers = nil
	a.mu.Unlock()
	for _, c := range leftovers {
		if err := c.Close(); err != nil {
			a.log.Warn("end the processes left by a hook", "err", err)
		}
	}
}

// runGuestHook runs the guest hook h at p until it ends or hookCtx ends, on a
// connection of its own: ending a session ends its whole connection (see
// guestssh.Client.Exec), which must not take the agent's own connection, and
// the mounts on it, along. ctx is the context the hook runs in, without the
// hook's timeout. An error means that the hook could not be started, that
// its connection broke, or that hookCtx ended.
func (a *agent) runGuestHook(ctx, hookCtx context.Context, p vm.HookPoint, h vm.Hook, extra []envVar, out io.Writer) (hookOutcome, error) {
	client, err := a.connect(hookCtx)
	if err != nil {
		if hookCtx.Err() != nil {
			return hookOutcome{}, hookCtx.Err()
		}
		// The guest answered a moment ago: it may be going down.
		return hookOutcome{}, &connLostError{l10n.Wrap(err, msgHookStart, hookData(p, h))}
	}
	defer client.Close()

	var random [8]byte
	_, _ = rand.Read(random[:])
	message := "/tmp/cago-hook-message-" + hex.EncodeToString(random[:])
	var command strings.Builder
	for _, v := range a.hookEnv(p, h, message, extra) {
		command.WriteString(v.name + "=" + vm.ShellQuote([]string{v.value}) + " ")
	}
	// A login shell loads the profile, then replaces itself with a non-login
	// bash that runs the script (hooks.md §5): when a login shell exits it
	// runs ~/.bash_logout, whose clear_console fails without a terminal
	// and, with set -e still on from the script, would turn any exit status
	// into 1.
	command.WriteString(vm.ShellQuote([]string{"bash", "-lc", `exec bash -c "$1"`, "bash", h.Guest}))

	status, err := runSession(hookCtx, client.SSHClient(), command.String(), out)
	if err != nil {
		if hookCtx.Err() != nil {
			if ctx.Err() == nil {
				// Timed out: the guest still runs, so the message file
				// is removed on a fresh connection. A hook ended by a
				// stop leaves it behind, in /tmp, rather than delaying
				// the stop.
				a.removeGuestMessage(ctx, message)
			}
			return hookOutcome{}, hookCtx.Err()
		}
		return hookOutcome{}, &connLostError{l10n.Wrap(err, msgHookConnLost, hookData(p, h))}
	}
	readCtx, cancel := context.WithTimeout(ctx, guestMessageTimeout)
	defer cancel()
	reason, err := readGuestMessage(readCtx, client.SSHClient(), message)
	if err != nil {
		a.log.Warn("read the message file of a hook", "hook", h.Name, "err", err)
	}
	return hookOutcome{status: status, reason: reason}, nil
}

// readGuestMessage prints and removes the message file at path in the guest
// and returns the cleaned reason in it.
func readGuestMessage(ctx context.Context, client *ssh.Client, path string) (string, error) {
	q := vm.ShellQuote([]string{path})
	var buf limitedBuffer
	if _, err := runSession(ctx, client, "cat "+q+" 2>/dev/null; rm -f "+q, &buf); err != nil {
		return "", err
	}
	return cleanReason(buf.buf.Bytes()), nil
}

// removeGuestMessage removes the message file at path in the guest, on a
// connection of its own, at most for guestMessageTimeout.
func (a *agent) removeGuestMessage(ctx context.Context, path string) {
	ctx, cancel := context.WithTimeout(ctx, guestMessageTimeout)
	defer cancel()
	client, err := a.connect(ctx)
	if err == nil {
		defer client.Close()
		_, err = runSession(ctx, client.SSHClient(), "rm -f "+vm.ShellQuote([]string{path}), io.Discard)
	}
	if err != nil {
		a.log.Warn("remove the message file of a hook", "path", path, "err", err)
	}
}

// limitedBuffer keeps the first maxReason+1 bytes written to it.
type limitedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if room := maxReason + 1 - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// runSession runs command, exactly as given, in a session on client without
// a PTY, with empty input and both outputs to out, and returns its exit
// status. guestssh.Client.Exec would run it in another login shell: the
// command of a guest hook starts its own (hooks.md §5). If ctx ends first,
// the connection is closed, so that nothing waits for the guest, and the
// error is ctx's.
func runSession(ctx context.Context, client *ssh.Client, command string, out io.Writer) (int, error) {
	s, err := client.NewSession()
	if err != nil {
		return 0, fmt.Errorf("open session: %w", err)
	}
	defer s.Close()
	stop := context.AfterFunc(ctx, func() { client.Close() })
	defer stop()
	s.Stdout, s.Stderr = out, out
	if err := s.Start(command); err != nil {
		return 0, fmt.Errorf("start remote program: %w", err)
	}
	err = s.Wait()
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	var exitErr *ssh.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &exitErr) && exitErr.Signal() != "":
		return vm.ExitCodeFromSignal(exitErr.Signal()), nil
	case errors.As(err, &exitErr):
		return vm.ExitCodeFromStatus(uint32(exitErr.ExitStatus())), nil
	}
	return 0, fmt.Errorf("wait for remote program: %w", err)
}
