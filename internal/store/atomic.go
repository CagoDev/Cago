package store

import (
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

// tempPrefix starts the names of temporary files. The leading dot keeps them
// apart from real files: no file or directory name used by the store starts
// with a dot, and neither can a virtual machine name.
const tempPrefix = ".tmp-"

// Bounded retry of operations that fail because another process has the file
// open (see transient).
const (
	retryAttempts = 5
	retryDelay    = 25 * time.Millisecond
)

// writeFileAtomic replaces the file at path with data (architecture §4.8.2).
// data is written to a temporary file in the same directory, synced to disk
// and then renamed over path, so path holds either the old or the new
// contents even if the process or the system stops halfway. On error, path is
// unchanged and the temporary file is removed. The directory must exist.
//
// The directory is opened as an os.Root for the duration of the call only: a
// long-lived handle would keep the directory from being deleted on Windows.
// Renaming through the root replaces the target even while readers that use
// readFile have it open.
func writeFileAtomic(path string, data []byte) (err error) {
	dir, base := filepath.Split(path)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()

	tmp := tempPrefix + base + "-" + rand.Text()
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, removeIfExists(root, tmp))
		}
	}()
	if _, err := f.Write(data); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := f.Sync(); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := f.Close(); err != nil {
		return err
	}
	return retry(func() error { return root.Rename(tmp, base) })
}

// readFile returns the contents of the file at path. It opens the file in a
// way that does not keep writeFileAtomic from replacing it, and retries while
// the file is briefly inaccessible.
func readFile(path string) (data []byte, err error) {
	dir, base := filepath.Split(path)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	err = retry(func() error {
		var err error
		data, err = root.ReadFile(base)
		return err
	})
	return data, err
}

// removeIfExists removes the file name in root. A missing file is not an
// error.
func removeIfExists(root *os.Root, name string) error {
	if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// retry calls op until it succeeds, fails with an error that is not
// transient, or has been called retryAttempts times.
func retry(op func() error) error {
	var err error
	for i := range retryAttempts {
		if i > 0 {
			time.Sleep(retryDelay)
		}
		if err = op(); err == nil || !transient(err) {
			return err
		}
	}
	return err
}

// Windows error codes that transient recognises.
const (
	errorSharingViolation syscall.Errno = 32 // ERROR_SHARING_VIOLATION
	errorLockViolation    syscall.Errno = 33 // ERROR_LOCK_VIOLATION
)

// transient reports whether err may go away on its own. On Windows, a file
// that another process (an editor, a virus scanner, an indexer) has open
// without delete sharing cannot be replaced (access denied) and may refuse
// to be opened (sharing violation) for a short time. Other systems have no
// such errors.
func transient(err error) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	var errno syscall.Errno
	if errors.As(err, &errno) && (errno == errorSharingViolation || errno == errorLockViolation) {
		return true
	}
	return errors.Is(err, fs.ErrPermission)
}
