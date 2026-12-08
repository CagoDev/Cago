package tui

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestJobKeepsLatestProgress(t *testing.T) {
	t.Parallel()
	j := newJob()
	// Reporting never blocks, even with nobody reading.
	for i := range 100 {
		j.report(i)
	}
	if got := j.wait()(); got != 99 {
		t.Errorf("wait = %v, want the latest progress 99", got)
	}
}

func TestJobFinishNeverBlocks(t *testing.T) {
	t.Parallel()
	j := newJob()
	j.report("progress")
	j.finish("done") // nobody reads, e.g. after the program has quit
	// The end is delivered even if progress was pending.
	for range 2 {
		if got := j.wait()(); got == "done" {
			return
		}
	}
	t.Error("the end of the job is not delivered")
}

func TestInflightWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var ops inflight
		ops.wait(time.Second) // nothing runs: returns at once

		ops.begin()
		go func() {
			<-time.After(time.Second)
			ops.end()
		}()
		start := time.Now()
		ops.wait(5 * time.Second)
		if d := time.Since(start); d != time.Second {
			t.Errorf("wait returned after %v, want 1s, when the operation ended", d)
		}

		ops.begin() // never ends
		start = time.Now()
		ops.wait(5 * time.Second)
		if d := time.Since(start); d != 5*time.Second {
			t.Errorf("wait returned after %v, want the limit 5s", d)
		}
	})
}
