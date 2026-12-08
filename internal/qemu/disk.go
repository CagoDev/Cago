package qemu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"

	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

// sectorSize is the unit of qcow2 image sizes.
const sectorSize = 512

// CreateDisk creates the system disk of a virtual machine: a qcow2 image of
// the given size at disk, backed by the qcow2 base image, which it does not
// change. dir is the directory of the bundled QEMU. The new image refers to
// base by its absolute path, so base must not move afterwards.
//
// size must not be smaller than the virtual size of base: the disk is
// created with the size of base and then grown. CreateDisk never replaces
// an existing file: it first creates disk as an empty file, failing with an
// error that wraps fs.ErrExist if the file exists, and qemu-img then writes
// the image into that file. If CreateDisk fails afterwards, it removes the
// file it created.
func CreateDisk(ctx context.Context, dir, base, disk string, size vm.Size) error {
	base, err := filepath.Abs(base)
	if err != nil {
		return l10n.Wrap(err, msgCreateDisk, nil)
	}
	disk, err = filepath.Abs(disk)
	if err != nil {
		return l10n.Wrap(err, msgCreateDisk, nil)
	}
	args, err := createDiskArgs(base, disk)
	if err != nil {
		return err
	}
	// Reserve the path, so that no file that appears meanwhile is
	// overwritten by qemu-img.
	f, err := os.OpenFile(disk, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return l10n.Wrap(err, msgCreateDisk, nil)
	}
	if err := f.Close(); err != nil {
		return errors.Join(l10n.Wrap(err, msgCreateDisk, nil), removeDisk(disk))
	}
	if err := createDisk(ctx, dir, base, disk, args, size); err != nil {
		return errors.Join(l10n.Wrap(err, msgCreateDiskAt, l10n.Data{"Path": disk}), removeDisk(disk))
	}
	return nil
}

// createDisk writes the image into the reserved file disk: it checks size
// against the virtual size of base, runs qemu-img with args and grows the
// image to size.
func createDisk(ctx context.Context, dir, base, disk string, args []string, size vm.Size) error {
	out, err := runTool(ctx, dir, imgExe, imageInfoArgs(base)...)
	if err != nil {
		return err
	}
	baseSize, err := parseVirtualSize(out)
	if err != nil {
		return l10n.Wrap(err, msgBaseImage, l10n.Data{"Path": base})
	}
	grow, err := diskGrowth(baseSize, size)
	if err != nil {
		return err
	}
	if _, err := runTool(ctx, dir, imgExe, args...); err != nil {
		return err
	}
	if grow {
		return ResizeDisk(ctx, dir, disk, size)
	}
	return nil
}

// removeDisk removes the file that CreateDisk created but could not finish.
func removeDisk(disk string) error {
	if err := os.Remove(disk); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return l10n.Wrap(err, msgRemoveIncompleteDisk, nil)
	}
	return nil
}

// diskGrowth reports whether a disk created with the virtual size base must
// grow to have the requested size. A size smaller than base is an error:
// the guest's partitions fill the base image.
func diskGrowth(base, size vm.Size) (bool, error) {
	if size == 0 || size%sectorSize != 0 {
		return false, fmt.Errorf("disk size %v is not a positive multiple of %d bytes", size, sectorSize)
	}
	if size < base {
		return false, l10n.NewError(msgDiskSmallerThanBase, l10n.Data{"Size": size.String(), "Base": base.String()})
	}
	return size > base, nil
}

// DiskSize returns the virtual size of the qcow2 image disk, which must be
// given by an absolute path. dir is the directory of the bundled QEMU.
func DiskSize(ctx context.Context, dir, disk string) (vm.Size, error) {
	if !filepath.IsAbs(disk) {
		return 0, fmt.Errorf("qemu: disk path %q is not absolute", disk)
	}
	out, err := runTool(ctx, dir, imgExe, imageInfoArgs(disk)...)
	if err != nil {
		return 0, l10n.Wrap(err, msgDiskSizeOf, l10n.Data{"Path": disk})
	}
	size, err := parseVirtualSize(out)
	if err != nil {
		return 0, l10n.Wrap(err, msgDiskSizeOf, l10n.Data{"Path": disk})
	}
	return size, nil
}

// ResizeDisk grows the qcow2 image disk to size. It fails if size is
// smaller than the current size. The file systems in the image are not
// changed; the guest grows them (cloud-init's growpart does so at boot).
// The image must not be in use.
func ResizeDisk(ctx context.Context, dir, disk string, size vm.Size) error {
	disk, err := filepath.Abs(disk)
	if err != nil {
		return l10n.Wrap(err, msgResizeDisk, nil)
	}
	args, err := resizeDiskArgs(disk, size)
	if err != nil {
		return err
	}
	if _, err := runTool(ctx, dir, imgExe, args...); err != nil {
		return l10n.Wrap(err, msgResizeDiskAt, l10n.Data{"Path": disk})
	}
	return nil
}

// createDiskArgs returns the qemu-img arguments that create disk as a qcow2
// image backed by the qcow2 image base, with the virtual size of base.
func createDiskArgs(base, disk string) ([]string, error) {
	if !filepath.IsAbs(base) {
		return nil, fmt.Errorf("qemu: base image path %q is not absolute", base)
	}
	if !filepath.IsAbs(disk) {
		return nil, fmt.Errorf("qemu: disk path %q is not absolute", disk)
	}
	return []string{"create", "-f", "qcow2", "-F", "qcow2", "-b", base, disk}, nil
}

// imageInfoArgs returns the qemu-img arguments that describe the qcow2
// image in JSON.
func imageInfoArgs(image string) []string {
	return []string{"info", "--output=json", "-f", "qcow2", image}
}

// parseVirtualSize returns the virtual size from the output of qemu-img
// info --output=json.
func parseVirtualSize(out []byte) (vm.Size, error) {
	var info struct {
		VirtualSize *int64 `json:"virtual-size"`
	}
	if err := json.Unmarshal(out, &info); err != nil {
		return 0, fmt.Errorf("qemu: decode image information: %w", err)
	}
	if info.VirtualSize == nil || *info.VirtualSize <= 0 {
		return 0, errors.New("qemu: image information has no virtual size")
	}
	return vm.Size(*info.VirtualSize), nil
}

// resizeDiskArgs returns the qemu-img arguments that grow the qcow2 image
// disk to size. qemu-img refuses to shrink an image unless --shrink is
// given, which it never is.
func resizeDiskArgs(disk string, size vm.Size) ([]string, error) {
	if err := checkDisk(disk, size); err != nil {
		return nil, err
	}
	return []string{"resize", "-f", "qcow2", disk, strconv.FormatUint(uint64(size), 10)}, nil
}

// checkDisk reports whether disk and size can be passed to qemu-img.
func checkDisk(disk string, size vm.Size) error {
	if !filepath.IsAbs(disk) {
		return fmt.Errorf("qemu: disk path %q is not absolute", disk)
	}
	if size == 0 || size%sectorSize != 0 {
		return fmt.Errorf("qemu: disk size %v is not a positive multiple of %d bytes", size, sectorSize)
	}
	return nil
}
