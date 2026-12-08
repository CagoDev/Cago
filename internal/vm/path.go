package vm

import (
	"strconv"
	"strings"

	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/l10n"
)

// ErrUnsupportedPath is matched (errors.Is) by the errors for host paths
// that are valid on Windows but cannot be mounted: network (UNC) paths such
// as \\server\share and \\?\UNC\server\share, and device paths that do not
// name a directory on a drive letter, such as \\.\PhysicalDrive0 or
// \\?\Volume{...}\.
var ErrUnsupportedPath = l10n.NewError(msgUnsupportedPath, nil)

var (
	msgUnsupportedPath = &i18n.Message{ID: "vm.unsupportedPath", Other: "unsupported host path"}
	msgNetworkPath     = &i18n.Message{
		ID:          "vm.networkPath",
		Description: "Path is a Windows path in double quotes, with each backslash doubled.",
		Other:       "unsupported host path: {{.Path}} is a network or device path",
	}
	msgRelativePath = &i18n.Message{
		ID:          "vm.relativePath",
		Description: "Path is a Windows path in double quotes, with each backslash doubled.",
		Other:       "host path {{.Path}} is not an absolute path starting with a drive letter",
	}
	msgDotComponent = &i18n.Message{
		ID:          "vm.dotComponent",
		Description: "Path is a Windows path in double quotes, with each backslash doubled; Component is \".\" or \"..\" in double quotes.",
		Other:       "host path {{.Path}} contains a {{.Component}} component",
	}
)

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
			return "", nil, l10n.Mark(ErrUnsupportedPath, msgNetworkPath, l10n.Data{"Path": strconv.Quote(p)})
		}
		dosPath = p[4:]
	}
	if !isDrivePath(dosPath) {
		return "", nil, l10n.NewError(msgRelativePath, l10n.Data{"Path": strconv.Quote(p)})
	}
	drive := strings.ToLower(dosPath[:1])
	parts := strings.FieldsFunc(dosPath[2:], isSeparator)
	for _, c := range parts {
		if c == "." || c == ".." {
			return "", nil, l10n.NewError(msgDotComponent, l10n.Data{"Path": strconv.Quote(p), "Component": strconv.Quote(c)})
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
