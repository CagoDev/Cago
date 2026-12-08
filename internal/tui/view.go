package tui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/CagoDev/cago/internal/vm"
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
		b.WriteString(m.styles.title.Render("Cago — virtual machines"))
		b.WriteString("\n\n")
		b.WriteString(m.listView())
	}
	b.WriteString("\n")
	if m.problem != "" {
		b.WriteString(truncate(m.problem, m.width))
		b.WriteString("\n")
	}
	if m.quitting {
		ops := "operations"
		if m.running() == 1 {
			ops = "operation"
		}
		hint := fmt.Sprintf("Waiting for %d %s to finish; press ctrl+c again to quit now", m.running(), ops)
		b.WriteString(m.styles.title.Render(truncate(hint, m.width)))
		b.WriteString("\n")
	}
	if m.status != "" {
		style := m.styles.status
		if m.statusErr {
			style = m.styles.statusErr
		}
		b.WriteString(style.Render(truncate(m.status, m.width)))
		b.WriteString("\n")
	}
	switch {
	case len(m.errors) > 0:
		width := m.width
		if width <= 0 {
			width = 80
		}
		b.WriteString("\n")
		b.WriteString(m.styles.statusErr.Render("Error"))
		b.WriteString("\n")
		b.WriteString(lipgloss.Wrap(m.errors[0], width, " "))
		b.WriteString("\n\n")
		b.WriteString(m.help.ShortHelpView([]key.Binding{m.keys.Dismiss}))
	case m.creation != nil:
		b.WriteString(m.help.ShortHelpView([]key.Binding{m.keys.Cancel}))
	case m.formOpen:
		submit := "save"
		if m.form.creating() {
			submit = "create"
		}
		b.WriteString(m.help.ShortHelpView(m.keys.formHelp(submit)))
	case m.confirming:
		question := fmt.Sprintf("Delete %s and its disk?", m.confirmTarget.Name)
		if m.confirmTarget.State != vm.Stopped {
			question += " It is running and will be stopped first."
		}
		b.WriteString(m.styles.title.Render(question))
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
		return "Loading…\n"
	case len(m.vms) == 0:
		return "No virtual machines yet. Press n to create one.\n"
	}
	header := []string{"NAME", "STATE", "CPUS", "MEMORY", "DISK", "LAST ERROR"}
	rows := [][]string{header}
	for _, info := range m.vms {
		state := info.State.String()
		if t, busy := m.busy[info.Name]; busy {
			state = m.spinner.View() + " " + t.op.String()
			if t.stage != 0 {
				state += " (" + t.stage.String() + ")"
			}
		}
		rows = append(rows, []string{
			info.Name.String(),
			state,
			fmt.Sprint(info.Spec.CPUs),
			info.Spec.Memory.String(),
			info.Spec.Disk.String(),
			info.Error,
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
		row[last] = truncate(row[last], room)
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

// truncate shortens s to at most width cells, marking the cut with an
// ellipsis. Line breaks are replaced, so that the result is a single line.
// A width of zero or less means no limit.
func truncate(s string, width int) string {
	s = strings.Join(strings.Fields(strings.ReplaceAll(s, "\n", "; ")), " ")
	if width <= 0 || lipgloss.Width(s) <= width {
		return s
	}
	r := []rune(s)
	for len(r) > 0 && lipgloss.Width(string(r))+1 > width {
		r = r[:len(r)-1]
	}
	return string(r) + "…"
}
