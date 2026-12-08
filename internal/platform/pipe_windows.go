package platform

import (
	"context"
	"fmt"
	"net"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// ListenPipe creates the named pipe name and listens on it. The pipe must
// not exist yet.
//
// Only the user the current process runs as can connect: the pipe's DACL
// grants full access to that user alone, does not inherit anything, and
// denies network logons. Remote clients are rejected as well.
//
// The security descriptor has no mandatory label, so the pipe gets the
// default integrity level (medium). A listener in an elevated process
// therefore still accepts connections from non-elevated processes of the
// same user.
func ListenPipe(name string) (net.Listener, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("listen on pipe %s: get current user: %w", name, err)
	}
	// D:P protects the DACL; deny entries come before allow entries. NU is
	// the network logon SID, GA is GENERIC_ALL.
	sddl := "D:P(D;;GA;;;NU)(A;;GA;;;" + user.User.Sid.String() + ")"
	l, err := winio.ListenPipe(name, &winio.PipeConfig{SecurityDescriptor: sddl})
	if err != nil {
		return nil, fmt.Errorf("listen on pipe %s: %w", name, err)
	}
	return l, nil
}

// DialPipe connects to the named pipe name. While all instances of the
// pipe are busy it keeps trying until ctx is done.
//
// The connection is only returned if the process at the server end runs as
// the same user as the caller; otherwise the error wraps
// ErrUntrustedPipeServer.
func DialPipe(ctx context.Context, name string) (net.Conn, error) {
	conn, err := winio.DialPipeContext(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("dial pipe %s: %w", name, err)
	}
	if err := verifyPipeServer(conn); err != nil {
		conn.Close()
		return nil, fmt.Errorf("dial pipe %s: %w", name, err)
	}
	return conn, nil
}

// verifyPipeServer checks that the server end of the client connection conn
// is run by the current user.
func verifyPipeServer(conn net.Conn) error {
	f, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return fmt.Errorf("connection %T has no handle", conn)
	}
	var pid uint32
	if err := windows.GetNamedPipeServerProcessId(windows.Handle(f.Fd()), &pid); err != nil {
		return fmt.Errorf("get server process: %w", err)
	}
	server, err := processUser(pid)
	if err != nil {
		return fmt.Errorf("get user of server process %d: %w", pid, err)
	}
	self, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return fmt.Errorf("get current user: %w", err)
	}
	return checkPipeServerUser(server, self.User.Sid)
}

// processUser returns the user the process pid runs as.
func processUser(pid uint32) (*windows.SID, error) {
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(p)
	var token windows.Token
	if err := windows.OpenProcessToken(p, windows.TOKEN_QUERY, &token); err != nil {
		return nil, err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return nil, err
	}
	// Copy the SID so that it does not keep the token buffer alive.
	return user.User.Sid.Copy()
}

// checkPipeServerUser returns ErrUntrustedPipeServer unless server and self
// are the same user.
func checkPipeServerUser(server, self *windows.SID) error {
	if !server.Equals(self) {
		return fmt.Errorf("%w: %s", ErrUntrustedPipeServer, server)
	}
	return nil
}
