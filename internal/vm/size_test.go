package vm_test

import (
	"encoding/json"
	"testing"

	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

func TestParseSizeBinaryUnits(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   string
		want vm.Size
	}{
		{"4GiB", 4 * 1024 * 1024 * 1024},
		{"512MiB", 512 * 1024 * 1024},
		{"20GiB", 20 * 1024 * 1024 * 1024},
		{"1TiB", 1024 * 1024 * 1024 * 1024},
		{"3KiB", 3 * 1024},
		{"1536MiB", 1536 * 1024 * 1024},
		{"100B", 100},
		{"0B", 0},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			got, err := vm.ParseSize(tt.in)
			if err != nil {
				t.Fatalf("ParseSize(%q) error = %v", tt.in, err)
			}
			if got != tt.want {
				t.Errorf("ParseSize(%q) = %d, want %d", tt.in, uint64(got), uint64(tt.want))
			}
		})
	}
}

func TestParseSizeRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, in string }{
		{"empty", ""},
		{"bare number", "4096"},
		{"unit only", "GiB"},
		{"decimal unit GB", "4GB"},
		{"decimal unit MB", "512MB"},
		{"short unit", "4G"},
		{"lowercase unit", "4gib"},
		{"fraction", "1.5GiB"},
		{"negative", "-1GiB"},
		{"plus sign", "+1GiB"},
		{"space before unit", "4 GiB"},
		{"leading space", " 4GiB"},
		{"underscore digits", "1_024MiB"},
		{"overflow in multiplication", "16777216TiB"}, // 2^24 TiB = 2^64 bytes
		{"overflow in number", "18446744073709551616B"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got, err := vm.ParseSize(tt.in); err == nil {
				t.Errorf("ParseSize(%q) = %d, want error", tt.in, uint64(got))
			}
		})
	}
}

func TestSizeString(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   vm.Size
		want string
	}{
		{4 * vm.GiB, "4GiB"},
		{512 * vm.MiB, "512MiB"},
		{20 * vm.GiB, "20GiB"},
		{1536 * vm.MiB, "1536MiB"},
		{2 * vm.TiB, "2TiB"},
		{1024 * vm.TiB, "1024TiB"},
		{vm.KiB, "1KiB"},
		{1025, "1025B"},
		{0, "0B"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			t.Parallel()
			if got := tt.in.String(); got != tt.want {
				t.Errorf("Size(%d).String() = %q, want %q", uint64(tt.in), got, tt.want)
			}
		})
	}
}

func TestSizeJSONRoundTrip(t *testing.T) {
	t.Parallel()
	type doc struct {
		Memory vm.Size `json:"memory"`
	}
	b, err := json.Marshal(doc{Memory: 4 * vm.GiB})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"memory":"4GiB"}`; string(b) != want {
		t.Errorf("Marshal = %s, want %s", b, want)
	}
	var got doc
	if err := json.Unmarshal([]byte(`{"memory":"512MiB"}`), &got); err != nil {
		t.Fatalf("Unmarshal error = %v", err)
	}
	if got.Memory != 512*vm.MiB {
		t.Errorf("Unmarshal memory = %v, want 512MiB", got.Memory)
	}
	if err := json.Unmarshal([]byte(`{"memory":"4GB"}`), &got); err == nil {
		t.Error("Unmarshal(4GB) error = nil, want error")
	}
}

func TestParseSizeLargestAcceptedValues(t *testing.T) {
	t.Parallel()
	// The largest value of each unit that fits in 64 bits is accepted; one
	// more is rejected. 2^64-1 bytes = (2^24-1) TiB + remainder, and so on.
	tests := []struct {
		max  string
		want vm.Size
		next string
	}{
		{"18446744073709551615B", 1<<64 - 1, "18446744073709551616B"},
		{"18014398509481983KiB", (1<<54 - 1) * vm.KiB, "18014398509481984KiB"},
		{"17592186044415MiB", (1<<44 - 1) * vm.MiB, "17592186044416MiB"},
		{"17179869183GiB", (1<<34 - 1) * vm.GiB, "17179869184GiB"},
		{"16777215TiB", (1<<24 - 1) * vm.TiB, "16777216TiB"},
	}
	for _, tt := range tests {
		t.Run(tt.max, func(t *testing.T) {
			t.Parallel()
			got, err := vm.ParseSize(tt.max)
			if err != nil || got != tt.want {
				t.Errorf("ParseSize(%q) = (%d, %v), want (%d, nil)", tt.max, uint64(got), err, uint64(tt.want))
			}
			if got, err := vm.ParseSize(tt.next); err == nil {
				t.Errorf("ParseSize(%q) = %d, want error", tt.next, uint64(got))
			}
		})
	}
}

func TestSizeStringParseRoundTrip(t *testing.T) {
	t.Parallel()
	for _, s := range []vm.Size{
		0, 1, 1023, vm.KiB, vm.KiB + 1, 512 * vm.MiB, 1536 * vm.MiB, 4 * vm.GiB,
		vm.GiB - 1, 20 * vm.GiB, vm.TiB, 1024 * vm.TiB, 1<<64 - 1, (1<<24 - 1) * vm.TiB,
	} {
		got, err := vm.ParseSize(s.String())
		if err != nil || got != s {
			t.Errorf("ParseSize(%q) = (%d, %v), want (%d, nil)", s.String(), uint64(got), err, uint64(s))
		}
	}
}

func TestParseSizeErrorTexts(t *testing.T) {
	t.Parallel()
	tests := []struct{ in, want string }{
		{"20", `invalid size "20": want an integer followed by B, KiB, MiB, GiB or TiB`},
		{"4GB", `invalid size "4GB": want an integer followed by B, KiB, MiB, GiB or TiB`},
		{"16777216TiB", `invalid size "16777216TiB": too large`},
	}
	for _, tt := range tests {
		_, err := vm.ParseSize(tt.in)
		if err == nil {
			t.Errorf("ParseSize(%q) error = nil, want %q", tt.in, tt.want)
			continue
		}
		if got := err.Error(); got != tt.want {
			t.Errorf("ParseSize(%q) error = %q, want %q", tt.in, got, tt.want)
		}
		if got := l10n.New().Error(err); got != tt.want {
			t.Errorf("Localizer.Error(ParseSize(%q)) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
