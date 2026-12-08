package tui

import (
	"context"
	"fmt"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/l10n"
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

var (
	msgPreparing = &i18n.Message{
		ID:          "tui.preparing",
		Description: "Creation screen, before the creation of a virtual machine has reported its first step.",
		Other:       "Preparing…",
	}
	msgCancelling = &i18n.Message{
		ID:          "tui.cancelling",
		Description: "Creation screen, after the user has cancelled the creation of a virtual machine.",
		Other:       "Cancelling…",
	}
	msgCreating = &i18n.Message{
		ID:          "tui.creating",
		Description: "Title of the creation screen; Name is the virtual machine being created.",
		Other:       "Creating {{.Name}}",
	}
	msgDownloading = &i18n.Message{
		ID:          "tui.downloading",
		Description: "Creation screen, while the base image is downloaded and its size is not known; Done is the amount downloaded, such as 1.5 MiB.",
		Other:       "Downloading the base image: {{.Done}}",
	}
	msgDownloadingOf = &i18n.Message{
		ID:          "tui.downloadingOf",
		Description: "Creation screen, while the base image is downloaded; Done and Total are amounts such as 1.5 MiB, Percent the percentage downloaded.",
		Other:       "Downloading the base image: {{.Done}} of {{.Total}} ({{.Percent}}%)",
	}
)

// progressText describes p for the creation screen, in the language of loc.
func progressText(loc *l10n.Localizer, p app.CreateProgress) string {
	switch p.Stage {
	case vm.StageDownloadingImage:
		if p.Total > 0 {
			return loc.Text(msgDownloadingOf, l10n.Data{
				"Done":    humanBytes(p.Done),
				"Total":   humanBytes(p.Total),
				"Percent": int(p.Done * 100 / p.Total),
			})
		}
		return loc.Text(msgDownloading, l10n.Data{"Done": humanBytes(p.Done)})
	case 0:
		return loc.Text(msgPreparing, nil)
	}
	return p.Stage.Text(loc)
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
	text := progressText(m.loc, c.progress)
	if c.cancelled {
		text = m.loc.Text(msgCancelling, nil)
	}
	return fmt.Sprintf("%s\n\n%s %s\n", m.text(msgCreating, c.name), m.spinner.View(), text)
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
