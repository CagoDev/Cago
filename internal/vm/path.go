package vm

import (
	"errors"
	"fmt"
	"strings"
)

// ErrUnsupportedPath is returned (wrapped) for host paths that are valid on
// Windows but cannot be mounted: network (UNC) paths such as \\server\share
// and \\?\UNC\server\share, and device paths that do not name a directory on
// a drive letter, such as \\.\PhysicalDrive0 or \\?\Volume{...}\.
var ErrUnsupportedPath = errors.New("unsupported host path")

// GuestPath returns the path inside the virtual machine at which the absolute
// Windows path hostPath is mounted. The mapping follows WSL: the drive letter
// becomes a lowercase directory under /mnt and the rest of the path is kept as
// is, so E:\Project\Cago_dev maps to /mnt/e/Project/Cago_dev and D:\ maps to
// /mnt/d.
//
// Both '\' and '/' are accepted as separators, and repeated or trailing
// separators are ignored. GuestPath is pure string manipulation and behaves
// the same on every operating system. A local device prefix on a drive path,
// as in \\?\C:\foo or \\.\C:\foo, is removed, so these map like C:\foo.
//
// Relative and drive-relative paths (such as "Project", `\Project`, "C:" or
// "C:Project") and paths containing "." or ".." components are rejected rather
// than resolved. Network and device paths are rejected with an error wrapping
// ErrUnsupportedPath.
func GuestPath(hostPath string) (string, error) {
	drive, parts, err := parseHostPath(hostPath)
	if err != nil {
		return "", err
	}
	return "/mnt/" + strings.Join(append([]string{drive}, parts...), "/"), nil
}

// parseHostPath splits an absolute Windows path into its lowercase drive
// letter and its non-empty components.
func parseHostPath(p string) (string, []string, error) {
	dosPath := p
	if len(p) >= 2 && isSeparator(rune(p[0])) && isSeparator(rune(p[1])) {
		// A local device prefix (\\?\ or \\.\) followed by a drive path, as
		// produced by long-path APIs, names an ordinary local directory.
		if len(p) < 4 || (p[2] != '?' && p[2] != '.') || !isSeparator(rune(p[3])) || !isDrivePath(p[4:]) {
			return "", nil, fmt.Errorf("%w: %q is a network or device path", ErrUnsupportedPath, p)
		}
		dosPath = p[4:]
	}
	if !isDrivePath(dosPath) {
		return "", nil, fmt.Errorf("host path %q is not an absolute path starting with a drive letter", p)
	}
	drive := strings.ToLower(dosPath[:1])
	parts := strings.FieldsFunc(dosPath[2:], isSeparator)
	for _, c := range parts {
		if c == "." || c == ".." {
			return "", nil, fmt.Errorf("host path %q contains a %q component", p, c)
		}
	}
	return drive, parts, nil
}

// isDrivePath reports whether p starts with a drive letter, a colon and a
// separator, as in C:\.
func isDrivePath(p string) bool {
	return len(p) >= 3 && isASCIILetter(p[0]) && p[1] == ':' && isSeparator(rune(p[2]))
}

// isASCIILetter reports whether c is an ASCII letter.
func isASCIILetter(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// isSeparator reports whether r separates components of a Windows path.
func isSeparator(r rune) bool {
	return r == '\\' || r == '/'
}
