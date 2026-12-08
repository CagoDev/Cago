package vm

import (
	"errors"
	"fmt"
)

// ErrInvalidName is returned (wrapped) by ParseName for any name that does not
// satisfy the naming rules.
var ErrInvalidName = errors.New("invalid virtual machine name")

// maxNameLen is the maximum length of a virtual machine name in bytes.
const maxNameLen = 32

// Name is a validated virtual machine name. The zero value is not a valid
// name; obtain one with ParseName.
type Name struct {
	s string
}

// ParseName validates s as a virtual machine name.
//
// A name is 1 to 32 characters long, consists only of lowercase ASCII letters,
// digits and '-', and starts with a lowercase letter
// (^[a-z][a-z0-9-]{0,31}$). Trailing and repeated hyphens ("work-", "a--b")
// are allowed: they are valid directory names on every supported file system.
// Because the name is used as a directory name, the Windows reserved device
// names con, prn, aux, nul, com1-com9 and lpt1-lpt9 are rejected as well.
//
// Errors wrap ErrInvalidName.
func ParseName(s string) (Name, error) {
	if s == "" {
		return Name{}, fmt.Errorf("%w: name is empty", ErrInvalidName)
	}
	if len(s) > maxNameLen {
		return Name{}, fmt.Errorf("%w %q: longer than %d characters", ErrInvalidName, s, maxNameLen)
	}
	if c := s[0]; c < 'a' || c > 'z' {
		return Name{}, fmt.Errorf("%w %q: must start with a lowercase letter", ErrInvalidName, s)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return Name{}, fmt.Errorf("%w %q: only lowercase letters, digits and '-' are allowed", ErrInvalidName, s)
		}
	}
	if isReservedDeviceName(s) {
		return Name{}, fmt.Errorf("%w %q: reserved device name on Windows", ErrInvalidName, s)
	}
	return Name{s: s}, nil
}

// isReservedDeviceName reports whether s (already known to be lowercase ASCII)
// is a Windows reserved device name: con, prn, aux, nul, com1-com9, lpt1-lpt9.
func isReservedDeviceName(s string) bool {
	switch s {
	case "con", "prn", "aux", "nul":
		return true
	}
	if len(s) == 4 && (s[:3] == "com" || s[:3] == "lpt") && s[3] >= '1' && s[3] <= '9' {
		return true
	}
	return false
}

// String returns the name as written.
func (n Name) String() string {
	return n.s
}

// IsZero reports whether n is the zero Name, which is not a valid name.
func (n Name) IsZero() bool {
	return n.s == ""
}

// MarshalText implements encoding.TextMarshaler. It returns an error for the
// zero Name.
func (n Name) MarshalText() ([]byte, error) {
	if n.IsZero() {
		return nil, fmt.Errorf("%w: name is empty", ErrInvalidName)
	}
	return []byte(n.s), nil
}

// UnmarshalText implements encoding.TextUnmarshaler. It applies the same
// validation as ParseName.
func (n *Name) UnmarshalText(text []byte) error {
	parsed, err := ParseName(string(text))
	if err != nil {
		return err
	}
	*n = parsed
	return nil
}
