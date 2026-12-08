package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/CagoDev/cago/internal/image"
	"github.com/CagoDev/cago/internal/qemu"
	"github.com/CagoDev/cago/internal/vm"
)

// baseImage is the pinned base image of new virtual machines: a dated
// build of the Debian 13 genericcloud image (architecture §4.6.1).
var baseImage = image.Source{
	URL:    "https://cloud.debian.org/images/cloud/trixie/20261130-2678/debian-13-genericcloud-amd64-20261130-2678.qcow2",
	SHA512: "f5bb8e84eb2b99de53f38b2cfaad68364bdcebace3007235c367678f03b628d18b09fc20ee214c25c85a6f3e6eb4cdb68fce9978337e8939ca1f35d76ecf8407",
	Size:   343998464,
}

// qemuVersion names the directory of the QEMU build bundled with this
// version of Cago (architecture §4.7).
const qemuVersion = "11.1.93"

// bundledQEMUDir returns the directory of the bundled QEMU under the
// runtime directory of the data directory.
func bundledQEMUDir(runtimeDir string) string {
	return filepath.Join(runtimeDir, "qemu", qemuVersion)
}

// checkQEMU reports an error naming dir if the bundled QEMU is not
// installed there. Cago never falls back to another QEMU.
func checkQEMU(dir string) error {
	fi, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("the bundled QEMU %s is not installed: %s does not exist", qemuVersion, dir)
	case err != nil:
		return fmt.Errorf("the bundled QEMU %s: %w", qemuVersion, err)
	case !fi.IsDir():
		return fmt.Errorf("the bundled QEMU %s is not installed: %s is not a directory", qemuVersion, dir)
	}
	return nil
}

// createDisk returns the app.Config.CreateDisk of the bundled QEMU in dir.
func createDisk(dir string) func(ctx context.Context, base, disk string, size vm.Size) error {
	return func(ctx context.Context, base, disk string, size vm.Size) error {
		if err := checkQEMU(dir); err != nil {
			return err
		}
		return qemu.CreateDisk(ctx, dir, base, disk, size)
	}
}
