package vm

import (
	"errors"
	"math"
	"strconv"
	"strings"

	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/l10n"
)

var (
	msgSizeTooLarge = &i18n.Message{
		ID:          "vm.sizeTooLarge",
		Description: "Size is the rejected text in double quotes, such as \"99999TiB\".",
		Other:       "invalid size {{.Size}}: too large",
	}
	msgSizeSyntax = &i18n.Message{
		ID:          "vm.sizeSyntax",
		Description: "Size is the rejected text in double quotes, such as \"4GB\". B, KiB, MiB, GiB and TiB are unit symbols that must be typed as shown.",
		Other:       "invalid size {{.Size}}: want an integer followed by B, KiB, MiB, GiB or TiB",
	}
)

// Size is an amount of memory or disk space in bytes.
type Size uint64

// Binary size units.
const (
	Byte Size = 1
	KiB       = 1024 * Byte
	MiB       = 1024 * KiB
	GiB       = 1024 * MiB
	TiB       = 1024 * GiB
)

// sizeUnit is a unit suffix accepted by ParseSize.
type sizeUnit struct {
	suffix string
	size   Size
}

// sizeUnits returns the accepted unit suffixes from largest to smallest.
func sizeUnits() [5]sizeUnit {
	return [...]sizeUnit{
		{"TiB", TiB},
		{"GiB", GiB},
		{"MiB", MiB},
		{"KiB", KiB},
		{"B", Byte},
	}
}

// ParseSize parses a size written as a non-negative decimal integer directly
// followed by one of the binary units B, KiB, MiB, GiB or TiB, for example
// "4GiB" or "512MiB". The unit is required and case-sensitive. Decimal units
// such as "GB" and abbreviations such as "G" are rejected rather than guessed,
// because they are ambiguous between powers of 1000 and 1024.
func ParseSize(s string) (Size, error) {
	for _, u := range sizeUnits() {
		num, ok := strings.CutSuffix(s, u.suffix)
		if !ok {
			continue
		}
		n, err := strconv.ParseUint(num, 10, 64)
		if errors.Is(err, strconv.ErrRange) || err == nil && n > math.MaxUint64/uint64(u.size) {
			return 0, l10n.NewError(msgSizeTooLarge, l10n.Data{"Size": strconv.Quote(s)})
		}
		if err != nil {
			break
		}
		return Size(n) * u.size, nil
	}
	return 0, l10n.NewError(msgSizeSyntax, l10n.Data{"Size": strconv.Quote(s)})
}

// String formats s with the largest binary unit that represents it exactly,
// for example "4GiB", "1536MiB" or "1025B". The result is accepted by
// ParseSize.
func (s Size) String() string {
	for _, u := range sizeUnits() {
		if s != 0 && s%u.size == 0 {
			return strconv.FormatUint(uint64(s/u.size), 10) + u.suffix
		}
	}
	return "0B"
}

// MarshalText implements encoding.TextMarshaler using the String format.
func (s Size) MarshalText() ([]byte, error) {
	return []byte(s.String()), nil
}

// UnmarshalText implements encoding.TextUnmarshaler using ParseSize.
func (s *Size) UnmarshalText(text []byte) error {
	parsed, err := ParseSize(string(text))
	if err != nil {
		return err
	}
	*s = parsed
	return nil
}
