package agent_test

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/CagoDev/cago/internal/guestssh"
)

func TestDialSSHReachesTheGuest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.boot()

		status, err := h.guestShell().Exec(context.Background(), "exit 3", guestssh.Options{})
		if err != nil {
			t.Fatalf("Exec: %v", err)
		}
		if status.Code != 3 {
			t.Errorf("exit status = %d, want 3", status.Code)
		}
	})
}
