// Package tui is the terminal user interface of Cago: it lists the virtual
// machines and creates, edits, deletes, starts and stops them, and enters
// the shell of one (architecture §2.1). It holds only interface state and
// rendering; every operation is carried out by package app.
//
// The model never performs I/O in Update. An operation is described by a
// request value, which Run turns into a Bubble Tea command calling
// app.Service; the result comes back to Update as a message.
package tui

import (
	"context"
	"errors"
	"os"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/l10n"
)

// Options holds what Run needs. All fields are required.
type Options struct {
	// Service carries out the operations.
	Service *app.Service
	// In and Out are the console. The TUI hands them over to the shell of a
	// virtual machine while it runs. In must be os.Stdin: when a shell
	// ends, the read of its input still pending is cancelled, and the
	// cancellable reader used for that (ultraviolet's) can cancel reads
	// only on the standard input handle; any other file would leave a read
	// behind that swallows the first key press back in the TUI.
	In, Out *os.File
	// NewTerminal returns the terminal that a shell is attached to; it is
	// called each time a virtual machine is entered. The entry point
	// provides it and is responsible for the console modes: the Terminal
	// puts In into raw mode, and the entry point enables VT output on Out
	// together with it, because the guest writes VT sequences.
	NewTerminal func() *app.Terminal
	// Localizer renders the texts of the TUI in the user's language.
	Localizer *l10n.Localizer
}

// shutdownWait is how long Run waits, after the program has ended, for
// operations that are still running.
const shutdownWait = 5 * time.Second

// Run runs the TUI on the console until the user quits or ctx ends.
//
// Run does not leave work behind: when the program ends, it cancels the
// operations that are still running and waits for them, at most
// shutdownWait (5 seconds), so that, for example, a cancelled Create can
// remove what it has created. Quitting normally waits for the operations
// in the TUI already; this matters when the user forces the quit or ctx
// ends.
func Run(ctx context.Context, opts Options) error {
	switch {
	case opts.Service == nil:
		return errors.New("tui: no service")
	case opts.In == nil || opts.Out == nil:
		return errors.New("tui: no console")
	case opts.NewTerminal == nil:
		return errors.New("tui: no NewTerminal")
	case opts.Localizer == nil:
		return errors.New("tui: no Localizer")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	e := &env{ctx: ctx, opts: opts}
	p := tea.NewProgram(newModel(opts.Localizer, e.perform),
		tea.WithContext(ctx), tea.WithInput(opts.In), tea.WithOutput(opts.Out))
	_, err := p.Run()
	cancel()
	e.ops.wait(shutdownWait)
	return err
}
