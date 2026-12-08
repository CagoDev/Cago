package platform_test

import (
	"testing"
	"time"

	"github.com/CagoDev/cago/internal/platform"
)

func TestMonotonicNanosNeverDecreases(t *testing.T) {
	t.Parallel()

	prev := platform.MonotonicNanos()
	for range 100_000 {
		now := platform.MonotonicNanos()
		if now < prev {
			t.Fatalf("MonotonicNanos went back from %d to %d", prev, now)
		}
		prev = now
	}
}

func TestMonotonicNanosResolution(t *testing.T) {
	t.Parallel()

	// Wait for the clock to tick once, then measure the size of the next
	// tick. A coarse clock (15.6 ms on Windows) would need far more calls.
	const maxCalls = 10_000_000
	nextTick := func(from int64) int64 {
		for range maxCalls {
			if now := platform.MonotonicNanos(); now != from {
				return now
			}
		}
		t.Fatalf("MonotonicNanos did not change within %d calls", maxCalls)
		return 0
	}
	start := nextTick(platform.MonotonicNanos())
	next := nextTick(start)
	if step := time.Duration(next - start); step >= time.Millisecond {
		t.Errorf("clock step = %v, want < 1ms", step)
	}
}
