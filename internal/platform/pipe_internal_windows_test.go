package platform

// This internal test covers the rejection of a pipe server run by another
// user, which a fast test cannot set up for real.

import (
	"errors"
	"testing"

	"golang.org/x/sys/windows"
)

func TestCheckPipeServerUser(t *testing.T) {
	t.Parallel()

	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	self := user.User.Sid
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		t.Fatal(err)
	}
	selfCopy, err := self.Copy()
	if err != nil {
		t.Fatal(err)
	}

	if err := checkPipeServerUser(selfCopy, self); err != nil {
		t.Errorf("server run by the current user: %v, want nil", err)
	}
	if err := checkPipeServerUser(system, self); !errors.Is(err, ErrUntrustedPipeServer) {
		t.Errorf("server run by SYSTEM: %v, want ErrUntrustedPipeServer", err)
	}
}
