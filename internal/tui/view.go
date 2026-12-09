package tui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

var (
	msgTitle = &i18n.Message{
		ID:          "tui.title",
		Description: "Title of the list screen.",
		Other:       "Cago — virtual machines",
	}
	msgLoading = &i18n.Message{
		ID:          "tui.loading",
		Description: "Shown instead of the table until the list of virtual machines has arrived.",
		Other:       "Loading…",
	}
	msgNoVMs = &i18n.Message{
		ID:          "tui.noVMs",
		Description: "Shown instead of the table when there is no virtual machine; n is the key that creates one.",
		Other:       "No virtual machines yet. Press n to create one.",
	}
	msgColumnName = &i18n.Message{
		ID:          "tui.columnName",
		Description: "Column header of the table of virtual machines: the name. Short, upper case where the language has it.",
		Other:       "NAME",
	}
	msgColumnState = &i18n.Message{
		ID:          "tui.columnState",
		Description: "Column header of the table of virtual machines: the state, such as running. Short, upper case where the language has it.",
		Other:       "STATE",
	}
	msgColumnCPUs = &i18n.Message{
		ID:          "tui.columnCPUs",
		Description: "Column header of the table of virtual machines: the number of CPUs. Short, upper case where the language has it.",
		Other:       "CPUS",
	}
	msgColumnMemory = &i18n.Message{
		ID:          "tui.columnMemory",
		Description: "Column header of the table of virtual machines: the memory size. Short, upper case where the language has it.",
		Other:       "MEMORY",
	}
	msgColumnDisk = &i18n.Message{
		ID:          "tui.columnDisk",
		Description: "Column header of the table of virtual machines: the disk size. Short, upper case where the language has it.",
		Other:       "DISK",
	}
	msgColumnLastError = &i18n.Message{
		ID:          "tui.columnLastError",
		Description: "Column header of the table of virtual machines: the last error of the virtual machine. Short, upper case where the language has it.",
		Other:       "LAST ERROR",
	}
	msgWaitingToQuit = &i18n.Message{
		ID:          "tui.waitingToQuit",
		Description: "Line shown while Cago waits for Count operations to end before it quits; ctrl+c is a key.",
		One:         "Waiting for {{.Count}} operation to finish; press ctrl+c again to quit now",
		Other:       "Waiting for {{.Count}} operations to finish; press ctrl+c again to quit now",
	}
	msgErrorTitle = &i18n.Message{
		ID:          "tui.errorTitle",
		Description: "Title of the dialog that shows an error.",
		Other:       "Error",
	}
	msgConfirmDelete = &i18n.Message{
		ID:          "tui.confirmDelete",
		Description: "Question of the dialog that confirms the deletion of a stopped virtual machine.",
		Other:       "Delete {{.Name}} and its disk?",
	}
	msgConfirmDeleteRunning = &i18n.Message{
		ID:          "tui.confirmDeleteRunning",
		Description: "Question of the dialog that confirms the deletion of a virtual machine that is not stopped.",
		Other:       "Delete {{.Name}} and its disk? It is running and will be stopped first.",
	}
)

// styles are the styles of the screens. They only add emphasis; the layout
// does not depend on them.
type styles struct {
	title, selected, status, statusErr lipgloss.Style
}

func newStyles() styles {
	return styles{
		title:     lipgloss.NewStyle().Bold(true),
		selected:  lipgloss.NewStyle().Bold(true),
		status:    lipgloss.NewStyle(),
		statusErr: lipgloss.NewStyle().Foreground(lipgloss.Red),
	}
}

// View renders the model.
func (m model) View() tea.View {
	var b strings.Builder
	switch {
	case m.creation != nil:
		b.WriteString(m.creationView())
	case m.formOpen:
		b.WriteString(m.form.view())
	default:
		b.WriteString(m.styles.title.Render(m.loc.Text(msgTitle, nil)))
		b.WriteString("\n\n")
		b.WriteString(m.listView())
	}
	b.WriteString("\n")
	if m.problem != "" {
		b.WriteString(m.line(m.problem, m.width))
		b.WriteString("\n")
	}
	if m.quitting {
		hint := m.loc.Plural(msgWaitingToQuit, m.running(), nil)
		b.WriteString(m.styles.title.Render(m.line(hint, m.width)))
		b.WriteString("\n")
	}
	if m.status != "" {
		style := m.styles.status
		if m.statusErr {
			style = m.styles.statusErr
		}
		b.WriteString(style.Render(m.line(m.status, m.width)))
		b.WriteString("\n")
	}
	switch {
	case len(m.errors) > 0:
		width := m.width
		if width <= 0 {
			width = 80
		}
		b.WriteString("\n")
		b.WriteString(m.styles.statusErr.Render(m.loc.Text(msgErrorTitle, nil)))
		b.WriteString("\n")
		b.WriteString(lipgloss.Wrap(m.errors[0], width, " "))
		b.WriteString("\n\n")
		b.WriteString(m.help.ShortHelpView([]key.Binding{m.keys.Dismiss}))
	case m.creation != nil:
		b.WriteString(m.help.ShortHelpView([]key.Binding{m.keys.Cancel}))
	case m.formOpen:
		submit := msgKeySave
		if m.form.creating() {
			submit = msgKeyCreate
		}
		b.WriteString(m.help.ShortHelpView(m.keys.formHelp(m.loc.Text(submit, nil))))
	case m.confirming:
		question := msgConfirmDelete
		if m.confirmTarget.State != vm.Stopped {
			question = msgConfirmDeleteRunning
		}
		b.WriteString(m.styles.title.Render(m.text(question, m.confirmTarget.Name)))
		b.WriteString("\n")
		b.WriteString(m.help.ShortHelpView(m.keys.confirmHelp()))
	default:
		info, _ := m.selected()
		b.WriteString(m.help.ShortHelpView(m.keys.listHelp(m.busy[info.Name].op == opStart)))
	}
	v := tea.NewView(b.String())
	v.AltScreen = true
	return v
}

// listView renders the table of virtual machines, each line ending in a
// newline.
func (m model) listView() string {
	switch {
	case !m.loaded:
		return m.loc.Text(msgLoading, nil) + "\n"
	case len(m.vms) == 0:
		return m.loc.Text(msgNoVMs, nil) + "\n"
	}
	header := make([]string, 0, 6)
	for _, h := range []*i18n.Message{msgColumnName, msgColumnState, msgColumnCPUs, msgColumnMemory, msgColumnDisk, msgColumnLastError} {
		header = append(header, m.loc.Text(h, nil))
	}
	rows := [][]string{header}
	for _, info := range m.vms {
		state := info.State.Text(m.loc)
		if t, busy := m.busy[info.Name]; busy {
			text := m.loc.Text(t.op.texts().state, nil)
			switch {
			case t.stage == vm.StageRunningHooks && t.hook != "":
				// A sentence of its own, not a stage built from the hook's
				// name, so that translators see it whole.
				text = m.loc.Text(msgStateStartingHook, l10n.Data{"Hook": t.hook})
			case t.stage != 0:
				text = m.loc.Text(msgStateStartingStage, l10n.Data{"Stage": stageShort(m.loc, t.stage)})
			}
			state = m.spinner.View() + " " + text
		}
		rows = append(rows, []string{
			info.Name.String(),
			state,
			fmt.Sprint(info.Spec.CPUs),
			info.Spec.Memory.String(),
			info.Spec.Disk.String(),
			m.loc.Error(info.Err),
		})
	}
	last := len(header) - 1
	widths := make([]int, len(header))
	for _, row := range rows {
		for i, cell := range row[:last] {
			widths[i] = max(widths[i], lipgloss.Width(cell))
		}
	}
	// The last error gets the space that is left.
	offset := 2
	for _, w := range widths[:last] {
		offset += w + 2
	}
	room := 0
	if m.width > 0 {
		room = max(m.width-offset, 1)
	}
	for _, row := range rows[1:] {
		row[last] = m.line(row[last], room)
	}
	var b strings.Builder
	// Only the rows that fit are shown, scrolled so that the selection is
	// visible. The other lines of the screen take at most chromeLines.
	const chromeLines = 8
	first, end := 0, len(m.vms)
	if m.height > 0 {
		fit := max(m.height-chromeLines, 1)
		first = max(m.cursor-fit+1, 0)
		end = min(first+fit, len(m.vms))
	}
	for i, row := range rows {
		if i > 0 && (i-1 < first || i-1 >= end) {
			continue
		}
		var line strings.Builder
		if i-1 == m.cursor {
			line.WriteString("> ")
		} else {
			line.WriteString("  ")
		}
		for j, cell := range row {
			line.WriteString(cell)
			if j < len(row)-1 {
				line.WriteString(strings.Repeat(" ", widths[j]-lipgloss.Width(cell)+2))
			}
		}
		text := strings.TrimRight(line.String(), " ")
		if i-1 == m.cursor {
			text = m.styles.selected.Render(text)
		}
		b.WriteString(text)
		b.WriteString("\n")
	}
	return b.String()
}

// The boot stages in the state column, shorter than vm.Stage.Text, which
// describes them in sentences.
var (
	msgStageShortDownloadingImage = &i18n.Message{ID: "tui.stageShortDownloadingImage", Description: "Boot stage in the state column of the table, inside \"starting (…)\": the base image is downloaded. A few words.", Other: "downloading image"}
	msgStageShortCreatingDisk     = &i18n.Message{ID: "tui.stageShortCreatingDisk", Description: "Boot stage in the state column of the table, inside \"starting (…)\": the disk is created. A few words.", Other: "creating disk"}
	msgStageShortStartingVM       = &i18n.Message{ID: "tui.stageShortStartingVM", Description: "Boot stage in the state column of the table, inside \"starting (…)\": the virtual machine is started. A few words.", Other: "starting VM"}
	msgStageShortWaitingForSSH    = &i18n.Message{ID: "tui.stageShortWaitingForSSH", Description: "Boot stage in the state column of the table, inside \"starting (…)\": waiting until the virtual machine accepts SSH. A few words.", Other: "waiting for SSH"}
	msgStageShortProvisioning     = &i18n.Message{ID: "tui.stageShortProvisioning", Description: "Boot stage in the state column of the table, inside \"starting (…)\": the virtual machine is set up on its first boot. A few words.", Other: "first-boot setup"}
	msgStageShortRunningHooks     = &i18n.Message{ID: "tui.stageShortRunningHooks", Description: "Boot stage in the state column of the table, inside \"starting (…)\": the user's hooks (commands run at fixed moments of the boot) are running. A few words.", Other: "running hooks"}
)

// stageShort names st for the state column, in the language of loc. An
// invalid stage is shown as String shows it.
func stageShort(loc *l10n.Localizer, st vm.Stage) string {
	m := map[vm.Stage]*i18n.Message{
		vm.StageDownloadingImage: msgStageShortDownloadingImage,
		vm.StageCreatingDisk:     msgStageShortCreatingDisk,
		vm.StageStartingVM:       msgStageShortStartingVM,
		vm.StageWaitingForSSH:    msgStageShortWaitingForSSH,
		vm.StageProvisioning:     msgStageShortProvisioning,
		vm.StageRunningHooks:     msgStageShortRunningHooks,
	}[st]
	if m == nil {
		return st.String()
	}
	return loc.Text(m, nil)
}

// line renders s on a single line of at most width cells (see truncate).
// The lines of s, such as those of several failures combined with
// errors.Join, are joined with the translated separator of the problems in
// the warning line.
func (m model) line(s string, width int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return truncate(strings.Join(lines, m.loc.Text(msgProblemSeparator, nil)), width)
}

// truncate shortens s, a single line, to at most width cells, marking the
// cut with an ellipsis. Runs of white space become one space. A width of
// zero or less means no limit.
func truncate(s string, width int) string {
	s = strings.Join(strings.Fields(s), " ")
	if width <= 0 || lipgloss.Width(s) <= width {
		return s
	}
	r := []rune(s)
	for len(r) > 0 && lipgloss.Width(string(r))+1 > width {
		r = r[:len(r)-1]
	}
	return string(r) + "…"
}
