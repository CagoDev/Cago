package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/CagoDev/cago/internal/l10n"
)

// newTestModel returns a model in English whose requests, instead of
// calling app.Service, come back as messages: running a command it returns
// yields the request itself, so that tests can see what Update asked for.
func newTestModel() model {
	return newModel(l10n.New(), func(r request) tea.Cmd {
		return func() tea.Msg { return r }
	})
}

// run executes cmd and returns the messages it produces, flattening
// batches. Commands must not wait (no timers).
func run(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		var msgs []tea.Msg
		for _, c := range batch {
			msgs = append(msgs, run(c)...)
		}
		return msgs
	}
	if msg == nil {
		return nil
	}
	return []tea.Msg{msg}
}

// requestsOf returns the requests among the messages of cmd.
func requestsOf(cmd tea.Cmd) []request {
	var reqs []request
	for _, msg := range run(cmd) {
		if r, ok := msg.(request); ok {
			reqs = append(reqs, r)
		}
	}
	return reqs
}

// hasRequest reports whether cmd asks for want.
func hasRequest(cmd tea.Cmd, want request) bool {
	for _, r := range requestsOf(cmd) {
		if r == want {
			return true
		}
	}
	return false
}

// update sends msg to m and returns the resulting model and command.
func update(t *testing.T, m model, msg tea.Msg) (model, tea.Cmd) {
	t.Helper()
	next, cmd := m.Update(msg)
	nm, ok := next.(model)
	if !ok {
		t.Fatalf("Update returned %T, want model", next)
	}
	return nm, cmd
}

// press returns the key press message for a key as key.Binding names it,
// such as "j", "down", "enter", "shift+tab" or "ctrl+c".
func press(name string) tea.KeyPressMsg {
	special := map[string]tea.KeyPressMsg{
		"up":        {Code: tea.KeyUp},
		"down":      {Code: tea.KeyDown},
		"enter":     {Code: tea.KeyEnter},
		"esc":       {Code: tea.KeyEscape},
		"tab":       {Code: tea.KeyTab},
		"shift+tab": {Code: tea.KeyTab, Mod: tea.ModShift},
		"backspace": {Code: tea.KeyBackspace},
		"ctrl+c":    {Code: 'c', Mod: tea.ModCtrl},
	}
	if k, ok := special[name]; ok {
		return k
	}
	r := []rune(name)
	return tea.KeyPressMsg{Code: r[0], Text: name}
}

// typeText sends the characters of s to m, one key press each.
func typeText(t *testing.T, m model, s string) model {
	t.Helper()
	for _, r := range s {
		m, _ = update(t, m, press(string(r)))
	}
	return m
}

// keys sends the named key presses to m and returns the command of the last.
func keys(t *testing.T, m model, names ...string) (model, tea.Cmd) {
	t.Helper()
	var cmd tea.Cmd
	for _, n := range names {
		m, cmd = update(t, m, press(n))
	}
	return m, cmd
}

// quits reports whether cmd quits the program.
func quits(cmd tea.Cmd) bool {
	for _, msg := range run(cmd) {
		if _, ok := msg.(tea.QuitMsg); ok {
			return true
		}
	}
	return false
}
