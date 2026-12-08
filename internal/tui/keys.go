package tui

import (
	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
)

// keyMap holds the key bindings of the list screen.
type keyMap struct {
	Up, Down, New, Edit, Delete, StartStop, Enter, Quit key.Binding
	// Yes and No answer the confirmation dialog.
	Yes, No key.Binding
	// Next, Prev, Submit and Cancel are the bindings of the forms.
	Next, Prev, Submit, Cancel key.Binding
	// Dismiss closes the error dialog.
	Dismiss key.Binding
}

func newKeyMap() keyMap {
	return keyMap{
		Up:        key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("↑/↓", "move")),
		Down:      key.NewBinding(key.WithKeys("down", "j")),
		New:       key.NewBinding(key.WithKeys("n"), key.WithHelp("n", "new")),
		Edit:      key.NewBinding(key.WithKeys("e"), key.WithHelp("e", "edit")),
		Delete:    key.NewBinding(key.WithKeys("d"), key.WithHelp("d", "delete")),
		StartStop: key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "start/stop")),
		Enter:     key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "shell")),
		Quit:      key.NewBinding(key.WithKeys("q", "ctrl+c"), key.WithHelp("q", "quit")),
		Yes:       key.NewBinding(key.WithKeys("y"), key.WithHelp("y", "delete")),
		No:        key.NewBinding(key.WithKeys("n", "esc"), key.WithHelp("n", "cancel")),
		Next:      key.NewBinding(key.WithKeys("tab", "down"), key.WithHelp("tab", "next")),
		Prev:      key.NewBinding(key.WithKeys("shift+tab", "up"), key.WithHelp("shift+tab", "previous")),
		Submit:    key.NewBinding(key.WithKeys("enter")),
		Cancel:    key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "cancel")),
		Dismiss:   key.NewBinding(key.WithKeys("enter", "esc"), key.WithHelp("enter", "dismiss")),
	}
}

// listHelp returns the bindings shown in the help bar of the list screen.
// While the selected virtual machine is starting, esc, which cancels the
// start, takes the place of s.
func (k keyMap) listHelp(starting bool) []key.Binding {
	toggle := k.StartStop
	if starting {
		toggle = k.Cancel
		toggle.SetHelp("esc", "cancel start")
	}
	return []key.Binding{k.Up, k.New, k.Edit, k.Delete, toggle, k.Enter, k.Quit}
}

// confirmHelp returns the bindings shown in the help bar of the dialog
// that confirms a deletion.
func (k keyMap) confirmHelp() []key.Binding {
	return []key.Binding{k.Yes, k.No}
}

// formHelp returns the bindings shown in the help bar of a form; submit
// describes what enter does, such as "create".
func (k keyMap) formHelp(submit string) []key.Binding {
	enter := k.Submit
	enter.SetHelp("enter", submit)
	return []key.Binding{k.Next, k.Prev, enter, k.Cancel}
}

// newHelp returns the help bar.
func newHelp() help.Model {
	return help.New()
}
