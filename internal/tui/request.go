package tui

import (
	"context"
	"fmt"
	"io"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

// refreshInterval is how often the list of virtual machines is refreshed.
const refreshInterval = 2 * time.Second

// A request is an operation that Update asks for and that involves I/O or
// time. Requests are plain values, so that tests can see what was asked
// for; env.perform turns them into commands.
type request interface {
	cmd(e *env) tea.Cmd
}

// env is what requests run with.
type env struct {
	// ctx is the context of Run, cancelled when the program has ended.
	ctx  context.Context
	opts Options
	// ops counts the calls of app.Service that are running.
	ops inflight
}

// call returns the command that runs f, a call of app.Service, counted
// in e.ops.
func (e *env) call(f func() tea.Msg) tea.Cmd {
	return func() tea.Msg {
		e.ops.begin()
		defer e.ops.end()
		return f()
	}
}

// spawn runs f, a call of app.Service, in a goroutine of its own, counted
// in e.ops.
func (e *env) spawn(f func()) {
	e.ops.begin()
	go func() {
		defer e.ops.end()
		f()
	}()
}

// perform returns the command that carries out r.
func (e *env) perform(r request) tea.Cmd { return r.cmd(e) }

// listRequest asks for the list of virtual machines. seq numbers it so that
// the results of older requests can be told apart.
type listRequest struct{ seq int }

func (r listRequest) cmd(e *env) tea.Cmd {
	return e.call(func() tea.Msg {
		infos, problems, err := e.opts.Service.List(e.ctx)
		return listedMsg{seq: r.seq, infos: infos, problems: problems, err: err}
	})
}

// tickRequest asks for a tickMsg after the refresh interval.
type tickRequest struct{}

func (tickRequest) cmd(*env) tea.Cmd {
	return tea.Tick(refreshInterval, func(time.Time) tea.Msg { return tickMsg{} })
}

// startRequest asks for the virtual machine called name to be started.
type startRequest struct{ name vm.Name }

func (r startRequest) cmd(e *env) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithCancel(e.ctx)
		j := newJob()
		e.spawn(func() {
			defer cancel()
			err := e.opts.Service.Start(ctx, r.name, func(p vm.Progress) {
				j.report(startProgressMsg{name: r.name, stage: p.Stage, hook: p.Hook})
			})
			j.finish(opDoneMsg{name: r.name, op: opStart, err: err})
		})
		return startStartedMsg{name: r.name, cancel: cancel, job: j}
	}
}

// stopRequest asks for the virtual machine called name to be stopped.
type stopRequest struct{ name vm.Name }

func (r stopRequest) cmd(e *env) tea.Cmd {
	return e.call(func() tea.Msg {
		return opDoneMsg{name: r.name, op: opStop, err: e.opts.Service.Stop(e.ctx, r.name)}
	})
}

// deleteRequest asks for the virtual machine called name to be deleted.
type deleteRequest struct{ name vm.Name }

func (r deleteRequest) cmd(e *env) tea.Cmd {
	return e.call(func() tea.Msg {
		return opDoneMsg{name: r.name, op: opDelete, err: e.opts.Service.Delete(e.ctx, r.name)}
	})
}

// updateRequest asks for the hardware of the virtual machine called name
// to be replaced with spec.
type updateRequest struct {
	name vm.Name
	spec vm.Spec
}

func (r updateRequest) cmd(e *env) tea.Cmd {
	return e.call(func() tea.Msg {
		running, err := e.opts.Service.Update(e.ctx, r.name, r.spec)
		return updateDoneMsg{name: r.name, running: running, err: err}
	})
}

// createRequest asks for the virtual machine called name to be created
// with spec. Its command starts the Create and returns a createStartedMsg;
// the progress and the end of the Create follow on the channel in it.
type createRequest struct {
	name vm.Name
	spec vm.Spec
}

func (r createRequest) cmd(e *env) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithCancel(e.ctx)
		j := newJob()
		e.spawn(func() {
			defer cancel()
			err := e.opts.Service.Create(ctx, r.name, r.spec, func(p app.CreateProgress) {
				j.report(createProgressMsg{progress: p})
			})
			j.finish(createDoneMsg{name: r.name, err: err})
		})
		return createStartedMsg{cancel: cancel, job: j}
	}
}

// enterRequest asks for the console to be handed to a shell in the virtual
// machine called name, in the home directory, until the shell ends.
type enterRequest struct{ name vm.Name }

func (r enterRequest) cmd(e *env) tea.Cmd {
	sh := &shell{e: e, name: r.name}
	return tea.Exec(sh, func(err error) tea.Msg {
		return sessionEndedMsg{name: r.name, result: sh.result, err: err}
	})
}

// shell is the tea.ExecCommand that runs a shell in a virtual machine on
// the console while the TUI is suspended.
type shell struct {
	e      *env
	name   vm.Name
	result app.SessionResult
}

// SetStdin, SetStdout and SetStderr ignore the streams of the program: the
// console of Options is used, because raw mode and the size are properties
// of the console handles.
func (*shell) SetStdin(io.Reader)  {}
func (*shell) SetStdout(io.Writer) {}
func (*shell) SetStderr(io.Writer) {}

// Run enters the virtual machine, starting it first if needed, and waits
// for the shell to end.
func (s *shell) Run() error {
	o := s.e.opts
	loc := o.Localizer
	fmt.Fprintf(o.Out, "%s\r\n", loc.Text(msgEntering, l10n.Data{"Name": s.name.String()}))
	// A reader whose pending read can be cancelled, so that no read is left
	// behind after the session that would swallow the first key press back
	// in the TUI. The session cancels it when it ends.
	in, err := uv.NewCancelReader(o.In)
	if err != nil {
		return l10n.Wrap(err, msgReadConsole, nil)
	}
	s.result, err = o.Service.Enter(s.e.ctx, s.name, app.SessionOptions{
		Stdin:    in,
		Stdout:   o.Out,
		Stderr:   o.Out,
		Terminal: o.NewTerminal(),
		Progress: func(p vm.Progress) {
			fmt.Fprintf(o.Out, "%s\r\n", consoleProgress(loc, p))
		},
	})
	// Closing only releases the reader; the session has ended either way.
	_ = in.Close()
	return err
}

// The texts written to the console while the TUI hands it to a shell.
var (
	msgEntering = &i18n.Message{
		ID:          "tui.entering",
		Description: "Written to the console before the shell of the virtual machine Name starts; Cago is the program.",
		Other:       "Entering {{.Name}}; exit the shell to return to Cago.",
	}
	msgStageProgress = &i18n.Message{
		ID:          "tui.stageProgress",
		Description: "Written to the console while a virtual machine boots before its shell starts; Stage describes the boot stage, such as \"Creating the disk\".",
		Other:       "{{.Stage}}…",
	}
	msgStageProgressHook = &i18n.Message{
		ID:          "tui.stageProgressHook",
		Description: "Written to the console while a virtual machine boots before its shell starts and runs Hook, the name of one of the user's hooks (commands run at fixed moments of the boot), such as \"install-node\".",
		Other:       "Running hook {{.Hook}}…",
	}
	msgReadConsole = &i18n.Message{
		ID:          "tui.readConsole",
		Description: "Error when the console cannot be read; the reason follows.",
		Other:       "read the console",
	}
)

// consoleProgress describes p, a step of booting before the shell starts, in
// the language of loc. A running hook is named in a sentence of its own, so
// that each of several hooks is told apart and translators see the whole
// sentence rather than a stage and a name joined.
func consoleProgress(loc *l10n.Localizer, p vm.Progress) string {
	if p.Stage == vm.StageRunningHooks && p.Hook != "" {
		return loc.Text(msgStageProgressHook, l10n.Data{"Hook": p.Hook})
	}
	return loc.Text(msgStageProgress, l10n.Data{"Stage": p.Stage.Text(loc)})
}
