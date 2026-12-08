package mount

import (
	"fmt"

	"golang.org/x/sys/windows"
)

// diskSpace reports the size of the volume holding dir, the free space on it,
// and the free space available to the current user, in bytes.
func diskSpace(dir string) (total, free, avail uint64, err error) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, 0, 0, err
	}
	if err := windows.GetDiskFreeSpaceEx(p, &avail, &total, &free); err != nil {
		return 0, 0, 0, fmt.Errorf("query free disk space: %w", err)
	}
	return total, free, avail, nil
}
