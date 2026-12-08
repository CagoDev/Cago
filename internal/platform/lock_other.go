//go:build !windows && !unix

package platform

import (
	"errors"
	"os"
)

// lockFile is not supported on this system.
func lockFile(f *os.File) error {
	return errors.ErrUnsupported
}

// unlockFile is not supported on this system.
func unlockFile(f *os.File) error {
	return errors.ErrUnsupported
}
