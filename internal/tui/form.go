package tui

import (
	"fmt"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

var (
	msgNewTitle = &i18n.Message{
		ID:          "tui.newTitle",
		Description: "Title of the form that creates a virtual machine.",
		Other:       "New virtual machine",
	}
	msgEditTitle = &i18n.Message{
		ID:          "tui.editTitle",
		Description: "Title of the form that edits the hardware of the virtual machine Name.",
		Other:       "Edit {{.Name}}",
	}
	msgLabelName = &i18n.Message{
		ID:          "tui.labelName",
		Description: "Label of the field for the name of a virtual machine, left of the input. Short.",
		Other:       "Name",
	}
	msgLabelCPUs = &i18n.Message{
		ID:          "tui.labelCPUs",
		Description: "Label of the field for the number of CPUs of a virtual machine, left of the input. Short.",
		Other:       "CPUs",
	}
	msgLabelMemory = &i18n.Message{
		ID:          "tui.labelMemory",
		Description: "Label of the field for the memory size of a virtual machine, left of the input. Short.",
		Other:       "Memory",
	}
	msgLabelDisk = &i18n.Message{
		ID:          "tui.labelDisk",
		Description: "Label of the field for the disk size of a virtual machine, left of the input. Short.",
		Other:       "Disk",
	}
	msgNamePlaceholder = &i18n.Message{
		ID:          "tui.namePlaceholder",
		Description: "Shown in the empty name field: the characters a name may contain.",
		Other:       "lowercase letters, digits and -",
	}
	msgCPUsNotNumber = &i18n.Message{
		ID:          "tui.cpusNotNumber",
		Description: "Error below the CPUs field when its value is not a whole number.",
		Other:       "CPUs must be a whole number",
	}
	msgEditHint = &i18n.Message{
		ID:          "tui.editHint",
		Description: "Note below the form that edits a stopped virtual machine.",
		Other:       "The disk can only grow.",
	}
	msgEditHintRunning = &i18n.Message{
		ID:          "tui.editHintRunning",
		Description: "Note below the form that edits the virtual machine Name while it runs.",
		Other:       "The disk can only grow. {{.Name}} is running; changes take effect on its next start.",
	}
)

// field is one input of a form.
type field struct {
	label string
	input textinput.Model
	// err describes why the value is invalid, after a submit.
	err string
}

// form is the form that creates a virtual machine or edits the hardware of
// one. Its fields are, in this order, the name (only when creating), CPUs,
// memory and disk.
type form struct {
	// loc renders the texts.
	loc *l10n.Localizer
	// edit is the virtual machine being edited; zero when creating.
	edit vm.Name
	// current is the hardware of the virtual machine being edited.
	current vm.Spec
	// running reports that the virtual machine being edited is running.
	running bool
	fields  []field
	focus   int
}

// newInput returns a text input holding value.
func newInput(value string) textinput.Model {
	in := textinput.New()
	in.Prompt = ""
	styles := in.Styles()
	styles.Cursor.Blink = false
	in.SetStyles(styles)
	in.SetValue(value)
	return in
}

// newCreateForm returns the form that creates a virtual machine, filled in
// with the default hardware, with its texts in the language of loc.
func newCreateForm(loc *l10n.Localizer) form {
	spec := vm.DefaultSpec()
	name := newInput("")
	name.Placeholder = loc.Text(msgNamePlaceholder, nil)
	f := form{loc: loc, fields: []field{
		{label: loc.Text(msgLabelName, nil), input: name},
		{label: loc.Text(msgLabelCPUs, nil), input: newInput(fmt.Sprint(spec.CPUs))},
		{label: loc.Text(msgLabelMemory, nil), input: newInput(spec.Memory.String())},
		{label: loc.Text(msgLabelDisk, nil), input: newInput(spec.Disk.String())},
	}}
	f.fields[0].input.Focus()
	return f
}

// newEditForm returns the form that edits the hardware of the virtual
// machine described by info, filled in with its current hardware, with its
// texts in the language of loc.
func newEditForm(loc *l10n.Localizer, info app.Info) form {
	f := form{
		loc:     loc,
		edit:    info.Name,
		current: info.Spec,
		running: info.State != vm.Stopped,
		fields: []field{
			{label: loc.Text(msgLabelCPUs, nil), input: newInput(fmt.Sprint(info.Spec.CPUs))},
			{label: loc.Text(msgLabelMemory, nil), input: newInput(info.Spec.Memory.String())},
			{label: loc.Text(msgLabelDisk, nil), input: newInput(info.Spec.Disk.String())},
		},
	}
	f.fields[0].input.Focus()
	return f
}

// creating reports whether f creates a virtual machine rather than edits one.
func (f form) creating() bool { return f.edit.IsZero() }

// move moves the focus by delta fields, staying within the form.
func (f form) move(delta int) form {
	f.fields = append([]field(nil), f.fields...)
	f.fields[f.focus].input.Blur()
	f.focus = max(0, min(f.focus+delta, len(f.fields)-1))
	f.fields[f.focus].input.Focus()
	f.fields[f.focus].input.CursorEnd()
	return f
}

// update passes msg to the focused input.
func (f form) update(msg tea.Msg) (form, tea.Cmd) {
	var cmd tea.Cmd
	f.fields = append([]field(nil), f.fields...)
	f.fields[f.focus].input, cmd = f.fields[f.focus].input.Update(msg)
	return f, cmd
}

// view renders the form without its help bar, each line ending in a
// newline.
func (f form) view() string {
	var b strings.Builder
	if f.creating() {
		b.WriteString(f.loc.Text(msgNewTitle, nil))
	} else {
		b.WriteString(f.loc.Text(msgEditTitle, l10n.Data{"Name": f.edit.String()}))
	}
	b.WriteString("\n\n")
	// The labels are aligned by their width on the screen, which differs
	// from their length in bytes for most languages.
	width := 0
	for _, fl := range f.fields {
		width = max(width, lipgloss.Width(fl.label))
	}
	for i, fl := range f.fields {
		// Only the focused field shows the input with its cursor.
		marker, value := "  ", fl.input.Value()
		if i == f.focus {
			marker, value = "> ", fl.input.View()
		}
		b.WriteString(marker + fl.label + strings.Repeat(" ", width-lipgloss.Width(fl.label)+2) + value)
		b.WriteString("\n")
		if fl.err != "" {
			b.WriteString(strings.Repeat(" ", width+4) + fl.err + "\n")
		}
	}
	if !f.creating() {
		hint := f.loc.Text(msgEditHint, nil)
		if f.running {
			hint = f.loc.Text(msgEditHintRunning, l10n.Data{"Name": f.edit.String()})
		}
		b.WriteString("\n" + hint + "\n")
	}
	return b.String()
}

// submit validates the form with the rules of package vm. If the form is
// valid, it returns the name and hardware it describes; otherwise ok is
// false and the returned form shows the errors, focused on the first
// invalid field.
func (f form) submit() (_ form, name vm.Name, spec vm.Spec, ok bool) {
	f.fields = append([]field(nil), f.fields...)
	for i := range f.fields {
		f.fields[i].err = ""
	}
	base, check := vm.DefaultSpec(), vm.Spec.Validate
	if !f.creating() {
		base, check = f.current, f.current.ValidateUpdate
	}
	// Each hardware value is checked together with valid values for the
	// others, so that an error belongs to its field.
	checkField := func(i int, set func(*vm.Spec)) {
		candidate := base
		set(&candidate)
		if err := check(candidate); err != nil {
			f.fields[i].err = f.loc.Error(err)
			return
		}
		set(&spec)
	}
	spec = base
	i := 0
	if f.creating() {
		n, err := vm.ParseName(strings.TrimSpace(f.fields[0].input.Value()))
		if err != nil {
			f.fields[0].err = f.loc.Error(err)
		}
		name = n
		i = 1
	} else {
		name = f.edit
	}
	if cpus, err := strconv.Atoi(strings.TrimSpace(f.fields[i].input.Value())); err != nil {
		f.fields[i].err = f.loc.Text(msgCPUsNotNumber, nil)
	} else {
		checkField(i, func(s *vm.Spec) { s.CPUs = cpus })
	}
	if size, err := vm.ParseSize(strings.TrimSpace(f.fields[i+1].input.Value())); err != nil {
		f.fields[i+1].err = f.loc.Error(err)
	} else {
		checkField(i+1, func(s *vm.Spec) { s.Memory = size })
	}
	if size, err := vm.ParseSize(strings.TrimSpace(f.fields[i+2].input.Value())); err != nil {
		f.fields[i+2].err = f.loc.Error(err)
	} else {
		checkField(i+2, func(s *vm.Spec) { s.Disk = size })
	}
	for j, fl := range f.fields {
		if fl.err != "" {
			return f.move(j - f.focus), vm.Name{}, vm.Spec{}, false
		}
	}
	return f, name, spec, true
}
