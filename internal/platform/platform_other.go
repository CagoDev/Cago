//go:build !windows

package platform

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
)

// Only Windows is supported for now. The functions below keep the package
// compiling on other systems and always fail with errors.ErrUnsupported.

// ListenPipe is not supported on this system.
func ListenPipe(name string) (net.Listener, error) {
	return nil, fmt.Errorf("listen on pipe %s: %w", name, errors.ErrUnsupported)
}

// DialPipe is not supported on this system.
func DialPipe(ctx context.Context, name string) (net.Conn, error) {
	return nil, fmt.Errorf("dial pipe %s: %w", name, errors.ErrUnsupported)
}

// Job is not supported on this system.
type Job struct{}

// NewJob is not supported on this system.
func NewJob() (*Job, error) {
	return nil, fmt.Errorf("create job object: %w", errors.ErrUnsupported)
}

// Assign is not supported on this system.
func (j *Job) Assign(p *os.Process) error {
	return fmt.Errorf("assign process to job: %w", errors.ErrUnsupported)
}

// AssignCurrentProcess is not supported on this system.
func (j *Job) AssignCurrentProcess() error {
	return fmt.Errorf("assign current process to job: %w", errors.ErrUnsupported)
}

// Close does nothing on this system.
func (j *Job) Close() error {
	return nil
}

// SpawnDetached is not supported on this system.
func SpawnDetached(name string, argv []string, attr *os.ProcAttr) (*os.Process, error) {
	return nil, fmt.Errorf("spawn %s: %w", name, errors.ErrUnsupported)
}

// RestrictToCurrentUser is not supported on this system.
func RestrictToCurrentUser(path string) error {
	return fmt.Errorf("restrict %s: %w", path, errors.ErrUnsupported)
}

// EnableVirtualTerminalOutput does nothing on this system: terminals there
// interpret VT escape sequences already. restore does nothing either.
func EnableVirtualTerminalOutput(f *os.File) (restore func() error, err error) {
	return func() error { return nil }, nil
}

// CanonicalPath returns the absolute path of the existing file or directory
// at path with symbolic links resolved.
func CanonicalPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("canonical path of %s: %w", path, err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("canonical path of %s: %w", path, err)
	}
	return resolved, nil
}
