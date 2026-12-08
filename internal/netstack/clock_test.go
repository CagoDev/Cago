package netstack

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestStackUsesSuppliedMonotonicClock(t *testing.T) {
	t.Parallel()
	var now atomic.Int64
	now.Store(5_000_000_000)
	n, err := New(Options{MonotonicNanos: now.Load})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer n.Close()

	clock := n.stack.Clock()
	start := clock.NowMonotonic()
	const elapsed = 2*time.Second + 7*time.Nanosecond
	now.Add(int64(elapsed))
	if got := clock.NowMonotonic().Sub(start); got != elapsed {
		t.Errorf("stack clock advanced %v, want %v", got, elapsed)
	}
}
