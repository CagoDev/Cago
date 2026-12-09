// Package agent runs one virtual machine: it starts the machine, waits until
// the guest is ready, serves the CLI and TUI over the agent protocol
// (package api), mounts host directories on request, runs the hooks of the
// virtual machine (hooks.md) and stops the machine.
package agent

import (
	"context"
	"net"
)

// Machine is a running virtual machine as the agent sees it. The production
// implementation is qemu.Machine; tests use the stand-in in package
// agenttest, whose behaviour is checked against the real machine by the
// contract in agenttest.
//
// A Machine is started at most once. All methods are safe for concurrent use.
type Machine interface {
	// Start boots the machine and returns once it is running. The guest may
	// still be booting: Start does not wait for any guest service. If Start
	// returns an error, the machine is not running and Done is closed.
	Start(ctx context.Context) error

	// Stop shuts the machine down, gracefully if possible, and returns once it
	// has exited or ctx is done. Calling Stop on a machine that has already
	// exited, or more than once, returns nil.
	Stop(ctx context.Context) error

	// Done is closed when the machine has exited, for whatever reason.
	Done() <-chan struct{}

	// Wait blocks until the machine has exited. It returns nil if the machine
	// shut down cleanly, either because Stop was called or because the guest
	// powered itself off, and an error describing the failure if it crashed
	// or could not be started.
	Wait() error

	// DialGuest connects to a TCP port of the guest. It fails once the
	// machine has exited.
	DialGuest(ctx context.Context, port uint16) (net.Conn, error)
}
