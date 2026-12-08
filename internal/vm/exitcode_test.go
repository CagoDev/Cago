package vm_test

import (
	"testing"

	"github.com/CagoDev/cago/internal/vm"
)

func TestExitCodeFromStatus(t *testing.T) {
	t.Parallel()
	for _, status := range []uint32{0, 1, 2, 124, 125, 126, 127, 130, 255} {
		if got := vm.ExitCodeFromStatus(status); got != int(status) {
			t.Errorf("ExitCodeFromStatus(%d) = %d, want %d", status, got, status)
		}
	}
}

func TestExitCodeFromSignal(t *testing.T) {
	t.Parallel()
	// Linux signal numbers from signal(7) for x86-64.
	tests := []struct {
		signal string
		want   int
	}{
		{"HUP", 128 + 1},
		{"INT", 128 + 2},
		{"QUIT", 128 + 3},
		{"ILL", 128 + 4},
		{"TRAP", 128 + 5},
		{"ABRT", 128 + 6},
		{"BUS", 128 + 7},
		{"FPE", 128 + 8},
		{"KILL", 128 + 9},
		{"USR1", 128 + 10},
		{"SEGV", 128 + 11},
		{"USR2", 128 + 12},
		{"PIPE", 128 + 13},
		{"ALRM", 128 + 14},
		{"TERM", 128 + 15},
		{"STKFLT", 128 + 16},
		{"CHLD", 128 + 17},
		{"CONT", 128 + 18},
		{"STOP", 128 + 19},
		{"TSTP", 128 + 20},
		{"TTIN", 128 + 21},
		{"TTOU", 128 + 22},
		{"URG", 128 + 23},
		{"XCPU", 128 + 24},
		{"XFSZ", 128 + 25},
		{"VTALRM", 128 + 26},
		{"PROF", 128 + 27},
		{"WINCH", 128 + 28},
		{"IO", 128 + 29},
		{"PWR", 128 + 30},
		{"SYS", 128 + 31},
	}
	for _, tt := range tests {
		t.Run(tt.signal, func(t *testing.T) {
			t.Parallel()
			if got := vm.ExitCodeFromSignal(tt.signal); got != tt.want {
				t.Errorf("ExitCodeFromSignal(%q) = %d, want %d", tt.signal, got, tt.want)
			}
		})
	}
}

func TestExitCodeFromUnknownSignal(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"", "FOO", "kill", "SIGKILL", "RTMIN@openssh.com"} {
		if got := vm.ExitCodeFromSignal(name); got != 128 {
			t.Errorf("ExitCodeFromSignal(%q) = %d, want 128", name, got)
		}
	}
}

func TestExitCodeFromStatusOutOfRange(t *testing.T) {
	t.Parallel()
	// A status that no Linux process can report is Cago's own error (125).
	for _, status := range []uint32{256, 1 << 31, 1<<32 - 1} {
		if got := vm.ExitCodeFromStatus(status); got != 125 {
			t.Errorf("ExitCodeFromStatus(%d) = %d, want 125", status, got)
		}
	}
}
