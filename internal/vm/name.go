package vm

import (
	"strconv"

	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/l10n"
)

// ErrInvalidName is matched (errors.Is) by the errors of ParseName for any
// name that does not satisfy the naming rules.
var ErrInvalidName = l10n.NewError(msgInvalidName, nil)

var (
	msgInvalidName = &i18n.Message{ID: "vm.invalidName", Other: "invalid virtual machine name"}
	msgNameEmpty   = &i18n.Message{ID: "vm.nameEmpty", Other: "invalid virtual machine name: name is empty"}
	msgNameTooLong = &i18n.Message{
		ID:          "vm.nameTooLong",
		Description: "Name is the rejected name in double quotes; Max is a number.",
		Other:       "invalid virtual machine name {{.Name}}: longer than {{.Max}} characters",
	}
	msgNameFirstChar = &i18n.Message{
		ID:          "vm.nameFirstChar",
		Description: "Name is the rejected name in double quotes.",
		Other:       "invalid virtual machine name {{.Name}}: must start with a lowercase letter",
	}
	msgNameChars = &i18n.Message{
		ID:          "vm.nameChars",
		Description: "Name is the rejected name in double quotes. The letters are the ASCII letters a to z.",
		Other:       "invalid virtual machine name {{.Name}}: only lowercase letters, digits and '-' are allowed",
	}
	msgNameReserved = &i18n.Message{
		ID:          "vm.nameReserved",
		Description: "Name is the rejected name in double quotes, such as \"con\" or \"lpt1\".",
		Other:       "invalid virtual machine name {{.Name}}: reserved device name on Windows",
	}
)

// invalidName returns an error matching ErrInvalidName with the message m
// about the name s.
func invalidName(m *i18n.Message, s string) error {
	return l10n.Mark(ErrInvalidName, m, l10n.Data{"Name": strconv.Quote(s), "Max": strconv.Itoa(maxNameLen)})
}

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
// Errors match ErrInvalidName.
func ParseName(s string) (Name, error) {
	if s == "" {
		return Name{}, invalidName(msgNameEmpty, s)
	}
	if len(s) > maxNameLen {
		return Name{}, invalidName(msgNameTooLong, s)
	}
	if c := s[0]; c < 'a' || c > 'z' {
		return Name{}, invalidName(msgNameFirstChar, s)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return Name{}, invalidName(msgNameChars, s)
		}
	}
	if isReservedDeviceName(s) {
		return Name{}, invalidName(msgNameReserved, s)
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
		return nil, invalidName(msgNameEmpty, "")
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
