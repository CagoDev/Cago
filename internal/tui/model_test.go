package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/vm"
)

func TestInitListsAndSchedulesRefresh(t *testing.T) {
	t.Parallel()
	m := newTestModel()
	cmd := m.Init()
	if !hasRequest(cmd, listRequest{seq: 1}) {
		t.Errorf("Init requests %v, want a list", requestsOf(cmd))
	}
	if !hasRequest(cmd, tickRequest{}) {
		t.Errorf("Init requests %v, want a refresh tick", requestsOf(cmd))
	}
}

func TestTickRefreshesAndSchedulesNextTick(t *testing.T) {
	t.Parallel()
	m, cmd := update(t, newTestModel(), tickMsg{})
	if !hasRequest(cmd, listRequest{seq: 2}) {
		t.Errorf("tick requests %v, want list 2", requestsOf(cmd))
	}
	if !hasRequest(cmd, tickRequest{}) {
		t.Errorf("tick requests %v, want the next tick", requestsOf(cmd))
	}
	if m.listSeq != 2 {
		t.Errorf("listSeq = %d, want 2", m.listSeq)
	}
}

func TestStaleListIsIgnored(t *testing.T) {
	t.Parallel()
	m, _ := update(t, newTestModel(), tickMsg{}) // list 2 is outstanding
	m, _ = update(t, m, listedMsg{seq: 2, infos: twoVMs(t)})
	m, _ = update(t, m, listedMsg{seq: 1, infos: nil})
	if len(m.vms) != 2 {
		t.Errorf("after a stale list, %d VMs are shown, want 2", len(m.vms))
	}
}

func TestMoveSelection(t *testing.T) {
	t.Parallel()
	tests := []struct {
		keys []string
		want int
	}{
		{nil, 0},
		{[]string{"j"}, 1},
		{[]string{"down"}, 1},
		{[]string{"j", "j", "j"}, 1}, // stays on the last row
		{[]string{"j", "k"}, 0},
		{[]string{"j", "up"}, 0},
		{[]string{"k"}, 0}, // stays on the first row
	}
	for _, tt := range tests {
		m := listed(t, newTestModel(), twoVMs(t))
		m, _ = keys(t, m, tt.keys...)
		if m.cursor != tt.want {
			t.Errorf("after %v, cursor = %d, want %d", tt.keys, m.cursor, tt.want)
		}
	}
}

func TestSelectionFollowsNameAcrossRefresh(t *testing.T) {
	t.Parallel()
	vms := twoVMs(t)
	m := listed(t, newTestModel(), vms)
	m, _ = keys(t, m, "j") // work
	m, _ = update(t, m, tickMsg{})
	added := append([]app.Info{{Name: mustName(t, "alpha"), Spec: vm.DefaultSpec()}}, vms...)
	m = listed(t, m, added)
	if got := m.vms[m.cursor].Name.String(); got != "work" {
		t.Errorf("after a VM was added before it, %q is selected, want work", got)
	}
	m, _ = update(t, m, tickMsg{})
	m = listed(t, m, added[:2]) // work is gone
	if m.cursor != 1 {
		t.Errorf("after the selected VM went away, cursor = %d, want 1 (the last row)", m.cursor)
	}
}

func TestQuit(t *testing.T) {
	t.Parallel()
	for _, k := range []string{"q", "ctrl+c"} {
		_, cmd := keys(t, listed(t, newTestModel(), twoVMs(t)), k)
		if !quits(cmd) {
			t.Errorf("%s does not quit", k)
		}
	}
}

func TestStartStoppedVM(t *testing.T) {
	t.Parallel()
	m := listed(t, newTestModel(), twoVMs(t))
	m, cmd := keys(t, m, "j", "s") // work is stopped
	if !hasRequest(cmd, startRequest{name: mustName(t, "work")}) {
		t.Errorf("s on a stopped VM requests %v, want a start", requestsOf(cmd))
	}
	if got := m.busy[mustName(t, "work")].op; got != opStart {
		t.Errorf("busy[work] = %v, want starting", got)
	}
}

func TestStopRunningOrStartingVM(t *testing.T) {
	t.Parallel()
	for _, state := range []vm.State{vm.Running, vm.Starting} {
		infos := []app.Info{{Name: mustName(t, "dev"), Spec: vm.DefaultSpec(), State: state}}
		m, cmd := keys(t, listed(t, newTestModel(), infos), "s")
		if !hasRequest(cmd, stopRequest{name: mustName(t, "dev")}) {
			t.Errorf("s on a %v VM requests %v, want a stop", state, requestsOf(cmd))
		}
		if got := m.busy[mustName(t, "dev")].op; got != opStop {
			t.Errorf("s on a %v VM: busy = %v, want stopping", state, got)
		}
	}
}

func TestStartStopRefusedWhileBusyOrStopping(t *testing.T) {
	t.Parallel()
	dev := mustName(t, "dev")
	busy := listed(t, newTestModel(), []app.Info{{Name: dev, Spec: vm.DefaultSpec(), State: vm.Stopped}})
	busy, _ = keys(t, busy, "s") // starting
	stopping := listed(t, newTestModel(), []app.Info{{Name: dev, Spec: vm.DefaultSpec(), State: vm.Stopping}})
	for name, m := range map[string]model{"busy": busy, "stopping": stopping} {
		m, cmd := keys(t, m, "s")
		if reqs := requestsOf(cmd); len(reqs) != 0 {
			t.Errorf("%s: s requests %v, want nothing", name, reqs)
		}
		if m.status == "" {
			t.Errorf("%s: s leaves no status message", name)
		}
	}
}

func TestOperationDone(t *testing.T) {
	t.Parallel()
	work := mustName(t, "work")
	m := listed(t, newTestModel(), twoVMs(t))
	m, _ = keys(t, m, "j", "s")
	m, cmd := update(t, m, opDoneMsg{name: work, op: opStart})
	if _, busy := m.busy[work]; busy {
		t.Error("work is still busy after its start finished")
	}
	if !hasRequest(cmd, listRequest{seq: m.listSeq}) || m.listSeq != 2 {
		t.Errorf("finished start requests %v, want list 2", requestsOf(cmd))
	}
	if want := "Started work"; m.status != want {
		t.Errorf("status = %q, want %q", m.status, want)
	}
}

func TestOperationFailedShowsFriendlyError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		keys []string // select the VM and start the operation
		op   op
		err  error
		want string
	}{
		{[]string{"j", "s"}, opStart, fmt.Errorf("start work: %w", app.ErrNotFound), "Could not start work: it does not exist any more"},
		{[]string{"s"}, opStop, fmt.Errorf("x: %w", app.ErrBusy), "Could not stop dev: another operation is using it; try again later"},
		{[]string{"j", "s"}, opStart, fmt.Errorf("x: %w", app.ErrNotRunning), "Could not start work: it is not running"},
		{[]string{"j", "s"}, opStart, errors.New("boot timed out\nsee the log"), "Could not start work: boot timed out\nsee the log"},
		{[]string{"d", "y"}, opDelete, errors.New("disk in use"), "Could not delete dev: disk in use"},
	}
	for _, tt := range tests {
		m := listed(t, newTestModel(), twoVMs(t))
		m, _ = keys(t, m, tt.keys...)
		info, _ := m.selected()
		if m.busy[info.Name].op != tt.op {
			t.Fatalf("%v did not start %v", tt.keys, tt.op)
		}
		m, _ = update(t, m, opDoneMsg{name: info.Name, op: tt.op, err: tt.err})
		if m.status != tt.want || !m.statusErr {
			t.Errorf("%v failing with %q: status = %q (error %v), want %q", tt.op, tt.err, m.status, m.statusErr, tt.want)
		}
		if len(m.errors) != 1 || m.errors[0] != tt.want {
			t.Errorf("%v failing with %q: error dialog %q, want %q", tt.op, tt.err, m.errors, tt.want)
		}
	}
}

func TestOperationStartsSpinner(t *testing.T) {
	t.Parallel()
	m := listed(t, newTestModel(), twoVMs(t))
	_, cmd := keys(t, m, "s")
	for _, msg := range run(cmd) {
		if _, ok := msg.(spinner.TickMsg); ok {
			return
		}
	}
	t.Errorf("starting an operation yields %v, want a spinner tick", run(cmd))
}

func TestSpinnerStopsWhenIdle(t *testing.T) {
	t.Parallel()
	m := listed(t, newTestModel(), twoVMs(t))
	m, cmd := keys(t, m, "s")
	var tick tea.Msg
	for _, msg := range run(cmd) {
		if _, ok := msg.(spinner.TickMsg); ok {
			tick = msg
		}
	}
	m, _ = update(t, m, opDoneMsg{name: mustName(t, "dev"), op: opStop}) // s stopped dev
	m, cmd = update(t, m, tick)
	if cmd != nil || m.spinning {
		t.Error("the spinner keeps ticking when nothing is busy")
	}
	// A new operation starts it again.
	if _, cmd = keys(t, m, "s"); !slices.ContainsFunc(run(cmd), func(msg tea.Msg) bool {
		_, ok := msg.(spinner.TickMsg)
		return ok
	}) {
		t.Error("the spinner does not start again for a new operation")
	}
}

func TestQuitWaitsForOperations(t *testing.T) {
	t.Parallel()
	m := listed(t, newTestModel(), twoVMs(t))
	m, _ = keys(t, m, "s") // dev stopping
	m, cmd := keys(t, m, "q")
	if quits(cmd) {
		t.Fatal("q quits while an operation is running")
	}
	if !m.quitting {
		t.Error("q while busy does not wait to quit")
	}
	_, cmd = update(t, m, opDoneMsg{name: mustName(t, "dev"), op: opStop})
	if !quits(cmd) {
		t.Error("the program does not quit once the last operation has finished")
	}
	// A second ctrl+c does not wait.
	if _, cmd = keys(t, m, "ctrl+c"); !quits(cmd) {
		t.Error("ctrl+c while waiting to quit does not quit")
	}
}

func TestConfirmDelete(t *testing.T) {
	t.Parallel()
	dev := mustName(t, "dev")
	m := listed(t, newTestModel(), twoVMs(t))
	m, _ = keys(t, m, "d")
	if !m.confirming {
		t.Fatal("d does not ask for confirmation")
	}
	// Other keys, q included, are ignored while the dialog is shown.
	m, cmd := keys(t, m, "q")
	if quits(cmd) || len(requestsOf(cmd)) != 0 || !m.confirming {
		t.Fatal("q in the confirmation dialog is not ignored")
	}
	for _, no := range []string{"n", "esc"} {
		m, cmd := keys(t, m, no)
		if m.confirming || len(requestsOf(cmd)) != 0 {
			t.Errorf("%s does not cancel the deletion", no)
		}
	}
	m, cmd = keys(t, m, "y")
	if m.confirming {
		t.Error("the dialog stays open after y")
	}
	if !hasRequest(cmd, deleteRequest{name: dev}) {
		t.Errorf("y requests %v, want a delete", requestsOf(cmd))
	}
	if m.busy[dev].op != opDelete {
		t.Errorf("busy[dev] = %v, want deleting", m.busy[dev].op)
	}
	m, _ = update(t, m, opDoneMsg{name: dev, op: opDelete})
	if want := "Deleted dev"; m.status != want {
		t.Errorf("status = %q, want %q", m.status, want)
	}
}

func TestEnterShell(t *testing.T) {
	t.Parallel()
	dev := mustName(t, "dev")
	m := listed(t, newTestModel(), twoVMs(t))
	m, cmd := keys(t, m, "enter")
	if !hasRequest(cmd, enterRequest{name: dev}) {
		t.Fatalf("enter requests %v, want to enter dev", requestsOf(cmd))
	}
	tests := []struct {
		msg     sessionEndedMsg
		want    string
		wantErr bool
	}{
		{sessionEndedMsg{name: dev, result: app.SessionResult{ExitCode: 0}}, "Left dev (exit code 0)", false},
		{sessionEndedMsg{name: dev, result: app.SessionResult{ExitCode: 130}}, "Left dev (exit code 130)", false},
		{sessionEndedMsg{name: dev, err: errors.New("boot timed out")}, "Could not enter dev: boot timed out", true},
	}
	for _, tt := range tests {
		got, cmd := update(t, m, tt.msg)
		if got.status != tt.want || got.statusErr != tt.wantErr {
			t.Errorf("after %+v: status = %q (error %v), want %q (error %v)", tt.msg, got.status, got.statusErr, tt.want, tt.wantErr)
		}
		if !hasRequest(cmd, listRequest{seq: got.listSeq}) {
			t.Errorf("after %+v: requests %v, want a list", tt.msg, requestsOf(cmd))
		}
	}
}

func TestEnterRefusedWhileBusy(t *testing.T) {
	t.Parallel()
	m := listed(t, newTestModel(), twoVMs(t))
	m, _ = keys(t, m, "s")
	m, cmd := keys(t, m, "enter")
	if reqs := requestsOf(cmd); len(reqs) != 0 {
		t.Errorf("enter on a busy VM requests %v, want nothing", reqs)
	}
	if m.status == "" {
		t.Error("enter on a busy VM says nothing")
	}
}

func TestActionsOnEmptyListDoNothing(t *testing.T) {
	t.Parallel()
	for _, k := range []string{"e", "d", "s", "enter", "j", "k"} {
		m, cmd := keys(t, listed(t, newTestModel(), nil), k)
		if reqs := requestsOf(cmd); len(reqs) != 0 || m.formOpen || m.confirming {
			t.Errorf("%s on an empty list: requests %v, form %v, dialog %v", k, reqs, m.formOpen, m.confirming)
		}
	}
}

// starting returns m after s started name, which must be stopped, with the
// Start running as the returned job; cancelled reports whether it was
// cancelled.
func starting(t *testing.T, m model, name vm.Name, k string) (model, *job, *bool) {
	t.Helper()
	m, cmd := keys(t, m, k)
	if !hasRequest(cmd, startRequest{name: name}) {
		t.Fatalf("%s requests %v, want to start %v", k, requestsOf(cmd), name)
	}
	j, cancelled := newJob(), new(bool)
	m, cmd = update(t, m, startStartedMsg{name: name, cancel: func() { *cancelled = true }, job: j})
	if cmd == nil {
		t.Fatal("startStartedMsg does not wait for the progress of the Start")
	}
	return m, j, cancelled
}

func TestStartShowsStageAndCanBeCancelled(t *testing.T) {
	t.Parallel()
	work := mustName(t, "work")
	m := listed(t, sized(t, newTestModel()), twoVMs(t))
	m, _ = keys(t, m, "j")
	m, j, cancelled := starting(t, m, work, "s")
	m, cmd := next(t, m, j, startProgressMsg{name: work, stage: vm.StageWaitingForSSH})
	if cmd == nil {
		t.Error("boot progress does not wait for more")
	}
	if want := "| starting (waiting for SSH)"; !strings.Contains(screen(m), want) {
		t.Errorf("the row does not show %q:\n%s", want, screen(m))
	}
	m, _ = keys(t, m, "esc")
	if !*cancelled {
		t.Fatal("esc does not cancel the Start of the selected VM")
	}
	m, _ = next(t, m, j, opDoneMsg{name: work, op: opStart, err: fmt.Errorf("start work: %w", context.Canceled)})
	if want := "Stopped waiting for work to start; it may still be starting"; m.status != want || m.statusErr || len(m.errors) != 0 {
		t.Errorf("status = %q (error %v, dialog %q), want %q", m.status, m.statusErr, m.errors, want)
	}
}

func TestStartShowsEveryStageInShortWords(t *testing.T) {
	t.Parallel()
	work := mustName(t, "work")
	tests := []struct {
		stage vm.Stage
		want  string
	}{
		{vm.StageDownloadingImage, "| starting (downloading image)"},
		{vm.StageCreatingDisk, "| starting (creating disk)"},
		{vm.StageStartingVM, "| starting (starting VM)"},
		{vm.StageWaitingForSSH, "| starting (waiting for SSH)"},
		{vm.StageProvisioning, "| starting (first-boot setup)"},
		// Without a hook's name (see TestStartShowsTheRunningHook).
		{vm.StageRunningHooks, "| starting (running hooks)"},
	}
	for _, tt := range tests {
		m := listed(t, sized(t, newTestModel()), twoVMs(t))
		m, _ = keys(t, m, "j")
		m, j, _ := starting(t, m, work, "s")
		m, _ = next(t, m, j, startProgressMsg{name: work, stage: tt.stage})
		if !strings.Contains(screen(m), tt.want) {
			t.Errorf("stage %v: the row does not show %q:\n%s", tt.stage, tt.want, screen(m))
		}
	}
}

func TestStartShowsTheRunningHook(t *testing.T) {
	t.Parallel()
	work := mustName(t, "work")
	m := listed(t, sized(t, newTestModel()), twoVMs(t))
	m, _ = keys(t, m, "j")
	m, j, _ := starting(t, m, work, "s")
	m, cmd := next(t, m, j, startProgressMsg{name: work, stage: vm.StageRunningHooks, hook: "install-node"})
	if cmd == nil {
		t.Error("hook progress does not wait for more")
	}
	if want := "| starting (hook install-node)"; !strings.Contains(screen(m), want) {
		t.Errorf("the row does not show %q:\n%s", want, screen(m))
	}
	// Every hook is reported in turn; the row follows.
	m, _ = next(t, m, j, startProgressMsg{name: work, stage: vm.StageRunningHooks, hook: "warm-cache"})
	if want := "| starting (hook warm-cache)"; !strings.Contains(screen(m), want) {
		t.Errorf("the row does not show %q:\n%s", want, screen(m))
	}
	// A later stage has no hook, and the name of the last one goes away.
	m, _ = next(t, m, j, startProgressMsg{name: work, stage: vm.StageWaitingForSSH})
	if got := screen(m); !strings.Contains(got, "| starting (waiting for SSH)") || strings.Contains(got, "warm-cache") {
		t.Errorf("the row does not show the stage without the hook:\n%s", got)
	}
}

func TestErrorDialog(t *testing.T) {
	t.Parallel()
	dev, work := mustName(t, "dev"), mustName(t, "work")
	m := listed(t, newTestModel(), twoVMs(t))
	m, _ = keys(t, m, "s", "j", "s") // stop dev, start work
	m, _ = update(t, m, opDoneMsg{name: dev, op: opStop, err: errors.New("one")})
	m, _ = update(t, m, opDoneMsg{name: work, op: opStart, err: errors.New("two")})
	// Other keys are ignored while the dialog is shown.
	m, cmd := keys(t, m, "d")
	if m.confirming || len(requestsOf(cmd)) != 0 {
		t.Error("d is not ignored while an error is shown")
	}
	m, _ = keys(t, m, "enter")
	if len(m.errors) != 1 || m.errors[0] != "Could not start work: two" {
		t.Fatalf("after enter, errors = %q, want the second one", m.errors)
	}
	m, _ = keys(t, m, "esc")
	if len(m.errors) != 0 {
		t.Fatalf("after esc, errors = %q, want none", m.errors)
	}
	if !strings.Contains(screen(m), "↑/↓ move") {
		t.Errorf("the list keys are not shown again:\n%s", screen(m))
	}
	// ctrl+c in the dialog quits as everywhere.
	m, _ = keys(t, m, "s")
	m, _ = update(t, m, opDoneMsg{name: work, op: opStart, err: errors.New("three")})
	if _, cmd := keys(t, m, "ctrl+c"); !quits(cmd) {
		t.Error("ctrl+c in the error dialog does not quit")
	}
}

func TestEnterStartsStoppedVMFirst(t *testing.T) {
	t.Parallel()
	work := mustName(t, "work")
	m := listed(t, newTestModel(), twoVMs(t))
	m, _ = keys(t, m, "j")
	m, j, _ := starting(t, m, work, "enter")
	if m.busy[work].op != opStart {
		t.Fatal("enter on a stopped VM does not start it as a background operation")
	}
	m, cmd := next(t, m, j, opDoneMsg{name: work, op: opStart})
	if !hasRequest(cmd, enterRequest{name: work}) {
		t.Errorf("after the start, requests %v, want to enter work", requestsOf(cmd))
	}
	if _, busy := m.busy[work]; busy {
		t.Error("work stays busy after its start")
	}
}

func TestEnterAfterFailedOrCancelledStartDoesNotEnter(t *testing.T) {
	t.Parallel()
	work := mustName(t, "work")
	for _, err := range []error{errors.New("boot timed out"), context.Canceled} {
		m := listed(t, newTestModel(), twoVMs(t))
		m, _ = keys(t, m, "j")
		m, j, _ := starting(t, m, work, "enter")
		_, cmd := next(t, m, j, opDoneMsg{name: work, op: opStart, err: err})
		if hasRequest(cmd, enterRequest{name: work}) {
			t.Errorf("after a start that ended with %v, the VM is entered", err)
		}
	}
}

func TestEnterWhileStartingEntersOnceStarted(t *testing.T) {
	t.Parallel()
	work := mustName(t, "work")
	m := listed(t, newTestModel(), twoVMs(t))
	m, _ = keys(t, m, "j")
	m, j, _ := starting(t, m, work, "s")
	m, cmd := keys(t, m, "enter")
	if reqs := requestsOf(cmd); len(reqs) != 0 {
		t.Errorf("enter while starting requests %v, want nothing yet", reqs)
	}
	_, cmd = next(t, m, j, opDoneMsg{name: work, op: opStart})
	if !hasRequest(cmd, enterRequest{name: work}) {
		t.Errorf("after the start, requests %v, want to enter work", requestsOf(cmd))
	}
}

func TestEnterRefusedWhileStopping(t *testing.T) {
	t.Parallel()
	dev := mustName(t, "dev")
	m := listed(t, newTestModel(), []app.Info{{Name: dev, Spec: vm.DefaultSpec(), State: vm.Stopping}})
	m, cmd := keys(t, m, "enter")
	if reqs := requestsOf(cmd); len(reqs) != 0 || m.status == "" {
		t.Errorf("enter on a stopping VM: requests %v, status %q", reqs, m.status)
	}
}

func TestEnterFailureIsShownInDialog(t *testing.T) {
	t.Parallel()
	dev := mustName(t, "dev")
	m := listed(t, newTestModel(), twoVMs(t))
	m, _ = keys(t, m, "enter") // dev is running
	m, _ = update(t, m, sessionEndedMsg{name: dev, err: errors.New("connection reset")})
	if want := "Could not enter dev: connection reset"; len(m.errors) != 1 || m.errors[0] != want {
		t.Errorf("error dialog %q, want %q", m.errors, want)
	}
}

func TestWaitingToQuit(t *testing.T) {
	t.Parallel()
	dev, work := mustName(t, "dev"), mustName(t, "work")
	m := listed(t, newTestModel(), twoVMs(t))
	m, _ = keys(t, m, "s", "j") // stop dev
	m, _, cancelled := starting(t, m, work, "s")
	m, cmd := keys(t, m, "q")
	if quits(cmd) {
		t.Fatal("q quits while operations run")
	}
	if !*cancelled {
		t.Error("quitting does not cancel the Start, which only waits for the boot")
	}
	hint := "Waiting for 2 operations to finish; press ctrl+c again to quit now"
	if !strings.Contains(screen(m), hint) {
		t.Errorf("the screen does not show %q:\n%s", hint, screen(m))
	}
	// New actions are refused, and q does not quit at once.
	for _, k := range []string{"n", "e", "d", "s", "enter", "q"} {
		got, cmd := keys(t, m, k)
		if quits(cmd) || len(requestsOf(cmd)) != 0 || got.formOpen || got.confirming {
			t.Errorf("%s while waiting to quit is not refused", k)
		}
		if got.status == m.status {
			t.Errorf("%s while waiting to quit says nothing", k)
		}
	}
	// The hint stays while operations end.
	m, _ = update(t, m, opDoneMsg{name: dev, op: opStop})
	if hint := "Waiting for 1 operation to finish; press ctrl+c again to quit now"; !strings.Contains(screen(m), hint) {
		t.Errorf("the screen does not show %q:\n%s", hint, screen(m))
	}
	if _, cmd := keys(t, m, "ctrl+c"); !quits(cmd) {
		t.Error("a second ctrl+c does not quit")
	}
	if _, cmd := update(t, m, opDoneMsg{name: work, op: opStart, err: context.Canceled}); !quits(cmd) {
		t.Error("the program does not quit once the last operation has ended")
	}
}

func TestCtrlCInConfirmationQuits(t *testing.T) {
	t.Parallel()
	m := listed(t, newTestModel(), twoVMs(t))
	if _, cmd := keys(t, m, "d", "ctrl+c"); !quits(cmd) {
		t.Error("ctrl+c in the confirmation dialog does not quit")
	}
	// As everywhere, it waits for running operations first.
	m, _ = keys(t, m, "j", "s", "k", "d", "ctrl+c")
	if !m.quitting {
		t.Error("ctrl+c in the confirmation dialog does not wait for the running operation")
	}
}
