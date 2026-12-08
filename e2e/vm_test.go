//go:build e2e && windows

package e2e

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/vm"
)

// createTimeout bounds app.Service.Create with the base image in place:
// verifying the image and creating the disk.
const createTimeout = 3 * time.Minute

// smallSpec is the hardware of the test virtual machines: 1 CPU, 1 GiB of
// memory and the default disk.
func smallSpec() vm.Spec {
	spec := vm.DefaultSpec()
	spec.CPUs = 1
	spec.Memory = vm.GiB
	return spec
}

// mustName parses a virtual machine name.
func mustName(t *testing.T, s string) vm.Name {
	t.Helper()
	name, err := vm.ParseName(s)
	if err != nil {
		t.Fatal(err)
	}
	return name
}

// create creates the virtual machine called name with spec through the
// in-process app.Service and deletes it at the end of the test if the test
// has not.
func (e *environment) create(t *testing.T, name vm.Name, spec vm.Spec) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), createTimeout)
	defer cancel()
	start := time.Now()
	err := e.svc.Create(ctx, name, spec, func(p app.CreateProgress) {
		if p.Stage == vm.StageCreatingDisk {
			t.Logf("create %s: %v", name, p.Stage)
		}
	})
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	t.Logf("created %s (%+v) in %v", name, spec, time.Since(start).Round(time.Millisecond))
	t.Cleanup(func() {
		if _, err := e.store.Load(name); errors.Is(err, app.ErrNotFound) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
		defer cancel()
		if err := e.svc.Delete(ctx, name); err != nil {
			t.Errorf("delete %s at the end of the test: %v", name, err)
		}
	})
}

// logTails logs the end of each of files, if the test has failed, to help
// tell why.
func logTails(t *testing.T, files ...string) {
	t.Helper()
	if !t.Failed() {
		return
	}
	for _, f := range files {
		t.Logf("--- end of %s:\n%s", f, tail(f, 4096))
	}
}

// tail returns the last n bytes of the file path, or why it cannot.
func tail(path string, n int64) string {
	f, err := os.Open(path)
	if err != nil {
		return err.Error()
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err.Error()
	}
	if off := fi.Size() - n; off > 0 {
		if _, err := f.Seek(off, io.SeekStart); err != nil {
			return err.Error()
		}
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return fmt.Sprintf("%s (read: %v)", data, err)
	}
	return string(data)
}

// logFiles returns the log files of the virtual machine called name.
func (e *environment) logFiles(name vm.Name) []string {
	logs := e.store.VMPaths(name).Logs
	var files []string
	for _, f := range []string{"agent-stderr.log", "agent.log", "qemu.log", "serial.log"} {
		files = append(files, filepath.Join(logs, f))
	}
	return files
}
