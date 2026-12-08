package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/image"
	"github.com/CagoDev/cago/internal/l10n"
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

// The errors about the bundled QEMU.
var (
	msgQEMUMissing = &i18n.Message{
		ID:          "main.qemuMissing",
		Description: "Error: the QEMU that comes with cago, of version Version, is not installed in the directory Dir.",
		Other:       "the bundled QEMU {{.Version}} is not installed: {{.Dir}} does not exist",
	}
	msgQEMUNotADirectory = &i18n.Message{
		ID:          "main.qemuNotADirectory",
		Description: "Error: the QEMU that comes with cago, of version Version, is not installed: Dir, where it belongs, is a file.",
		Other:       "the bundled QEMU {{.Version}} is not installed: {{.Dir}} is not a directory",
	}
	msgQEMUUnreadable = &i18n.Message{
		ID:          "main.qemuUnreadable",
		Description: "Error: the directory of the QEMU that comes with cago, of version Version, cannot be checked. The reason follows after a colon.",
		Other:       "the bundled QEMU {{.Version}}",
	}
)

// checkQEMU reports an error naming dir if the bundled QEMU is not
// installed there. Cago never falls back to another QEMU.
func checkQEMU(dir string) error {
	fi, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return l10n.NewError(msgQEMUMissing, l10n.Data{"Version": qemuVersion, "Dir": dir})
	case err != nil:
		return l10n.Wrap(err, msgQEMUUnreadable, l10n.Data{"Version": qemuVersion})
	case !fi.IsDir():
		return l10n.NewError(msgQEMUNotADirectory, l10n.Data{"Version": qemuVersion, "Dir": dir})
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
