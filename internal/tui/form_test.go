package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/vm"
)

// values returns the values of the form's fields.
func values(m model) []string {
	var vs []string
	for _, f := range m.form.fields {
		vs = append(vs, f.input.Value())
	}
	return vs
}

func TestFormEditing(t *testing.T) {
	t.Parallel()
	m := listed(t, newTestModel(), twoVMs(t))
	m, _ = keys(t, m, "n")
	m = typeText(t, m, "box")
	m, _ = keys(t, m, "tab", "backspace")
	m = typeText(t, m, "8")
	m, _ = keys(t, m, "down", "down", "backspace", "backspace", "backspace", "backspace", "backspace")
	m = typeText(t, m, "64GiB")
	m, _ = keys(t, m, "shift+tab", "up", "up", "backspace")
	got := values(m)
	want := []string{"bo", "8", "4GiB", "64GiB"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("values = %q, want %q", got, want)
			break
		}
	}
	// Moving stops at the first and the last field.
	m, _ = keys(t, m, "up")
	if m.form.focus != 0 {
		t.Errorf("focus = %d after up on the first field, want 0", m.form.focus)
	}
	m, _ = keys(t, m, "tab", "tab", "tab", "tab")
	if m.form.focus != 3 {
		t.Errorf("focus = %d after tab on the last field, want 3", m.form.focus)
	}
}

func TestFormCancel(t *testing.T) {
	t.Parallel()
	m := listed(t, newTestModel(), twoVMs(t))
	m, _ = keys(t, m, "n", "esc")
	if m.formOpen {
		t.Error("esc does not close the form")
	}
}

func TestFormLettersAreText(t *testing.T) {
	t.Parallel()
	// q, n, d and so on are typed into the form, not taken as commands.
	m := listed(t, newTestModel(), twoVMs(t))
	m, _ = keys(t, m, "n")
	m, cmd := keys(t, m, "q", "d", "s")
	if quits(cmd) || len(requestsOf(cmd)) != 0 || values(m)[0] != "qds" {
		t.Errorf("typing qds in the form: name %q, requests %v", values(m)[0], requestsOf(cmd))
	}
}

// fillForm replaces the values of the open form's fields with values,
// leaving the focus on the first field.
func fillForm(t *testing.T, m model, values ...string) model {
	t.Helper()
	for i, v := range values {
		if i > 0 {
			m, _ = keys(t, m, "tab")
		}
		m, _ = update(t, m, tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl}) // delete to the start
		m, _ = update(t, m, tea.KeyPressMsg{Code: 'k', Mod: tea.ModCtrl}) // delete to the end
		m = typeText(t, m, v)
	}
	for range values {
		m, _ = keys(t, m, "shift+tab")
	}
	return m
}

func TestFormFieldErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		values []string
		field  int
		want   string
	}{
		{[]string{"", "2", "4GiB", "20GiB"}, 0, "invalid virtual machine name: name is empty"},
		{[]string{"box", "two", "4GiB", "20GiB"}, 1, "CPUs must be a whole number"},
		{[]string{"box", "2", "256MiB", "20GiB"}, 2, "memory must be between 512MiB and 1TiB, got 256MiB"},
		{[]string{"box", "2", "4GiB", "20"}, 3, `invalid size "20": want an integer followed by B, KiB, MiB, GiB or TiB`},
	}
	for _, tt := range tests {
		m := listed(t, newTestModel(), twoVMs(t))
		m, _ = keys(t, m, "n")
		m = fillForm(t, m, tt.values...)
		m, cmd := keys(t, m, "enter")
		if reqs := requestsOf(cmd); len(reqs) != 0 {
			t.Errorf("%q: requests %v, want none", tt.values, reqs)
		}
		for i, f := range m.form.fields {
			want := ""
			if i == tt.field {
				want = tt.want
			}
			if f.err != want {
				t.Errorf("%q: error of %s = %q, want %q", tt.values, f.label, f.err, want)
			}
		}
		if m.form.focus != tt.field {
			t.Errorf("%q: focus = %d, want %d", tt.values, m.form.focus, tt.field)
		}
	}
}

func TestFormSubmitCreates(t *testing.T) {
	t.Parallel()
	m := listed(t, newTestModel(), twoVMs(t))
	m, _ = keys(t, m, "n")
	m = fillForm(t, m, " box ", "4", "8GiB", "64GiB")
	m, cmd := keys(t, m, "enter")
	want := createRequest{name: mustName(t, "box"), spec: vm.Spec{CPUs: 4, Memory: 8 * vm.GiB, Disk: 64 * vm.GiB}}
	if !hasRequest(cmd, want) {
		t.Errorf("submit requests %v, want %v", requestsOf(cmd), want)
	}
	if m.creation == nil || m.creation.name != want.name {
		t.Errorf("creation = %+v, want one for box", m.creation)
	}
}

func TestEditDiskCannotShrink(t *testing.T) {
	t.Parallel()
	m := listed(t, newTestModel(), twoVMs(t))
	m, _ = keys(t, m, "j", "e") // work has a 64GiB disk
	m = fillForm(t, m, "4", "8GiB", "32GiB")
	m, cmd := keys(t, m, "enter")
	if reqs := requestsOf(cmd); len(reqs) != 0 {
		t.Errorf("a shrinking disk requests %v", reqs)
	}
	if got, want := m.form.fields[2].err, "disk size cannot be reduced: from 64GiB to 32GiB"; got != want {
		t.Errorf("disk error = %q, want %q", got, want)
	}
}

func TestEditSaves(t *testing.T) {
	t.Parallel()
	work := mustName(t, "work")
	m := listed(t, newTestModel(), twoVMs(t))
	m, _ = keys(t, m, "j", "e")
	m = fillForm(t, m, "1", "1GiB", "100GiB") // CPUs and memory may go down
	m, cmd := keys(t, m, "enter")
	want := updateRequest{name: work, spec: vm.Spec{CPUs: 1, Memory: vm.GiB, Disk: 100 * vm.GiB}}
	if !hasRequest(cmd, want) {
		t.Errorf("submit requests %v, want %v", requestsOf(cmd), want)
	}
	if m.formOpen {
		t.Error("the form stays open after saving")
	}
	tests := []struct {
		msg     updateDoneMsg
		want    string
		wantErr bool
	}{
		{updateDoneMsg{name: work}, "Saved work", false},
		{updateDoneMsg{name: work, running: true}, "Saved work; the changes take effect on its next start", false},
		{updateDoneMsg{name: work, err: app.ErrNotFound}, "Could not save work: it does not exist any more", true},
	}
	for _, tt := range tests {
		got, cmd := update(t, m, tt.msg)
		if got.status != tt.want || got.statusErr != tt.wantErr {
			t.Errorf("after %+v: status = %q (error %v), want %q", tt.msg, got.status, got.statusErr, tt.want)
		}
		if !hasRequest(cmd, listRequest{seq: got.listSeq}) {
			t.Errorf("after %+v: requests %v, want a list", tt.msg, requestsOf(cmd))
		}
	}
}

func TestEditSaveIsTracked(t *testing.T) {
	t.Parallel()
	work := mustName(t, "work")
	m := listed(t, newTestModel(), twoVMs(t))
	m, _ = keys(t, m, "j", "e", "enter")
	if m.busy[work].op != opSave {
		t.Fatalf("busy[work] = %v while saving, want saving", m.busy[work].op)
	}
	m, cmd := keys(t, m, "q")
	if quits(cmd) || !m.quitting {
		t.Error("q while saving does not wait for the save")
	}
	m, cmd = update(t, m, updateDoneMsg{name: work})
	if _, busy := m.busy[work]; busy {
		t.Error("work stays busy after the save")
	}
	if !quits(cmd) {
		t.Error("the program does not quit once the save has ended")
	}
}
