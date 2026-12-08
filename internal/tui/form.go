package tui

import (
	"fmt"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/vm"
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
// with the default hardware.
func newCreateForm() form {
	spec := vm.DefaultSpec()
	name := newInput("")
	name.Placeholder = "lowercase letters, digits and -"
	f := form{fields: []field{
		{label: "Name", input: name},
		{label: "CPUs", input: newInput(fmt.Sprint(spec.CPUs))},
		{label: "Memory", input: newInput(spec.Memory.String())},
		{label: "Disk", input: newInput(spec.Disk.String())},
	}}
	f.fields[0].input.Focus()
	return f
}

// newEditForm returns the form that edits the hardware of the virtual
// machine described by info, filled in with its current hardware.
func newEditForm(info app.Info) form {
	f := form{
		edit:    info.Name,
		current: info.Spec,
		running: info.State != vm.Stopped,
		fields: []field{
			{label: "CPUs", input: newInput(fmt.Sprint(info.Spec.CPUs))},
			{label: "Memory", input: newInput(info.Spec.Memory.String())},
			{label: "Disk", input: newInput(info.Spec.Disk.String())},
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
		b.WriteString("New virtual machine\n\n")
	} else {
		fmt.Fprintf(&b, "Edit %s\n\n", f.edit)
	}
	width := 0
	for _, fl := range f.fields {
		width = max(width, len(fl.label))
	}
	for i, fl := range f.fields {
		// Only the focused field shows the input with its cursor.
		marker, value := "  ", fl.input.Value()
		if i == f.focus {
			marker, value = "> ", fl.input.View()
		}
		b.WriteString(marker + fl.label + strings.Repeat(" ", width-len(fl.label)+2) + value)
		b.WriteString("\n")
		if fl.err != "" {
			b.WriteString(strings.Repeat(" ", width+4) + fl.err + "\n")
		}
	}
	if !f.creating() {
		b.WriteString("\nThe disk can only grow.")
		if f.running {
			fmt.Fprintf(&b, " %s is running; changes take effect on its next start.", f.edit)
		}
		b.WriteString("\n")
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
			f.fields[i].err = specText(err)
			return
		}
		set(&spec)
	}
	spec = base
	i := 0
	if f.creating() {
		n, err := vm.ParseName(strings.TrimSpace(f.fields[0].input.Value()))
		if err != nil {
			f.fields[0].err = err.Error()
		}
		name = n
		i = 1
	} else {
		name = f.edit
	}
	if cpus, err := strconv.Atoi(strings.TrimSpace(f.fields[i].input.Value())); err != nil {
		f.fields[i].err = "CPUs must be a whole number"
	} else {
		checkField(i, func(s *vm.Spec) { s.CPUs = cpus })
	}
	if size, err := vm.ParseSize(strings.TrimSpace(f.fields[i+1].input.Value())); err != nil {
		f.fields[i+1].err = err.Error()
	} else {
		checkField(i+1, func(s *vm.Spec) { s.Memory = size })
	}
	if size, err := vm.ParseSize(strings.TrimSpace(f.fields[i+2].input.Value())); err != nil {
		f.fields[i+2].err = err.Error()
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

// specText returns the message of err, an error of Spec.Validate or
// Spec.ValidateUpdate, without the generic prefix.
func specText(err error) string {
	return strings.ReplaceAll(err.Error(), vm.ErrInvalidSpec.Error()+": ", "")
}
