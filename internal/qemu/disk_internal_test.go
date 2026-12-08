package qemu

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/CagoDev/cago/internal/vm"
)

func TestCreateDiskArgs(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	base := filepath.Join(dir, "images", "debian 13, genericcloud.qcow2")
	disk := filepath.Join(dir, "data", "work", "disk.qcow2")

	// qemu-img create [-f fmt] [-F backing_fmt] [-b backing_file] filename
	// [size]. Without a size, the new image has the virtual size of the
	// backing image, so it can never be smaller. File names are plain
	// arguments, not option lists, so commas are not doubled.
	want := []string{"create", "-f", "qcow2", "-F", "qcow2", "-b", base, disk}
	got, err := createDiskArgs(base, disk)
	if err != nil {
		t.Fatalf("createDiskArgs: %v", err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("createDiskArgs =\n%q\nwant\n%q", got, want)
	}
}

func TestImageInfoArgs(t *testing.T) {
	t.Parallel()

	base := filepath.Join(t.TempDir(), "base.qcow2")
	want := []string{"info", "--output=json", "-f", "qcow2", base}
	if got := imageInfoArgs(base); !slices.Equal(got, want) {
		t.Errorf("imageInfoArgs = %q, want %q", got, want)
	}
}

func TestParseVirtualSize(t *testing.T) {
	t.Parallel()

	// Abridged output of qemu-img info --output=json for the Debian 13
	// genericcloud image; the virtual size is 3 GiB.
	out := `{
    "children": [
        {
            "name": "file",
            "info": {
                "children": [],
                "virtual-size": 343736320,
                "filename": "debian-13-genericcloud-amd64.qcow2",
                "format": "file",
                "actual-size": 343736320,
                "dirty-flag": false
            }
        }
    ],
    "virtual-size": 3221225472,
    "filename": "debian-13-genericcloud-amd64.qcow2",
    "cluster-size": 65536,
    "format": "qcow2",
    "actual-size": 343736320,
    "dirty-flag": false
}`
	got, err := parseVirtualSize([]byte(out))
	if err != nil {
		t.Fatalf("parseVirtualSize: %v", err)
	}
	if got != 3*vm.GiB {
		t.Errorf("parseVirtualSize = %v, want 3GiB", got)
	}

	for _, bad := range []string{"", "not JSON", `{"format": "qcow2"}`, `{"virtual-size": 0}`, `{"virtual-size": -1}`} {
		if size, err := parseVirtualSize([]byte(bad)); err == nil {
			t.Errorf("parseVirtualSize(%q) = %v, want an error", bad, size)
		}
	}
}

func TestDiskGrowth(t *testing.T) {
	t.Parallel()

	base := 3 * vm.GiB
	tests := []struct {
		name    string
		size    vm.Size
		grow    bool
		wantErr bool
	}{
		{"larger than the base", 20 * vm.GiB, true, false},
		{"as large as the base", 3 * vm.GiB, false, false},
		// The guest's partitions fill the base image; a smaller disk
		// would cut them off.
		{"smaller than the base", 2 * vm.GiB, false, true},
		{"zero", 0, false, true},
		// qcow2 sizes are whole 512-byte sectors.
		{"not whole sectors", 20*vm.GiB + 100, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			grow, err := diskGrowth(base, tt.size)
			if (err != nil) != tt.wantErr || grow != tt.grow {
				t.Errorf("diskGrowth(%v, %v) = %v, %v; want grow %v, error %v", base, tt.size, grow, err, tt.grow, tt.wantErr)
			}
		})
	}
}

func TestResizeDiskArgs(t *testing.T) {
	t.Parallel()

	disk := filepath.Join(t.TempDir(), "disk.qcow2")
	// qemu-img resize [-f fmt] filename size. Without --shrink, qemu-img
	// refuses to make the image smaller.
	want := []string{"resize", "-f", "qcow2", disk, "32212254720"}
	got, err := resizeDiskArgs(disk, 30*vm.GiB)
	if err != nil {
		t.Fatalf("resizeDiskArgs: %v", err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("resizeDiskArgs =\n%q\nwant\n%q", got, want)
	}
	for _, size := range []vm.Size{0, 30*vm.GiB + 1} {
		if args, err := resizeDiskArgs(disk, size); err == nil {
			t.Errorf("resizeDiskArgs(%v) = %q, want an error", size, args)
		}
	}
	if args, err := resizeDiskArgs("disk.qcow2", 30*vm.GiB); err == nil {
		t.Errorf("resizeDiskArgs(relative path) = %q, want an error", args)
	}
}

func TestCreateDiskArgsRejectsInvalidInput(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	base := filepath.Join(dir, "base.qcow2")
	disk := filepath.Join(dir, "disk.qcow2")
	tests := []struct {
		name       string
		base, disk string
	}{
		// qemu-img stores the backing path in the new image as given and
		// resolves a relative one against the image's directory.
		{"relative base", "base.qcow2", disk},
		{"relative disk", base, "disk.qcow2"},
		{"empty base", "", disk},
		{"empty disk", base, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if args, err := createDiskArgs(tt.base, tt.disk); err == nil {
				t.Errorf("createDiskArgs = %q, want an error", args)
			}
		})
	}
}
