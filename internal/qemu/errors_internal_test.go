package qemu

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

// timedOut returns a context that has ended because the start took longer
// than startTimeout.
func timedOut(t *testing.T) context.Context {
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(errStartTimeout)
	return ctx
}

// The errors that tell the user why a virtual machine did not start or
// stop, or why its disk could not be made, are rendered by l10n; in English
// they read as their Error method returns them.
func TestErrorsInEnglish(t *testing.T) {
	t.Parallel()

	const errorLog = `C:\cago\data\work\logs\qemu.log`
	smaller := func() error {
		_, err := diskGrowth(3*vm.GiB, 2*vm.GiB)
		return err
	}
	tests := []struct {
		name string
		err  error
		want string
		is   error // the error that errors.Is must match, if any
	}{
		{"exited while starting", errExited, "qemu: exited while starting", errExited},
		{"stopped while starting", errStopped, "qemu: stopped while starting", errStopped},
		{
			"exited with a status while starting",
			exitedWhileStarting(errors.New("exit status 1"), errorLog),
			`qemu: exited while starting: exit status 1 (see C:\cago\data\work\logs\qemu.log)`,
			errExited,
		},
		{
			"exited with status 0 while starting",
			exitedWhileStarting(nil, errorLog),
			`qemu: exited while starting: exit status 0 (see C:\cago\data\work\logs\qemu.log)`,
			errExited,
		},
		{
			"exited unexpectedly",
			exitedUnexpectedly(errors.New("exit status 1"), errorLog),
			`qemu: exited unexpectedly: exit status 1 (see C:\cago\data\work\logs\qemu.log)`,
			nil,
		},
		{
			"no QMP greeting in time",
			stepError(timedOut(t), msgNoQMPGreeting, io.EOF),
			"qemu: start: QEMU sent no QMP greeting within 1m0s: timed out",
			errStartTimeout,
		},
		{
			"no network connection in time",
			stepError(timedOut(t), msgNoNetworkConnection, io.EOF),
			"qemu: start: QEMU did not connect its network card within 1m0s: timed out",
			errStartTimeout,
		},
		{
			"no answer to query-accelerators in time",
			stepError(timedOut(t), msgNoAcceleratorAnswer, io.EOF),
			"qemu: start: QEMU did not answer query-accelerators within 1m0s: timed out",
			errStartTimeout,
		},
		{"start", startFailed(fs.ErrPermission), "qemu: start: permission denied", fs.ErrPermission},
		{
			"disk smaller than the base image",
			smaller(),
			"disk size 2GiB is smaller than the base image (3GiB)",
			nil,
		},
		{
			"not the bundled QEMU",
			checkVersion([]byte("QEMU emulator version 10.2.0\n")),
			`qemu: "QEMU emulator version 10.2.0" is not the QEMU build bundled with Cago (cago-whpx-nested)`,
			nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.err.Error(); got != tt.want {
				t.Errorf("Error() = %q, want %q", got, tt.want)
			}
			if got := l10n.New().Error(tt.err); got != tt.want {
				t.Errorf("l10n.New().Error = %q, want %q", got, tt.want)
			}
			if tt.is != nil && !errors.Is(tt.err, tt.is) {
				t.Errorf("errors.Is(%v, %v) = false, want true", tt.err, tt.is)
			}
		})
	}
}

// A step that fails for another reason than the start timeout keeps its
// error, or reports errExited if QEMU exited.
func TestStepErrorWithoutTimeout(t *testing.T) {
	t.Parallel()

	if err := stepError(t.Context(), msgNoQMPGreeting, io.EOF); err != io.EOF {
		t.Errorf("stepError = %v, want %v", err, io.EOF)
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(errExited)
	if err := stepError(ctx, msgNoQMPGreeting, io.EOF); err != errExited {
		t.Errorf("stepError after QEMU exited = %v, want %v", err, errExited)
	}
}

// The error of a disk that cannot be created names the disk in English and
// in its rendering by l10n.
func TestCreateDiskErrorInEnglish(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	disk := filepath.Join(dir, "disk.qcow2")
	err := CreateDisk(t.Context(), filepath.Join(dir, "no-qemu"), filepath.Join(dir, "base.qcow2"), disk, 20*vm.GiB)
	if err == nil {
		t.Fatal("CreateDisk without qemu-img succeeded, want an error")
	}
	want := "qemu: create disk " + disk + ": qemu: "
	if got := l10n.New().Error(err); !strings.HasPrefix(got, want) {
		t.Errorf("l10n.New().Error = %q, want it to start with %q", got, want)
	}
}
