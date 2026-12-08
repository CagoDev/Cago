package platform_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/CagoDev/cago/internal/platform"
	"golang.org/x/sys/windows"
)

func TestEnableVirtualTerminalOutputIgnoresNonConsoles(t *testing.T) {
	t.Parallel()

	file, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()

	for name, f := range map[string]*os.File{"file": file, "pipe": w} {
		restore, err := platform.EnableVirtualTerminalOutput(f)
		if err != nil {
			t.Errorf("%s: EnableVirtualTerminalOutput: %v", name, err)
			continue
		}
		for i := range 2 {
			if err := restore(); err != nil {
				t.Errorf("%s: restore #%d: %v", name, i+1, err)
			}
		}
	}
}

func TestEnableVirtualTerminalOutputOnConsole(t *testing.T) {
	t.Parallel()

	// A process started with CREATE_NO_WINDOW gets a console of its own
	// without a visible window; the helper checks the mode round trip there.
	cmd := exec.Command(os.Args[0], helperArg, "vt")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper: %v\n%s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "ok" {
		t.Errorf("helper reported %q, want %q", got, "ok")
	}
}

// checkVirtualTerminalOutput runs in a helper process with a console. It
// returns nil if EnableVirtualTerminalOutput sets the flags on the console
// and restore puts the original mode back, also when called twice.
func checkVirtualTerminalOutput() error {
	con, err := os.OpenFile("CONOUT$", os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer con.Close()
	h := windows.Handle(con.Fd())

	// Start from a mode without the flags so that setting them is visible.
	var original uint32
	if err := windows.GetConsoleMode(h, &original); err != nil {
		return fmt.Errorf("GetConsoleMode: %w", err)
	}
	const flags = windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING | windows.DISABLE_NEWLINE_AUTO_RETURN
	original &^= flags
	if err := windows.SetConsoleMode(h, original); err != nil {
		return fmt.Errorf("SetConsoleMode: %w", err)
	}

	restore, err := platform.EnableVirtualTerminalOutput(con)
	if err != nil {
		return fmt.Errorf("EnableVirtualTerminalOutput: %w", err)
	}
	var mode uint32
	if err := windows.GetConsoleMode(h, &mode); err != nil {
		return fmt.Errorf("GetConsoleMode: %w", err)
	}
	if mode != original|flags {
		return fmt.Errorf("mode after enable = %#x, want %#x", mode, original|flags)
	}

	// Another program may change the mode in between; the second restore
	// must not undo that.
	if err := restore(); err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	if err := windows.GetConsoleMode(h, &mode); err != nil {
		return fmt.Errorf("GetConsoleMode: %w", err)
	}
	if mode != original {
		return fmt.Errorf("mode after restore = %#x, want %#x", mode, original)
	}
	changed := original | windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING
	if err := windows.SetConsoleMode(h, changed); err != nil {
		return fmt.Errorf("SetConsoleMode: %w", err)
	}
	if err := restore(); err != nil {
		return fmt.Errorf("second restore: %w", err)
	}
	if err := windows.GetConsoleMode(h, &mode); err != nil {
		return fmt.Errorf("GetConsoleMode: %w", err)
	}
	if mode != changed {
		return fmt.Errorf("second restore changed the mode to %#x, want it left at %#x", mode, changed)
	}
	return nil
}
