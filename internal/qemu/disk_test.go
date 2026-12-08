package qemu_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/CagoDev/cago/internal/qemu"
	"github.com/CagoDev/cago/internal/vm"
)

func TestCreateDiskLeavesNothingBehindOnFailure(t *testing.T) {
	t.Parallel()

	// The QEMU directory does not exist, so qemu-img cannot run and no
	// process is started. CreateDisk reserves the disk path first; the
	// reservation must be removed again.
	dir := t.TempDir()
	disk := filepath.Join(dir, "disk.qcow2")
	if err := qemu.CreateDisk(t.Context(), filepath.Join(dir, "no-qemu"), filepath.Join(dir, "base.qcow2"), disk, 20*vm.GiB); err == nil {
		t.Fatal("CreateDisk without qemu-img succeeded, want an error")
	}
	if _, err := os.Lstat(disk); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("disk left behind: Lstat error %v, want %v", err, fs.ErrNotExist)
	}
}

func TestDiskSizeRequiresAbsolutePath(t *testing.T) {
	t.Parallel()

	// The path is checked before qemu-img runs, so the QEMU directory does
	// not need to exist.
	if size, err := qemu.DiskSize(t.Context(), filepath.Join(t.TempDir(), "no-qemu"), "disk.qcow2"); err == nil {
		t.Errorf("DiskSize(relative path) = %v, want an error", size)
	}
}

func TestCreateDiskRefusesToOverwrite(t *testing.T) {
	t.Parallel()

	// qemu-img create replaces an existing file, which would destroy the
	// virtual machine's data. The check happens before qemu-img runs, so
	// the QEMU directory does not need to exist.
	dir := t.TempDir()
	disk := filepath.Join(dir, "disk.qcow2")
	if err := os.WriteFile(disk, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := qemu.CreateDisk(t.Context(), filepath.Join(dir, "no-qemu"), filepath.Join(dir, "base.qcow2"), disk, 20*vm.GiB)
	if !errors.Is(err, fs.ErrExist) {
		t.Errorf("CreateDisk error %v, want %v", err, fs.ErrExist)
	}
	if data, _ := os.ReadFile(disk); string(data) != "data" {
		t.Errorf("disk content %q, want it unchanged", data)
	}
}
