package agent

import (
	"context"
	"io"

	"github.com/CagoDev/cago/internal/mount"
	"golang.org/x/crypto/ssh"
)

// MountStarter starts a mount, as mount.Start does.
type MountStarter = func(ctx context.Context, client *ssh.Client, hostDir, guestDir string) (*mount.Mount, error)

// SetMountStarter makes the agent of cfg start mounts with start instead of
// mount.Start, so that tests can hold a mount start.
func SetMountStarter(cfg *Config, start MountStarter) { cfg.startMount = start }

// HostCommand is the process of a host hook, as a HostRunner runs it.
type HostCommand = hostCommand

// HostRunner runs the process of a host hook, as Config's runHost does.
type HostRunner = func(ctx context.Context, cmd HostCommand) (status int, leftovers io.Closer, err error)

// SetHostRunner makes the agent of cfg run the processes of host hooks with
// run instead of as real processes, so that tests in synctest bubbles can
// run host hooks.
func SetHostRunner(cfg *Config, run HostRunner) { cfg.runHost = run }

// RunProcess is the production HostRunner, for the tests with real
// processes.
var RunProcess HostRunner = runProcess
