package vm_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

func TestParseNameAcceptsValidNames(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"work", "a", "dev-2", "x86"} {
		t.Run(s, func(t *testing.T) {
			t.Parallel()
			n, err := vm.ParseName(s)
			if err != nil {
				t.Fatalf("ParseName(%q) error = %v, want nil", s, err)
			}
			if got := n.String(); got != s {
				t.Errorf("ParseName(%q).String() = %q, want %q", s, got, s)
			}
		})
	}
}

func TestParseNameRejectsInvalidSyntax(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, in string
	}{
		{"empty", ""},
		{"uppercase", "Work"},
		{"starts with digit", "1work"},
		{"starts with hyphen", "-work"},
		{"underscore", "my_vm"},
		{"dot", "my.vm"},
		{"space", "my vm"},
		{"slash", "a/b"},
		{"backslash", `a\b`},
		{"non-ASCII letter", "café"},
		{"fullwidth letter", "ｗork"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := vm.ParseName(tt.in)
			if !errors.Is(err, vm.ErrInvalidName) {
				t.Errorf("ParseName(%q) error = %v, want ErrInvalidName", tt.in, err)
			}
		})
	}
}

func TestParseNameLengthLimit(t *testing.T) {
	t.Parallel()
	max := "a" + strings.Repeat("b", 31) // 32 characters
	if _, err := vm.ParseName(max); err != nil {
		t.Errorf("ParseName(32 chars) error = %v, want nil", err)
	}
	tooLong := max + "c" // 33 characters
	if _, err := vm.ParseName(tooLong); !errors.Is(err, vm.ErrInvalidName) {
		t.Errorf("ParseName(33 chars) error = %v, want ErrInvalidName", err)
	}
}

func TestParseNameRejectsWindowsReservedNames(t *testing.T) {
	t.Parallel()
	for _, s := range []string{
		"con", "prn", "aux", "nul",
		"com1", "com5", "com9",
		"lpt1", "lpt5", "lpt9",
	} {
		t.Run(s, func(t *testing.T) {
			t.Parallel()
			if _, err := vm.ParseName(s); !errors.Is(err, vm.ErrInvalidName) {
				t.Errorf("ParseName(%q) error = %v, want ErrInvalidName", s, err)
			}
		})
	}
}

func TestParseNameAcceptsNamesResemblingReservedNames(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"con1", "cons", "nul-vm", "com10", "lpt", "auxiliary", "com", "com0", "lpt0"} {
		t.Run(s, func(t *testing.T) {
			t.Parallel()
			if _, err := vm.ParseName(s); err != nil {
				t.Errorf("ParseName(%q) error = %v, want nil", s, err)
			}
		})
	}
}

func TestParseNameAllowsTrailingAndRepeatedHyphens(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"work-", "a--b", "a-"} {
		if _, err := vm.ParseName(s); err != nil {
			t.Errorf("ParseName(%q) error = %v, want nil", s, err)
		}
	}
}

func TestNameJSONRoundTrip(t *testing.T) {
	t.Parallel()
	n, err := vm.ParseName("work")
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(n)
	if err != nil {
		t.Fatalf("Marshal error = %v", err)
	}
	if string(b) != `"work"` {
		t.Errorf("Marshal = %s, want %q", b, `"work"`)
	}
	var got vm.Name
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("Unmarshal error = %v", err)
	}
	if got != n {
		t.Errorf("Unmarshal = %v, want %v", got, n)
	}
}

func TestNameUnmarshalRejectsInvalidName(t *testing.T) {
	t.Parallel()
	var n vm.Name
	if err := json.Unmarshal([]byte(`"CON"`), &n); !errors.Is(err, vm.ErrInvalidName) {
		t.Errorf("Unmarshal(CON) error = %v, want ErrInvalidName", err)
	}
}

func TestZeroName(t *testing.T) {
	t.Parallel()
	var zero vm.Name
	if !zero.IsZero() {
		t.Error("zero Name: IsZero() = false, want true")
	}
	if b, err := zero.MarshalText(); err == nil {
		t.Errorf("zero Name: MarshalText() = %q, want error", b)
	}
	n, err := vm.ParseName("work")
	if err != nil {
		t.Fatal(err)
	}
	if n.IsZero() {
		t.Error("ParseName(work): IsZero() = true, want false")
	}
}

func TestParseNameErrorTexts(t *testing.T) {
	t.Parallel()
	tooLong := "a" + strings.Repeat("b", 32)
	tests := []struct{ in, want string }{
		{"", "invalid virtual machine name: name is empty"},
		{tooLong, `invalid virtual machine name "` + tooLong + `": longer than 32 characters`},
		{"Work", `invalid virtual machine name "Work": must start with a lowercase letter`},
		{"my_vm", `invalid virtual machine name "my_vm": only lowercase letters, digits and '-' are allowed`},
		{"con", `invalid virtual machine name "con": reserved device name on Windows`},
	}
	for _, tt := range tests {
		_, err := vm.ParseName(tt.in)
		if !errors.Is(err, vm.ErrInvalidName) {
			t.Errorf("ParseName(%q) error = %v, want ErrInvalidName", tt.in, err)
		}
		if err == nil {
			continue
		}
		if got := err.Error(); got != tt.want {
			t.Errorf("ParseName(%q) error = %q, want %q", tt.in, got, tt.want)
		}
		if got := l10n.New().Error(err); got != tt.want {
			t.Errorf("Localizer.Error(ParseName(%q)) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestZeroNameMarshalErrorText(t *testing.T) {
	t.Parallel()
	_, err := vm.Name{}.MarshalText()
	if !errors.Is(err, vm.ErrInvalidName) {
		t.Fatalf("MarshalText error = %v, want ErrInvalidName", err)
	}
	if got, want := l10n.New().Error(err), "invalid virtual machine name: name is empty"; got != want {
		t.Errorf("Localizer.Error(MarshalText) = %q, want %q", got, want)
	}
	if got, want := l10n.New().Error(vm.ErrInvalidName), "invalid virtual machine name"; got != want {
		t.Errorf("Localizer.Error(ErrInvalidName) = %q, want %q", got, want)
	}
}
