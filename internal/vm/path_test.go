package vm_test

import (
	"errors"
	"testing"

	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

func TestGuestPath(t *testing.T) {
	t.Parallel()
	tests := []struct{ in, want string }{
		{`E:\Project\Cago_dev`, "/mnt/e/Project/Cago_dev"},
		{`C:\Users\alice`, "/mnt/c/Users/alice"},
		{`D:\`, "/mnt/d"},
		{`d:\`, "/mnt/d"},
		{`C:\Program Files\My App`, "/mnt/c/Program Files/My App"},
		{`C:\Users\Zoë\文档`, "/mnt/c/Users/Zoë/文档"},
		{`E:/Project/Cago_dev`, "/mnt/e/Project/Cago_dev"},
		{`E:\Project/Cago_dev`, "/mnt/e/Project/Cago_dev"},
		{`D:/`, "/mnt/d"},
		{`E:\\Project\\\Cago_dev`, "/mnt/e/Project/Cago_dev"},
		{`E:\Project//Cago_dev/`, "/mnt/e/Project/Cago_dev"},
		{`E:\Project\Cago_dev\`, "/mnt/e/Project/Cago_dev"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			got, err := vm.GuestPath(tt.in)
			if err != nil {
				t.Fatalf("GuestPath(%q) error = %v", tt.in, err)
			}
			if got != tt.want {
				t.Errorf("GuestPath(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestGuestPathRejectsRelativePaths(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		"",
		"Project",
		`Project\Cago_dev`,
		`.\Project`,
		`\Project`,
		"/Project",
		"C:",
		"C:Project",
		`1:\Project`,
		`ä:\Project`,
		":",
	} {
		t.Run(in, func(t *testing.T) {
			t.Parallel()
			if got, err := vm.GuestPath(in); err == nil {
				t.Errorf("GuestPath(%q) = %q, want error", in, got)
			}
		})
	}
}

func TestGuestPathLocalDevicePrefixOnDrivePath(t *testing.T) {
	t.Parallel()
	tests := []struct{ in, want string }{
		{`\\?\C:\Users`, "/mnt/c/Users"},
		{`\\.\C:\Users`, "/mnt/c/Users"},
		{`\\?\E:\Project\Cago_dev\`, "/mnt/e/Project/Cago_dev"},
		{`\\?\D:\`, "/mnt/d"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			got, err := vm.GuestPath(tt.in)
			if err != nil {
				t.Fatalf("GuestPath(%q) error = %v", tt.in, err)
			}
			if got != tt.want {
				t.Errorf("GuestPath(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestGuestPathRejectsNetworkAndDevicePathsAsUnsupported(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		`\\server\share`,
		`\\server\share\dir`,
		`//server/share`,
		`\/server/share`,
		`\\?\UNC\server\share`,
		`\\.\UNC\server\share`,
		`\\.\PhysicalDrive0`,
		`\\?\Volume{26a21bda-a627-11d7-9931-806e6f6e6963}\`,
		`\\.\C:`,
		`\\?\`,
		`\\wsl.localhost\Debian\home`,
	} {
		t.Run(in, func(t *testing.T) {
			t.Parallel()
			if _, err := vm.GuestPath(in); !errors.Is(err, vm.ErrUnsupportedPath) {
				t.Errorf("GuestPath(%q) error = %v, want ErrUnsupportedPath", in, err)
			}
		})
	}
}

func TestGuestPathRejectsDotComponents(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		`C:\Users\.`,
		`C:\.\Users`,
		`C:\Users\..`,
		`C:\Users\alice\..\bob`,
		`C:\..`,
		`C:/Users/../Windows`,
	} {
		t.Run(in, func(t *testing.T) {
			t.Parallel()
			if got, err := vm.GuestPath(in); err == nil {
				t.Errorf("GuestPath(%q) = %q, want error", in, got)
			}
		})
	}
}

func TestGuestPathAcceptsNamesContainingDots(t *testing.T) {
	t.Parallel()
	got, err := vm.GuestPath(`C:\src\.config\node-v22.1.0\a..b`)
	if err != nil {
		t.Fatalf("GuestPath error = %v", err)
	}
	if want := "/mnt/c/src/.config/node-v22.1.0/a..b"; got != want {
		t.Errorf("GuestPath = %q, want %q", got, want)
	}
}

func TestGuestPathRelativePathIsNotUnsupportedPath(t *testing.T) {
	t.Parallel()
	_, err := vm.GuestPath("Project")
	if err == nil || errors.Is(err, vm.ErrUnsupportedPath) {
		t.Errorf("GuestPath(relative) error = %v, want a non-nil error other than ErrUnsupportedPath", err)
	}
}

func TestGuestPathErrorTexts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in, want    string
		unsupported bool
	}{
		{`\\server\share`, `unsupported host path: "\\\\server\\share" is a network or device path`, true},
		{"Project", `host path "Project" is not an absolute path starting with a drive letter`, false},
		{`C:\a\..\b`, `host path "C:\\a\\..\\b" contains a ".." component`, false},
	}
	for _, tt := range tests {
		_, err := vm.GuestPath(tt.in)
		if err == nil {
			t.Errorf("GuestPath(%q) error = nil, want %q", tt.in, tt.want)
			continue
		}
		if got := errors.Is(err, vm.ErrUnsupportedPath); got != tt.unsupported {
			t.Errorf("GuestPath(%q): errors.Is(ErrUnsupportedPath) = %v, want %v", tt.in, got, tt.unsupported)
		}
		if got := err.Error(); got != tt.want {
			t.Errorf("GuestPath(%q) error = %q, want %q", tt.in, got, tt.want)
		}
		if got := l10n.New().Error(err); got != tt.want {
			t.Errorf("Localizer.Error(GuestPath(%q)) = %q, want %q", tt.in, got, tt.want)
		}
	}
	if got, want := l10n.New().Error(vm.ErrUnsupportedPath), "unsupported host path"; got != want {
		t.Errorf("Localizer.Error(ErrUnsupportedPath) = %q, want %q", got, want)
	}
}
