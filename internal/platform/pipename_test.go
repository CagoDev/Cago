package platform_test

import (
	"testing"

	"github.com/CagoDev/cago/internal/platform"
)

func TestPipeName(t *testing.T) {
	t.Parallel()

	// Expected hashes are the first 12 hex digits of SHA-256 over the
	// normalized path (lower case, forward slashes, cleaned), computed
	// independently with: printf '<normalized>' | sha256sum
	tests := []struct {
		name string
		home string
		vm   string
		want string
	}{
		{"plain path", `C:\Users\A\.cago`, "work", `\\.\pipe\cago-0aaf2a6eaeac-work`},
		{"other path and name", `D:\Data\Cago Home`, "dev-1", `\\.\pipe\cago-81f9cd09e459-dev-1`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := platform.PipeName(tt.home, tt.vm); got != tt.want {
				t.Errorf("PipeName(%q, %q) = %q, want %q", tt.home, tt.vm, got, tt.want)
			}
		})
	}
}

func TestPipeNameIgnoresCaseAndSeparatorSpelling(t *testing.T) {
	t.Parallel()

	want := platform.PipeName(`C:\Users\A\.cago`, "work")
	for _, home := range []string{
		`c:\users\a\.cago\`,
		`C:/Users/A/.cago`,
		`C:\Users\A\.\b\..\.cago`,
	} {
		if got := platform.PipeName(home, "work"); got != want {
			t.Errorf("PipeName(%q) = %q, want %q", home, got, want)
		}
	}
}

func TestPipeNameDiffersPerDataDirectory(t *testing.T) {
	t.Parallel()

	a := platform.PipeName(`C:\Users\A\.cago`, "work")
	b := platform.PipeName(`C:\Users\A\.cago-test`, "work")
	if a == b {
		t.Errorf("different data directories share pipe name %q", a)
	}
}
