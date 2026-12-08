package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/CagoDev/cago/internal/vm"
)

// ErrNotRunning is returned (wrapped) when an operation needs a running
// virtual machine and the virtual machine is not running. A Backend returns
// it to report that condition; a Client returns an error matching it with
// errors.Is.
var ErrNotRunning = errors.New("virtual machine is not running")

// Error codes on the wire.
const (
	codeNotRunning      = "not-running"
	codeUnsupportedPath = "unsupported-path"
	codeBadRequest      = "bad-request"
	codeInternal        = "internal"
)

// errorBody is the JSON body of every response that reports an error.
type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// writeError reports err to the client with a code that the client maps
// back to the matching sentinel error.
func writeError(w http.ResponseWriter, err error) {
	code, status := codeInternal, http.StatusInternalServerError
	switch {
	case errors.Is(err, ErrNotRunning):
		code, status = codeNotRunning, http.StatusConflict
	case errors.Is(err, vm.ErrUnsupportedPath):
		code, status = codeUnsupportedPath, http.StatusUnprocessableEntity
	}
	writeJSON(w, status, errorBody{Code: code, Message: err.Error()})
}

// writeBadRequest reports a malformed request.
func writeBadRequest(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusBadRequest, errorBody{Code: codeBadRequest, Message: msg})
}

// remoteError is an error reported by the agent.
type remoteError struct {
	code    string
	message string
}

func (e *remoteError) Error() string { return "agent: " + e.message }

// Unwrap returns the sentinel error that corresponds to the code, if any.
func (e *remoteError) Unwrap() error {
	switch e.code {
	case codeNotRunning:
		return ErrNotRunning
	case codeUnsupportedPath:
		return vm.ErrUnsupportedPath
	}
	return nil
}

// readError converts a response that reports an error into an error.
func readError(resp *http.Response) error {
	var body errorBody
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err == nil {
		err = json.Unmarshal(data, &body)
	}
	if err != nil || body.Code == "" {
		return fmt.Errorf("agent responded %s", resp.Status)
	}
	return &remoteError{code: body.Code, message: body.Message}
}
