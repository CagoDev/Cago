package platform

import "errors"

// ErrUntrustedPipeServer is returned by DialPipe when the server end of the
// pipe is run by a user other than the caller, which means another user
// created the pipe first to impersonate the agent.
var ErrUntrustedPipeServer = errors.New("pipe server is run by another user")
