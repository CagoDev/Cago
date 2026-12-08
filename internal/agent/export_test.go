package agent

import (
	"context"

	"github.com/CagoDev/cago/internal/mount"
	"golang.org/x/crypto/ssh"
)

// MountStarter starts a mount, as mount.Start does.
type MountStarter = func(ctx context.Context, client *ssh.Client, hostDir, guestDir string) (*mount.Mount, error)

// SetMountStarter makes the agent of cfg start mounts with start instead of
// mount.Start, so that tests can hold a mount start.
func SetMountStarter(cfg *Config, start MountStarter) { cfg.startMount = start }
