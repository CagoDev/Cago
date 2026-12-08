//go:build !windows

package mount

import "github.com/pkg/sftp"

// diskSpace is only implemented on Windows, the only supported host.
func diskSpace(string) (total, free, avail uint64, err error) {
	return 0, 0, 0, sftp.ErrSSHFxOpUnsupported
}
