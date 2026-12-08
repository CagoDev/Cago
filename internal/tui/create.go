package tui

import (
	"context"
	"fmt"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/vm"
)

// creation is a running Create.
type creation struct {
	name vm.Name
	// progress is the last progress reported.
	progress app.CreateProgress
	// cancel cancels the Create; nil until it has started.
	cancel context.CancelFunc
	// job delivers the createProgressMsg and createDoneMsg of the Create.
	job *job
	// cancelled reports that the user cancelled the Create.
	cancelled bool
}

// createStartedMsg reports that a createRequest has started its Create.
type createStartedMsg struct {
	cancel context.CancelFunc
	job    *job
}

// createProgressMsg reports the progress of the running Create.
type createProgressMsg struct{ progress app.CreateProgress }

// createDoneMsg reports that the Create of the virtual machine called name
// has ended, with err if it failed.
type createDoneMsg struct {
	name vm.Name
	err  error
}

// progressText describes p for the creation screen.
func progressText(p app.CreateProgress) string {
	switch p.Stage {
	case vm.StageDownloadingImage:
		text := stageText(p.Stage) + ": " + humanBytes(p.Done)
		if p.Total > 0 {
			text += fmt.Sprintf(" of %s (%d%%)", humanBytes(p.Total), p.Done*100/p.Total)
		}
		return text
	case 0:
		return "Preparing…"
	}
	return stageText(p.Stage)
}

// humanBytes formats n bytes with one decimal in the largest binary unit
// that keeps the number at least 1, such as "1.5 KiB".
func humanBytes(n int64) string {
	units := []string{"KiB", "MiB", "GiB", "TiB"}
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	v := float64(n) / 1024
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

// creationView renders the creation screen without its help bar, each
// line ending in a newline.
func (m model) creationView() string {
	c := m.creation
	text := progressText(c.progress)
	if c.cancelled {
		text = "Cancelling…"
	}
	return fmt.Sprintf("Creating %s\n\n%s %s\n", c.name, m.spinner.View(), text)
}

// createKey handles a key press on the creation screen.
func (m model) createKey(msg tea.KeyPressMsg) (model, tea.Cmd) {
	switch {
	case msg.String() == "ctrl+c":
		return m.quit(true)
	case key.Matches(msg, m.keys.Cancel):
		m = m.cancelCreate()
	}
	return m, nil
}

// cancelCreate cancels the running Create.
func (m model) cancelCreate() model {
	c := *m.creation
	c.cancelled = true
	if c.cancel != nil {
		c.cancel()
	}
	m.creation = &c
	return m
}
