package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

// creating returns a model that runs the Create of box, started, whose
// progress and end come from the returned job; cancelled reports whether it
// was cancelled.
func creating(t *testing.T) (m model, j *job, cancelled *bool) {
	t.Helper()
	m = listed(t, sized(t, newTestModel()), twoVMs(t))
	m, _ = keys(t, m, "n")
	m = fillForm(t, m, "box", "2", "4GiB", "20GiB")
	m, _ = keys(t, m, "enter")
	j = newJob()
	cancelled = new(bool)
	m, cmd := update(t, m, createStartedMsg{cancel: func() { *cancelled = true }, job: j})
	if cmd == nil {
		t.Fatal("createStartedMsg does not wait for the progress of the Create")
	}
	return m, j, cancelled
}

// next delivers msg, the next progress or the end of a job, to m, as the
// command that waits for the job would.
func next(t *testing.T, m model, j *job, msg tea.Msg) (model, tea.Cmd) {
	t.Helper()
	switch msg.(type) {
	case createDoneMsg, opDoneMsg:
		j.finish(msg)
	default:
		j.report(msg)
	}
	return update(t, m, j.wait()())
}

func TestViewCreatingDownload(t *testing.T) {
	t.Parallel()
	m, j, _ := creating(t)
	m, cmd := next(t, m, j, createProgressMsg{app.CreateProgress{Stage: vm.StageDownloadingImage, Done: 120 * 1 << 20, Total: 600 * 1 << 20}})
	if cmd == nil {
		t.Error("a progress message does not wait for the next event")
	}
	checkGolden(t, m, "creating-download")
}

func TestCreateProgressText(t *testing.T) {
	t.Parallel()
	tests := []struct {
		p    app.CreateProgress
		want string
	}{
		{app.CreateProgress{}, "Preparing…"},
		{app.CreateProgress{Stage: vm.StageDownloadingImage, Done: 512, Total: -1}, "Downloading the base image: 512 B"},
		{app.CreateProgress{Stage: vm.StageDownloadingImage, Done: 1536, Total: 3 << 30}, "Downloading the base image: 1.5 KiB of 3.0 GiB (0%)"},
		{app.CreateProgress{Stage: vm.StageCreatingDisk}, "Creating the disk"},
	}
	for _, tt := range tests {
		if got := progressText(l10n.New(), tt.p); got != tt.want {
			t.Errorf("progressText(%+v) = %q, want %q", tt.p, got, tt.want)
		}
	}
}

func TestCreateCancel(t *testing.T) {
	t.Parallel()
	m, _, cancelled := creating(t)
	m, _ = keys(t, m, "esc")
	if !*cancelled {
		t.Error("esc does not cancel the Create")
	}
	if !strings.Contains(screen(m), "Cancelling…") {
		t.Errorf("the screen does not say that the Create is being cancelled:\n%s", screen(m))
	}
}

func TestCreateCancelBeforeStart(t *testing.T) {
	t.Parallel()
	m := listed(t, newTestModel(), twoVMs(t))
	m, _ = keys(t, m, "n")
	m = fillForm(t, m, "box", "2", "4GiB", "20GiB")
	m, _ = keys(t, m, "enter", "esc")
	cancelled := false
	m, _ = update(t, m, createStartedMsg{cancel: func() { cancelled = true }, job: newJob()})
	if !cancelled {
		t.Error("esc before the Create started does not cancel it once it starts")
	}
}

func TestCreateKeysOtherThanEscAreIgnored(t *testing.T) {
	t.Parallel()
	m, _, cancelled := creating(t)
	m, cmd := keys(t, m, "n")
	if *cancelled || len(requestsOf(cmd)) != 0 || m.creation == nil {
		t.Error("n during a Create is not ignored")
	}
}

func TestCreateDone(t *testing.T) {
	t.Parallel()
	box := mustName(t, "box")
	m, j, _ := creating(t)
	m, cmd := next(t, m, j, createDoneMsg{name: box})
	if m.creation != nil || m.formOpen {
		t.Fatal("the creation screen stays open after the Create succeeded")
	}
	if m.status != "Created box" || m.statusErr {
		t.Errorf("status = %q, want Created box", m.status)
	}
	if !hasRequest(cmd, listRequest{seq: m.listSeq}) {
		t.Errorf("requests %v, want a list", requestsOf(cmd))
	}
	// The new virtual machine is selected once it is listed.
	infos := append([]app.Info{{Name: box, Spec: vm.DefaultSpec()}}, twoVMs(t)...)
	m = listed(t, m, infos)
	if got := m.vms[m.cursor].Name; got != box {
		t.Errorf("%v is selected, want box", got)
	}
}

func TestCreateCancelled(t *testing.T) {
	t.Parallel()
	m, j, _ := creating(t)
	m, _ = keys(t, m, "esc")
	m, _ = next(t, m, j, createDoneMsg{name: mustName(t, "box"), err: fmt.Errorf("create box: %w", context.Canceled)})
	if m.creation != nil || m.formOpen {
		t.Error("the creation screen or the form stays open after the Create was cancelled")
	}
	if m.status != "Cancelled the creation of box" || m.statusErr {
		t.Errorf("status = %q (error %v), want the cancellation", m.status, m.statusErr)
	}
}

func TestCreateFailedReturnsToForm(t *testing.T) {
	t.Parallel()
	m, j, _ := creating(t)
	m, _ = next(t, m, j, createDoneMsg{name: mustName(t, "box"), err: fmt.Errorf("create box: %w", app.ErrExists)})
	if m.creation != nil || !m.formOpen {
		t.Fatal("a failed Create does not return to the form")
	}
	if got := values(m); got[0] != "box" {
		t.Errorf("the form lost its values: %q", got)
	}
	want := "Could not create box: a virtual machine with this name exists already"
	if m.status != want || !m.statusErr {
		t.Errorf("status = %q (error %v), want %q", m.status, m.statusErr, want)
	}
}

func TestQuitDuringCreateCancelsAndWaits(t *testing.T) {
	t.Parallel()
	m, j, cancelled := creating(t)
	m, cmd := keys(t, m, "ctrl+c")
	if quits(cmd) {
		t.Fatal("ctrl+c quits before the Create has cleaned up")
	}
	if !*cancelled {
		t.Error("ctrl+c does not cancel the Create")
	}
	_, cmd = next(t, m, j, createDoneMsg{name: mustName(t, "box"), err: context.Canceled})
	if !quits(cmd) {
		t.Error("the program does not quit once the Create has ended")
	}
}

func TestCreateErrorClearedOnResubmitOrLeave(t *testing.T) {
	t.Parallel()
	for _, k := range []string{"enter", "esc"} {
		m, j, _ := creating(t)
		m, _ = next(t, m, j, createDoneMsg{name: mustName(t, "box"), err: app.ErrExists})
		m, _ = keys(t, m, "enter") // dismiss the error dialog
		if m.status == "" || !m.formOpen {
			t.Fatal("the failure is not shown with the form")
		}
		m, _ = keys(t, m, k)
		if m.status != "" {
			t.Errorf("after %s in the form, status = %q, want the old error gone", k, m.status)
		}
	}
}
