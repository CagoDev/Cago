package tui

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"

	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

// model is the state of the TUI. Update never performs I/O: everything that
// involves app.Service is described by a request and turned into a command
// by perform.
type model struct {
	// perform turns a request into the command that carries it out.
	perform func(request) tea.Cmd
	// loc renders the texts.
	loc     *l10n.Localizer
	keys    keyMap
	help    help.Model
	styles  styles
	spinner spinner.Model
	// spinning reports whether the spinner is ticking.
	spinning bool

	width, height int

	// listSeq numbers the list requests; the request of Init is 1.
	listSeq int
	// listShown is the number of the list request whose result is shown.
	listShown int
	// loaded reports whether a list has arrived.
	loaded bool
	vms    []app.Info
	// cursor is the index of the selected virtual machine in vms.
	cursor int
	// busy holds the virtual machines that an operation is running on.
	busy map[vm.Name]task
	// status is the message about the last action, shown in the status
	// line.
	status string
	// statusErr reports whether status describes a failure.
	statusErr bool
	// selectNext, if not zero, is selected when the next list arrives.
	selectNext vm.Name
	// formOpen reports that form is shown.
	formOpen bool
	form     form
	// creation is the running Create, if any. It is shown instead of the
	// form, which stays open, so that it can be shown again if the Create
	// fails.
	creation *creation
	// confirming reports that the dialog asking whether to delete
	// confirmTarget is shown.
	confirming    bool
	confirmTarget app.Info
	// quitting reports that the program quits once no operation runs.
	quitting bool
	// errors are the full messages of failures not yet dismissed; the
	// first is shown in the error dialog.
	errors []string
	// problem describes what went wrong in the last list, if anything.
	problem string
}

// newModel returns the initial model, which shows its texts in the
// language of loc.
func newModel(loc *l10n.Localizer, perform func(request) tea.Cmd) model {
	return model{
		perform: perform,
		loc:     loc,
		keys:    newKeyMap(loc),
		help:    newHelp(),
		styles:  newStyles(),
		spinner: spinner.New(spinner.WithSpinner(spinner.Line)),
		listSeq: 1,
	}
}

// listedMsg carries the result of a listRequest.
type listedMsg struct {
	seq      int
	infos    []app.Info
	problems []error
	err      error
}

// op is an operation on a virtual machine that runs in the background.
type op int

const (
	opStart op = iota + 1
	opStop
	opDelete
	opSave
)

// opTexts are the messages about an operation.
type opTexts struct {
	// state shows the operation in the state column, such as "starting".
	state *i18n.Message
	// busy says that the operation is running on the virtual machine Name.
	busy *i18n.Message
	// done reports that the operation on the virtual machine Name has
	// finished.
	done *i18n.Message
	// failed reports that the operation on the virtual machine Name failed
	// for Reason.
	failed *i18n.Message
}

var (
	msgStateStarting = &i18n.Message{
		ID:          "tui.stateStarting",
		Description: "State column of the table while a virtual machine is being started; short.",
		Other:       "starting",
	}
	msgStateStartingStage = &i18n.Message{
		ID:          "tui.stateStartingStage",
		Description: "State column of the table while a virtual machine is being started; Stage is the boot stage in a few words, such as \"waiting for SSH\".",
		Other:       "starting ({{.Stage}})",
	}
	msgStateStartingHook = &i18n.Message{
		ID:          "tui.stateStartingHook",
		Description: "State column of the table while a virtual machine is being started and runs Hook, the name of one of the user's hooks (commands run at fixed moments of the boot), such as \"install-node\". Short.",
		Other:       "starting (hook {{.Hook}})",
	}
	msgStateStopping = &i18n.Message{
		ID:          "tui.stateStopping",
		Description: "State column of the table while a virtual machine is being stopped; short.",
		Other:       "stopping",
	}
	msgStateDeleting = &i18n.Message{
		ID:          "tui.stateDeleting",
		Description: "State column of the table while a virtual machine is being deleted; short.",
		Other:       "deleting",
	}
	msgStateSaving = &i18n.Message{
		ID:          "tui.stateSaving",
		Description: "State column of the table while the hardware of a virtual machine is being saved; short.",
		Other:       "saving",
	}

	msgBusyStarting = &i18n.Message{ID: "tui.busyStarting", Description: "Status line, when a key asks for an operation on a virtual machine that is being started.", Other: "{{.Name}} is busy starting; wait for it to finish"}
	msgBusyStopping = &i18n.Message{ID: "tui.busyStopping", Description: "Status line, when a key asks for an operation on a virtual machine that is being stopped.", Other: "{{.Name}} is busy stopping; wait for it to finish"}
	msgBusyDeleting = &i18n.Message{ID: "tui.busyDeleting", Description: "Status line, when a key asks for an operation on a virtual machine that is being deleted.", Other: "{{.Name}} is busy deleting; wait for it to finish"}
	msgBusySaving   = &i18n.Message{ID: "tui.busySaving", Description: "Status line, when a key asks for an operation on a virtual machine whose hardware is being saved.", Other: "{{.Name}} is busy saving; wait for it to finish"}

	msgStarted = &i18n.Message{ID: "tui.started", Description: "Status line, after a virtual machine has been started.", Other: "Started {{.Name}}"}
	msgStopped = &i18n.Message{ID: "tui.stopped", Description: "Status line, after a virtual machine has been stopped.", Other: "Stopped {{.Name}}"}
	msgDeleted = &i18n.Message{ID: "tui.deleted", Description: "Status line, after a virtual machine has been deleted.", Other: "Deleted {{.Name}}"}
	msgSaved   = &i18n.Message{ID: "tui.saved", Description: "Status line, after the hardware of a virtual machine has been saved.", Other: "Saved {{.Name}}"}

	msgSavedRunning = &i18n.Message{
		ID:          "tui.savedRunning",
		Description: "Status line, after the hardware of a running virtual machine has been saved.",
		Other:       "Saved {{.Name}}; the changes take effect on its next start",
	}
	msgStartAbandoned = &i18n.Message{
		ID:          "tui.startAbandoned",
		Description: "Status line, after the user cancelled waiting for a virtual machine to start.",
		Other:       "Stopped waiting for {{.Name}} to start; it may still be starting",
	}
	msgCreated = &i18n.Message{
		ID:          "tui.created",
		Description: "Status line, after a virtual machine has been created.",
		Other:       "Created {{.Name}}",
	}
	msgCreateCancelled = &i18n.Message{
		ID:          "tui.createCancelled",
		Description: "Status line, after the user cancelled the creation of a virtual machine.",
		Other:       "Cancelled the creation of {{.Name}}",
	}
	msgLeft = &i18n.Message{
		ID:          "tui.left",
		Description: "Status line, after the shell of a virtual machine has ended; Code is the exit code of the shell.",
		Other:       "Left {{.Name}} (exit code {{.Code}})",
	}
	msgListFailed = &i18n.Message{
		ID:          "tui.listFailed",
		Description: "Line below the table when the list of virtual machines cannot be read; Reason is the error.",
		Other:       "Cannot read the virtual machines: {{.Reason}}",
	}
	msgListWarning = &i18n.Message{
		ID:          "tui.listWarning",
		Description: "Line below the table; Problems are the problems found while listing the virtual machines.",
		Other:       "Warning: {{.Problems}}",
	}
	msgProblemSeparator = &i18n.Message{
		ID:          "tui.problemSeparator",
		Description: "Separates the problems in the warning line below the table, such as \"; \".",
		Other:       "; ",
	}
	msgQuittingRefused = &i18n.Message{
		ID:          "tui.quittingRefused",
		Description: "Status line, when a key asks for an operation while Cago waits to quit.",
		Other:       "Cago is quitting; no new operations are started",
	}
	msgQuitWaits = &i18n.Message{
		ID:          "tui.quitWaits",
		Description: "Status line, when the user asks to quit again while Cago waits for operations to end.",
		Other:       "Cago quits once the running operations have ended",
	}
	msgStoppingAlready = &i18n.Message{
		ID:          "tui.stoppingAlready",
		Description: "Status line, when the user asks to stop a virtual machine that is stopping.",
		Other:       "{{.Name}} is stopping already",
	}
	msgEnterStopping = &i18n.Message{
		ID:          "tui.enterStopping",
		Description: "Status line, when the user asks to enter the shell of a virtual machine that is stopping.",
		Other:       "{{.Name}} is stopping; enter it once it has stopped",
	}
	msgEnterLater = &i18n.Message{
		ID:          "tui.enterLater",
		Description: "Status line, when the user asks to enter the shell of a virtual machine that is being started.",
		Other:       "The shell of {{.Name}} opens once it has started",
	}
)

// texts returns the messages about o, which is one of the op constants.
func (o op) texts() opTexts {
	switch o {
	case opStart:
		return opTexts{state: msgStateStarting, busy: msgBusyStarting, done: msgStarted, failed: msgStartFailed}
	case opStop:
		return opTexts{state: msgStateStopping, busy: msgBusyStopping, done: msgStopped, failed: msgStopFailed}
	case opDelete:
		return opTexts{state: msgStateDeleting, busy: msgBusyDeleting, done: msgDeleted, failed: msgDeleteFailed}
	}
	return opTexts{state: msgStateSaving, busy: msgBusySaving, done: msgSaved, failed: msgSaveFailed}
}

// task is an operation running on a virtual machine.
type task struct {
	op op
	// The fields below are only used by a Start, which runs as a job.
	// stage is the last boot stage reported.
	stage vm.Stage
	// hook is the name of the hook that is running, reported with stage
	// vm.StageRunningHooks; empty for the other stages.
	hook string
	// cancel cancels the Start; nil until it has started.
	cancel context.CancelFunc
	job    *job
	// cancelled reports that the user cancelled the Start.
	cancelled bool
	// enter reports that the shell is entered once the Start has ended.
	enter bool
}

// startStartedMsg reports that a startRequest has started its Start.
type startStartedMsg struct {
	name   vm.Name
	cancel context.CancelFunc
	job    *job
}

// startProgressMsg reports that the Start of the virtual machine called
// name has reached stage; hook is the name of the hook that is running, for
// vm.StageRunningHooks, and empty otherwise.
type startProgressMsg struct {
	name  vm.Name
	stage vm.Stage
	hook  string
}

// opDoneMsg reports that op on the virtual machine called name has ended,
// with err if it failed.
type opDoneMsg struct {
	name vm.Name
	op   op
	err  error
}

// updateDoneMsg reports that the hardware of the virtual machine called
// name has been saved, or err if it could not be; running reports that the
// virtual machine runs and keeps its current hardware until its next start.
type updateDoneMsg struct {
	name    vm.Name
	running bool
	err     error
}

// sessionEndedMsg reports that the shell in the virtual machine called
// name has ended, or err if it could not be entered.
type sessionEndedMsg struct {
	name   vm.Name
	result app.SessionResult
	err    error
}

// tickMsg is the result of a tickRequest: time to refresh the list.
type tickMsg struct{}

// Init lists the virtual machines and starts the periodic refresh.
func (m model) Init() tea.Cmd {
	return tea.Batch(m.perform(listRequest{seq: 1}), m.perform(tickRequest{}))
}

// Update handles msg.
func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.help.SetWidth(msg.Width)
	case listedMsg:
		m = m.listed(msg)
	case tea.KeyPressMsg:
		switch {
		case len(m.errors) > 0:
			return m.errorKey(msg)
		case m.creation != nil:
			return m.createKey(msg)
		case m.confirming:
			return m.confirmKey(msg)
		case m.formOpen:
			return m.formKey(msg)
		}
		return m.listKey(msg)
	case startStartedMsg:
		t, ok := m.busy[msg.name]
		if !ok || t.op != opStart {
			return m, nil
		}
		t.cancel, t.job = msg.cancel, msg.job
		if t.cancelled {
			t.cancel()
		}
		m = m.setTask(msg.name, t)
		return m, t.job.wait()
	case startProgressMsg:
		t, ok := m.busy[msg.name]
		if !ok || t.job == nil {
			return m, nil
		}
		t.stage, t.hook = msg.stage, msg.hook
		m = m.setTask(msg.name, t)
		return m, t.job.wait()
	case opDoneMsg:
		t := m.busy[msg.name]
		m = m.setBusy(msg.name, 0)
		switch {
		case msg.op == opStart && errors.Is(msg.err, context.Canceled):
			m = m.report(m.text(msgStartAbandoned, msg.name))
		case msg.err != nil:
			m = m.fail(failure(m.loc, msg.op.texts().failed, msg.name, msg.err))
		case t.enter && !m.quitting:
			// Step 2 of entering: the virtual machine runs now.
			m, list := m.report("").refresh()
			return m, tea.Batch(list, m.perform(enterRequest{name: msg.name}))
		default:
			m = m.report(m.text(msg.op.texts().done, msg.name))
		}
		return m.settle()
	case createStartedMsg:
		if m.creation == nil {
			return m, nil
		}
		c := *m.creation
		c.cancel, c.job = msg.cancel, msg.job
		if c.cancelled {
			c.cancel()
		}
		m.creation = &c
		return m, c.job.wait()
	case createProgressMsg:
		if m.creation == nil {
			return m, nil
		}
		c := *m.creation
		c.progress = msg.progress
		m.creation = &c
		return m, c.job.wait()
	case createDoneMsg:
		m.creation = nil
		switch {
		case msg.err == nil:
			m.formOpen = false
			m.selectNext = msg.name
			m = m.report(m.text(msgCreated, msg.name))
		case errors.Is(msg.err, context.Canceled):
			m.formOpen = false
			m = m.report(m.text(msgCreateCancelled, msg.name))
		default:
			m = m.fail(failure(m.loc, msgCreateFailed, msg.name, msg.err))
		}
		return m.settle()
	case updateDoneMsg:
		m = m.setBusy(msg.name, 0)
		switch {
		case msg.err != nil:
			m = m.fail(failure(m.loc, msgSaveFailed, msg.name, msg.err))
		case msg.running:
			m = m.report(m.text(msgSavedRunning, msg.name))
		default:
			m = m.report(m.text(msgSaved, msg.name))
		}
		return m.settle()
	case sessionEndedMsg:
		if msg.err != nil {
			m = m.fail(failure(m.loc, msgEnterFailed, msg.name, msg.err))
		} else {
			// The TUI mounts no directory, so MountSkipped is never set.
			m = m.report(m.loc.Text(msgLeft, l10n.Data{"Name": msg.name.String(), "Code": msg.result.ExitCode}))
		}
		return m.refresh()
	case spinner.TickMsg:
		if !m.active() {
			m.spinning = false
			return m, nil
		}
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd
	case tickMsg:
		var list tea.Cmd
		m, list = m.refresh()
		return m, tea.Batch(list, m.perform(tickRequest{}))
	}
	return m, nil
}

// listed applies the result of a list.
func (m model) listed(msg listedMsg) model {
	if msg.seq <= m.listShown {
		return m
	}
	m.listShown = msg.seq
	if msg.err != nil {
		m.problem = m.loc.Text(msgListFailed, l10n.Data{"Reason": m.loc.Error(msg.err)})
		return m
	}
	selected, _ := m.selected()
	if !m.selectNext.IsZero() {
		selected.Name, m.selectNext = m.selectNext, vm.Name{}
	}
	m.loaded = true
	m.vms = msg.infos
	m.cursor = max(min(m.cursor, len(m.vms)-1), 0)
	for i, info := range m.vms {
		if info.Name == selected.Name {
			m.cursor = i
		}
	}
	m.problem = ""
	if len(msg.problems) > 0 {
		texts := make([]string, len(msg.problems))
		for i, p := range msg.problems {
			texts[i] = m.loc.Error(p)
		}
		problems := strings.Join(texts, m.loc.Text(msgProblemSeparator, nil))
		m.problem = m.loc.Text(msgListWarning, l10n.Data{"Problems": problems})
	}
	return m
}

// settle is called when an operation has ended: it quits if the program
// waits to quit and nothing runs any more, and refreshes the list
// otherwise.
func (m model) settle() (model, tea.Cmd) {
	if m.quitting && !m.active() {
		return m, tea.Quit
	}
	return m.refresh()
}

// refresh asks for the list of virtual machines.
func (m model) refresh() (model, tea.Cmd) {
	m.listSeq++
	return m, m.perform(listRequest{seq: m.listSeq})
}

// listKey handles a key press on the list screen.
func (m model) listKey(msg tea.KeyPressMsg) (model, tea.Cmd) {
	if m.quitting && key.Matches(msg, m.keys.New, m.keys.Edit, m.keys.Delete, m.keys.StartStop, m.keys.Enter) {
		return m.report(m.loc.Text(msgQuittingRefused, nil)), nil
	}
	switch {
	case key.Matches(msg, m.keys.Up):
		m.cursor = max(m.cursor-1, 0)
	case key.Matches(msg, m.keys.Down):
		m.cursor = max(min(m.cursor+1, len(m.vms)-1), 0)
	case key.Matches(msg, m.keys.StartStop):
		info, ok := m.idle()
		switch {
		case !ok:
			return m, nil
		case info.State == vm.Stopping:
			return m.report(m.text(msgStoppingAlready, info.Name)), nil
		case info.State == vm.Stopped:
			return m.begin(info.Name, opStart, startRequest{name: info.Name})
		}
		return m.begin(info.Name, opStop, stopRequest{name: info.Name})
	case key.Matches(msg, m.keys.Enter):
		return m.enter()
	case key.Matches(msg, m.keys.New):
		m.formOpen, m.form = true, newCreateForm(m.loc)
		return m.report(""), nil
	case key.Matches(msg, m.keys.Edit):
		if info, ok := m.idle(); ok {
			m.formOpen, m.form = true, newEditForm(m.loc, info)
			return m.report(""), nil
		}
	case key.Matches(msg, m.keys.Delete):
		if info, ok := m.idle(); ok {
			m.confirming, m.confirmTarget = true, info
		}
	case key.Matches(msg, m.keys.Cancel):
		if info, ok := m.selected(); ok {
			if t, busy := m.busy[info.Name]; busy && t.op == opStart {
				m = m.cancelStart(info.Name)
			}
		}
	case key.Matches(msg, m.keys.Quit):
		return m.quit(msg.String() == "ctrl+c")
	}
	return m, nil
}

// enter enters the shell of the selected virtual machine. One that does not
// run is started first, as a background operation like any other, so that
// the console stays with the TUI while it boots; the terminal is handed
// over only once the virtual machine runs.
func (m model) enter() (model, tea.Cmd) {
	info, ok := m.selected()
	if !ok {
		return m, nil
	}
	if t, busy := m.busy[info.Name]; busy && t.op == opStart && !t.cancelled {
		t.enter = true
		return m.setTask(info.Name, t).report(m.text(msgEnterLater, info.Name)), nil
	}
	if info, ok = m.idle(); !ok {
		return m, nil
	}
	switch info.State {
	case vm.Running:
		return m.report(""), m.perform(enterRequest{name: info.Name})
	case vm.Stopping:
		return m.report(m.text(msgEnterStopping, info.Name)), nil
	}
	m, cmd := m.begin(info.Name, opStart, startRequest{name: info.Name})
	t := m.busy[info.Name]
	t.enter = true
	return m.setTask(info.Name, t), cmd
}

// formKey handles a key press in a form.
func (m model) formKey(msg tea.KeyPressMsg) (model, tea.Cmd) {
	switch {
	case msg.String() == "ctrl+c":
		return m.quit(true)
	case key.Matches(msg, m.keys.Cancel):
		m.formOpen = false
		return m.report(""), nil
	case key.Matches(msg, m.keys.Submit):
		m = m.report("") // the error of an earlier attempt is out of date
		var (
			name vm.Name
			spec vm.Spec
			ok   bool
		)
		m.form, name, spec, ok = m.form.submit()
		if !ok {
			return m, nil
		}
		if !m.form.creating() {
			m.formOpen = false
			return m.begin(name, opSave, updateRequest{name: name, spec: spec})
		}
		m.creation = &creation{name: name}
		m, spin := m.spin()
		return m, tea.Batch(m.perform(createRequest{name: name, spec: spec}), spin)
	case key.Matches(msg, m.keys.Next):
		m.form = m.form.move(1)
		return m, nil
	case key.Matches(msg, m.keys.Prev):
		m.form = m.form.move(-1)
		return m, nil
	}
	var cmd tea.Cmd
	m.form, cmd = m.form.update(msg)
	return m, cmd
}

// errorKey handles a key press in the error dialog.
func (m model) errorKey(msg tea.KeyPressMsg) (model, tea.Cmd) {
	switch {
	case msg.String() == "ctrl+c":
		return m.quit(true)
	case key.Matches(msg, m.keys.Dismiss):
		m.errors = m.errors[1:]
	}
	return m, nil
}

// confirmKey handles a key press in the dialog that confirms a deletion.
func (m model) confirmKey(msg tea.KeyPressMsg) (model, tea.Cmd) {
	switch {
	case msg.String() == "ctrl+c":
		m.confirming = false
		return m.quit(true)
	case key.Matches(msg, m.keys.Yes):
		m.confirming = false
		name := m.confirmTarget.Name
		return m.begin(name, opDelete, deleteRequest{name: name})
	case key.Matches(msg, m.keys.No):
		m.confirming = false
	}
	return m, nil
}

// selected returns the selected virtual machine, if there is one.
func (m model) selected() (app.Info, bool) {
	if m.cursor < 0 || m.cursor >= len(m.vms) {
		return app.Info{}, false
	}
	return m.vms[m.cursor], true
}

// quit quits the program, or, if operations are running, waits for them:
// it cancels those that only wait (a Create, which then rolls back, and
// a Start, whose boot goes on in the agent) and lets the others finish.
// While it waits, new operations are refused; force, a second ctrl+c,
// quits at once.
func (m model) quit(force bool) (model, tea.Cmd) {
	if !m.active() || (m.quitting && force) {
		return m, tea.Quit
	}
	if m.quitting {
		return m.report(m.loc.Text(msgQuitWaits, nil)), nil
	}
	m.quitting = true
	if m.creation != nil {
		m = m.cancelCreate()
	}
	for name, t := range m.busy {
		if t.op == opStart {
			m = m.cancelStart(name)
		}
	}
	return m, nil
}

// cancelStart cancels the Start of the virtual machine called name.
func (m model) cancelStart(name vm.Name) model {
	t := m.busy[name]
	t.cancelled = true
	if t.cancel != nil {
		t.cancel()
	}
	return m.setTask(name, t)
}

// running returns the number of operations running.
func (m model) running() int {
	n := len(m.busy)
	if m.creation != nil {
		n++
	}
	return n
}

// active reports whether an operation is running.
func (m model) active() bool {
	return m.running() > 0
}

// begin marks the virtual machine called name as busy with o and asks for
// req, which carries o out.
func (m model) begin(name vm.Name, o op, req request) (model, tea.Cmd) {
	m = m.setBusy(name, o).report("")
	m, spin := m.spin()
	return m, tea.Batch(m.perform(req), spin)
}

// spin starts the spinner unless it is running.
func (m model) spin() (model, tea.Cmd) {
	if m.spinning {
		return m, nil
	}
	m.spinning = true
	return m, m.spinner.Tick
}

// idle returns the selected virtual machine if no operation is running on
// it. If one is, it says so in the status line.
func (m *model) idle() (app.Info, bool) {
	info, ok := m.selected()
	if !ok {
		return app.Info{}, false
	}
	if t, busy := m.busy[info.Name]; busy {
		*m = m.report(m.text(t.op.texts().busy, info.Name))
		return app.Info{}, false
	}
	return info, true
}

// setBusy marks the virtual machine called name as busy with a new task
// for o, or as not busy if o is zero.
func (m model) setBusy(name vm.Name, o op) model {
	if o == 0 {
		busy := maps.Clone(m.busy)
		delete(busy, name)
		m.busy = busy
		return m
	}
	return m.setTask(name, task{op: o})
}

// setTask records t as the task running on the virtual machine called
// name. The map is copied, so that models share no state.
func (m model) setTask(name vm.Name, t task) model {
	busy := maps.Clone(m.busy)
	if busy == nil {
		busy = map[vm.Name]task{}
	}
	busy[name] = t
	m.busy = busy
	return m
}

// text renders msg, whose only template field Name is the virtual machine
// called name.
func (m model) text(msg *i18n.Message, name vm.Name) string {
	return m.loc.Text(msg, l10n.Data{"Name": name.String()})
}

// report shows text in the status line.
func (m model) report(text string) model {
	m.status, m.statusErr = text, false
	return m
}

// fail shows text, which describes a failure, in the status line and in
// full in the error dialog.
func (m model) fail(text string) model {
	m.status, m.statusErr = text, true
	m.errors = append(slices.Clip(m.errors), text)
	return m
}
