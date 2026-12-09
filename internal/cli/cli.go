// Package cli parses the command line of cago and carries it out: it opens
// the TUI, enters a virtual machine or runs a command in one through
// package app, and turns the outcome into the process exit code
// (architecture §2.2–§2.5).
package cli

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

// Env is what Run needs from the process. All fields are required.
type Env struct {
	// Args are the command-line arguments after the program name.
	Args []string
	// Stdin, Stdout and Stderr are the standard files of the process.
	Stdin, Stdout, Stderr *os.File
	// Service carries out the use cases.
	Service *app.Service
	// Getwd returns the current directory, which a session mounts.
	Getwd func() (string, error)
	// IsTerminal reports whether f is a terminal (a console).
	IsTerminal func(f *os.File) bool
	// NewTerminal returns the console terminal a session with a PTY is
	// attached to (raw mode and VT output).
	NewTerminal func() *app.Terminal
	// RunTUI runs the TUI until the user quits it.
	RunTUI func(ctx context.Context) error
	// Localizer renders the messages of cago in the user's language.
	Localizer *l10n.Localizer
}

// The texts that the CLI shows. The messages do not include the "cago: "
// prefix: report and fail add it to the lines they write.
var (
	// msgUsage is the help text, printed with a newline after it.
	msgUsage = &i18n.Message{
		ID:          "cli.usage",
		Description: "The help of cago -h. Keep the command lines, the options and <name>, <command>, [args] untranslated, and align the descriptions in a column.",
		Other: `Usage:
  cago                                open the TUI
  cago -d <name>                      open a shell in the virtual machine <name>,
                                      in the current directory, which is mounted
  cago -d <name> -- <command> [args]  run a command in the virtual machine <name>,
                                      in the current directory, which is mounted
  cago -h | --help                    show this help

Everything after -- is passed to the command untouched.

Exit status of a command run with --: the command's exit status, 125 if
Cago itself fails, or 128+N if the command was ended by signal N.`,
	}
	msgSeeHelp = &i18n.Message{
		ID:          "cli.seeHelp",
		Description: "Shown after a mistake on the command line.",
		Other:       "Run 'cago --help' for usage.",
	}
	msgProgress = &i18n.Message{
		ID:          "cli.progress",
		Description: "A step of starting the virtual machine Name, shown on standard error while it boots. Stage is the step, such as \"Waiting for the virtual machine to boot\".",
		Other:       "starting {{.Name}}: {{.Stage}}",
	}
	msgProgressHook = &i18n.Message{
		ID:          "cli.progressHook",
		Description: "Shown on standard error while the virtual machine Name boots and runs Hook, the name of one of the user's hooks (commands run at fixed moments of the boot), such as \"install-node\".",
		Other:       "starting {{.Name}}: running hook {{.Hook}}",
	}
	msgNoSuchVM = &i18n.Message{
		ID:          "cli.noSuchVM",
		Description: "Error: there is no virtual machine called Name.",
		Other:       "no such VM: {{.Name}}",
	}
	msgMountSkipped = &i18n.Message{
		ID:          "cli.mountSkipped",
		Description: "Shown when the current directory Dir, a Windows path, cannot be mounted in the virtual machine, so the shell starts in the home directory of the virtual machine instead.",
		Other:       "{{.Dir}} cannot be mounted (network and device paths are not supported); the shell opens in the home directory",
	}
	msgInterrupted = &i18n.Message{
		ID:          "cli.interrupted",
		Description: "Error shown when the user pressed Ctrl-C or Ctrl-Break while the virtual machine was starting or a session ran.",
		Other:       "interrupted",
	}
)

// ErrInterrupted is the cause with which the caller of Run cancels its
// context when the user interrupts cago (Ctrl-C or Ctrl-Break).
var ErrInterrupted = l10n.NewError(msgInterrupted, nil)

// exitInterrupted is the exit code of a session or start ended by
// ErrInterrupted: 128 plus the number of SIGINT, as docker run reports it.
const exitInterrupted = 128 + 2

// Run carries out the command line env.Args and returns the exit code of
// the process.
//
// On Ctrl-C or Ctrl-Break the caller cancels ctx with
// context.WithCancelCause(..., ErrInterrupted). A session or start that
// ends because of that prints "cago: interrupted" and exits with 130; any
// other cancellation is a failure of Cago (exit code 125). With a PTY the
// console is in raw mode, so Ctrl-C reaches the program in the virtual
// machine as input instead.
func Run(ctx context.Context, env Env) int {
	return run(ctx, env, sessions{enter: env.Service.Enter, exec: env.Service.Exec})
}

// sessions are the session use cases Run calls: those of app.Service, or
// stand-ins in tests.
type sessions struct {
	enter func(ctx context.Context, name vm.Name, opts app.SessionOptions) (app.SessionResult, error)
	exec  func(ctx context.Context, name vm.Name, argv []string, opts app.SessionOptions) (app.SessionResult, error)
}

// run is Run with the session use cases s.
func run(ctx context.Context, env Env, s sessions) int {
	cmd, err := parse(env.Args)
	if uerr := (*usageError)(nil); errors.As(err, &uerr) {
		env.report(env.Localizer.Error(uerr))
		fmt.Fprintln(env.Stderr, env.Localizer.Text(msgSeeHelp, nil))
		return vm.ExitCagoError
	}
	if err != nil {
		return env.fail(err)
	}
	switch cmd.kind {
	case showHelp:
		fmt.Fprintln(env.Stdout, env.Localizer.Text(msgUsage, nil))
		return 0
	case openTUI:
		if !env.interactive() {
			// The TUI needs a terminal (architecture §2.2).
			fmt.Fprintln(env.Stderr, env.Localizer.Text(msgUsage, nil))
			return exitNoTerminal
		}
		if err := env.RunTUI(ctx); err != nil {
			return env.fail(err)
		}
	case enterVM, execInVM:
		return session(ctx, env, s, cmd)
	}
	return 0
}

// progressText describes p, a step of starting the virtual machine name, for
// the user. A running hook is named in a sentence of its own, so that the
// translators see the whole sentence rather than a stage and a name joined.
func progressText(loc *l10n.Localizer, name string, p vm.Progress) string {
	if p.Stage == vm.StageRunningHooks && p.Hook != "" {
		return loc.Text(msgProgressHook, l10n.Data{"Name": name, "Hook": p.Hook})
	}
	return loc.Text(msgProgress, l10n.Data{"Name": name, "Stage": p.Stage.Text(loc)})
}

// session runs the session of cmd, an enterVM or execInVM command, and
// returns the exit code of the process.
func session(ctx context.Context, env Env, s sessions, cmd command) int {
	dir, err := env.Getwd()
	if err != nil {
		return env.fail(err)
	}
	opts := app.SessionOptions{
		HostDir: dir,
		Stdin:   env.Stdin,
		Stdout:  env.Stdout,
		Stderr:  env.Stderr,
		Progress: func(p vm.Progress) {
			env.report(progressText(env.Localizer, cmd.name.String(), p))
		},
	}
	if env.interactive() {
		opts.Terminal = env.NewTerminal()
	}
	var res app.SessionResult
	if cmd.kind == enterVM {
		res, err = s.enter(ctx, cmd.name, opts)
	} else {
		res, err = s.exec(ctx, cmd.name, cmd.argv, opts)
	}
	if err != nil && errors.Is(context.Cause(ctx), ErrInterrupted) {
		env.report(env.Localizer.Error(ErrInterrupted))
		return exitInterrupted
	}
	if errors.Is(err, app.ErrNotFound) {
		err = l10n.Mark(app.ErrNotFound, msgNoSuchVM, l10n.Data{"Name": cmd.name.String()})
	}
	if err != nil {
		return env.fail(err)
	}
	if res.MountSkipped {
		env.report(env.Localizer.Text(msgMountSkipped, l10n.Data{"Dir": opts.HostDir}))
	}
	return res.ExitCode
}

// report writes the line text to standard error, after the program name.
func (env Env) report(text string) {
	fmt.Fprintf(env.Stderr, "cago: %s\n", text)
}

// fail reports err, a failure of Cago itself, in the user's language and
// returns its exit code.
func (env Env) fail(err error) int {
	env.report(env.Localizer.Error(err))
	return vm.ExitCagoError
}

// exitNoTerminal is the exit code of cago without arguments when standard
// input or output is not a terminal.
const exitNoTerminal = 2

// interactive reports whether both standard input and output are
// terminals.
func (env Env) interactive() bool {
	return env.IsTerminal(env.Stdin) && env.IsTerminal(env.Stdout)
}
