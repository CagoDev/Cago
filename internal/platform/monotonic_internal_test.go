package platform

import "testing"

func TestTicksToNanos(t *testing.T) {
	t.Parallel()

	// Expected values are worked out by hand as whole seconds plus the
	// remainder scaled to nanoseconds.
	tests := []struct {
		name        string
		ticks, freq int64
		want        int64
	}{
		{"zero", 0, 10_000_000, 0},
		{"one tick at 10 MHz", 1, 10_000_000, 100},
		{"fraction truncated", 10, 3, 3_333_333_333},
		// ticks*1e9 would overflow int64 here (1e24).
		{"large counter at 10 MHz", 1_000_000_000_000_003, 10_000_000, 100_000_000_000_000_300},
		// One year at 24 MHz plus 12 ticks: 31,536,000 s + 500 ns.
		{"one year at 24 MHz", 24_000_000*31_536_000 + 12, 24_000_000, 31_536_000_000_000_500},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := ticksToNanos(tt.ticks, tt.freq); got != tt.want {
				t.Errorf("ticksToNanos(%d, %d) = %d, want %d", tt.ticks, tt.freq, got, tt.want)
			}
		})
	}
}
