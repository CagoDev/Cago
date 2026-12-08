package platform

import (
	"fmt"
	"os"
	"sync"

	"golang.org/x/sys/windows"
)

// EnableVirtualTerminalOutput makes the console that f writes to interpret
// VT escape sequences (ENABLE_VIRTUAL_TERMINAL_PROCESSING) instead of
// printing them, and stops it from adding a carriage return to every line
// feed (DISABLE_NEWLINE_AUTO_RETURN), as a terminal in raw mode expects.
// Windows Terminal enables VT processing already; the classic console host
// does not.
//
// restore sets the console mode back to what it was before the call. Only
// the first call of restore has an effect. If f is not a console, for
// example a file or a pipe, nothing is changed and restore does nothing.
func EnableVirtualTerminalOutput(f *os.File) (restore func() error, err error) {
	h := windows.Handle(f.Fd())
	var original uint32
	if windows.GetConsoleMode(h, &original) != nil {
		// Not a console.
		return func() error { return nil }, nil
	}
	mode := original | windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING | windows.DISABLE_NEWLINE_AUTO_RETURN
	if err := windows.SetConsoleMode(h, mode); err != nil {
		return nil, fmt.Errorf("enable virtual terminal output: %w", err)
	}
	restore = sync.OnceValue(func() error {
		if err := windows.SetConsoleMode(h, original); err != nil {
			return fmt.Errorf("restore console mode: %w", err)
		}
		return nil
	})
	return restore, nil
}
