package tui

import (
	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/l10n"
)

// The descriptions of the keys in the help bar. The key names themselves,
// such as "enter", are not translated.
var (
	msgKeyMove        = &i18n.Message{ID: "tui.keyMove", Description: "Help bar, after the key ↑/↓: moves the selection. One short word.", Other: "move"}
	msgKeyNew         = &i18n.Message{ID: "tui.keyNew", Description: "Help bar, after the key n: creates a new virtual machine. One short word.", Other: "new"}
	msgKeyEdit        = &i18n.Message{ID: "tui.keyEdit", Description: "Help bar, after the key e: edits the selected virtual machine. One short word.", Other: "edit"}
	msgKeyDelete      = &i18n.Message{ID: "tui.keyDelete", Description: "Help bar, after the key d or y: deletes the virtual machine. One short word.", Other: "delete"}
	msgKeyStartStop   = &i18n.Message{ID: "tui.keyStartStop", Description: "Help bar, after the key s: starts or stops the selected virtual machine. Short.", Other: "start/stop"}
	msgKeyCancelStart = &i18n.Message{ID: "tui.keyCancelStart", Description: "Help bar, after the key esc: cancels the start of the selected virtual machine. Short.", Other: "cancel start"}
	msgKeyShell       = &i18n.Message{ID: "tui.keyShell", Description: "Help bar, after the key enter: opens the shell of the selected virtual machine. One short word.", Other: "shell"}
	msgKeyQuit        = &i18n.Message{ID: "tui.keyQuit", Description: "Help bar, after the key q: quits Cago. One short word.", Other: "quit"}
	msgKeyCancel      = &i18n.Message{ID: "tui.keyCancel", Description: "Help bar, after the key n or esc: cancels the dialog, form or creation. One short word.", Other: "cancel"}
	msgKeyNext        = &i18n.Message{ID: "tui.keyNext", Description: "Help bar of a form, after the key tab: moves to the next field. One short word.", Other: "next"}
	msgKeyPrevious    = &i18n.Message{ID: "tui.keyPrevious", Description: "Help bar of a form, after the key shift+tab: moves to the previous field. One short word.", Other: "previous"}
	msgKeyCreate      = &i18n.Message{ID: "tui.keyCreate", Description: "Help bar of the form that creates a virtual machine, after the key enter. One short word.", Other: "create"}
	msgKeySave        = &i18n.Message{ID: "tui.keySave", Description: "Help bar of the form that edits a virtual machine, after the key enter. One short word.", Other: "save"}
	msgKeyDismiss     = &i18n.Message{ID: "tui.keyDismiss", Description: "Help bar of the error dialog, after the key enter: closes the dialog. One short word.", Other: "dismiss"}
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
	// cancelStart describes esc while the selected virtual machine starts.
	cancelStart string
}

// newKeyMap returns the key bindings, described in the language of loc.
func newKeyMap(loc *l10n.Localizer) keyMap {
	t := func(m *i18n.Message) string { return loc.Text(m, nil) }
	return keyMap{
		Up:          key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("↑/↓", t(msgKeyMove))),
		Down:        key.NewBinding(key.WithKeys("down", "j")),
		New:         key.NewBinding(key.WithKeys("n"), key.WithHelp("n", t(msgKeyNew))),
		Edit:        key.NewBinding(key.WithKeys("e"), key.WithHelp("e", t(msgKeyEdit))),
		Delete:      key.NewBinding(key.WithKeys("d"), key.WithHelp("d", t(msgKeyDelete))),
		StartStop:   key.NewBinding(key.WithKeys("s"), key.WithHelp("s", t(msgKeyStartStop))),
		Enter:       key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", t(msgKeyShell))),
		Quit:        key.NewBinding(key.WithKeys("q", "ctrl+c"), key.WithHelp("q", t(msgKeyQuit))),
		Yes:         key.NewBinding(key.WithKeys("y"), key.WithHelp("y", t(msgKeyDelete))),
		No:          key.NewBinding(key.WithKeys("n", "esc"), key.WithHelp("n", t(msgKeyCancel))),
		Next:        key.NewBinding(key.WithKeys("tab", "down"), key.WithHelp("tab", t(msgKeyNext))),
		Prev:        key.NewBinding(key.WithKeys("shift+tab", "up"), key.WithHelp("shift+tab", t(msgKeyPrevious))),
		Submit:      key.NewBinding(key.WithKeys("enter")),
		Cancel:      key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", t(msgKeyCancel))),
		Dismiss:     key.NewBinding(key.WithKeys("enter", "esc"), key.WithHelp("enter", t(msgKeyDismiss))),
		cancelStart: t(msgKeyCancelStart),
	}
}

// listHelp returns the bindings shown in the help bar of the list screen.
// While the selected virtual machine is starting, esc, which cancels the
// start, takes the place of s.
func (k keyMap) listHelp(starting bool) []key.Binding {
	toggle := k.StartStop
	if starting {
		toggle = k.Cancel
		toggle.SetHelp("esc", k.cancelStart)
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
