package platform

import (
	"errors"
	"fmt"
	"os"
	"sync"
)

// ErrLocked is returned by TryLock when the lock is held already, by this
// or another process.
var ErrLocked = errors.New("already locked")

// TryLock takes an exclusive lock on the file at path, creating the file if
// needed; its directory must exist. It does not wait: if the lock is held,
// by this or any other process, it returns an error wrapping ErrLocked.
//
// The lock lasts until unlock is called or the process exits, however it
// exits, so a crashed process never leaves a stale lock behind. Only the
// first call of unlock has an effect. The file is left in place: deleting
// it could let two processes lock different files under the same name.
func TryLock(path string) (unlock func() error, err error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	if err := lockFile(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	unlock = sync.OnceValue(func() error {
		err := unlockFile(f)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return fmt.Errorf("unlock %s: %w", path, err)
		}
		return nil
	})
	return unlock, nil
}
