package platform

import (
	"fmt"
	"strings"

	"golang.org/x/sys/windows"
)

// Flags of GetFinalPathNameByHandle, from fileapi.h; golang.org/x/sys/windows
// does not define them.
const (
	fileNameNormalized = 0x0
	volumeNameDOS      = 0x0
)

// CanonicalPath returns the canonical spelling of the existing file or
// directory at path: absolute, with symbolic links, junctions and subst
// drives resolved, 8.3 short names expanded, the letter case as stored on
// disk, and without a \\?\ prefix or trailing separator. Callers use it
// before PipeName so that every spelling of a data directory maps to the
// same pipe.
func CanonicalPath(path string) (string, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", fmt.Errorf("canonical path of %s: %w", path, err)
	}
	// FILE_FLAG_BACKUP_SEMANTICS is required to open directories. No access
	// rights are needed to query the name.
	h, err := windows.CreateFile(p, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", fmt.Errorf("canonical path of %s: %w", path, err)
	}
	defer windows.CloseHandle(h)

	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), fileNameNormalized|volumeNameDOS)
		if err != nil {
			return "", fmt.Errorf("canonical path of %s: %w", path, err)
		}
		if n < uint32(len(buf)) {
			return trimLongPathPrefix(windows.UTF16ToString(buf[:n])), nil
		}
		// n is the required size including the terminating NUL.
		buf = make([]uint16, n)
	}
}

// trimLongPathPrefix turns \\?\C:\dir into C:\dir and \\?\UNC\host\share
// into \\host\share.
func trimLongPathPrefix(path string) string {
	if rest, ok := strings.CutPrefix(path, `\\?\UNC\`); ok {
		return `\\` + rest
	}
	return strings.TrimPrefix(path, `\\?\`)
}
