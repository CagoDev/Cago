package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

// ErrNotRunning is returned (wrapped) when an operation needs a running
// virtual machine and the virtual machine is not running. A Backend returns
// it to report that condition; a Client returns an error matching it with
// errors.Is.
var ErrNotRunning = l10n.NewError(msgNotRunning, nil)

var msgNotRunning = &i18n.Message{
	ID:          "api.notRunning",
	Description: "Error: an operation needs a running virtual machine, and the virtual machine is not running.",
	Other:       "virtual machine is not running",
}

// Error codes on the wire.
const (
	codeNotRunning      = "not-running"
	codeUnsupportedPath = "unsupported-path"
	codeBadRequest      = "bad-request"
	codeInternal        = "internal"
)

// errorBody is the JSON body of every response that reports an error:
// Message is the English text of the error and Failure, if not nil, its
// l10n.Encode form.
type errorBody struct {
	Code    string        `json:"code"`
	Message string        `json:"message"`
	Failure *l10n.Encoded `json:"failure,omitempty"`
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
	body := errorBody{Code: code, Message: err.Error()}
	if body.Message != "" {
		body.Failure = l10n.Encode(err)
	}
	writeJSON(w, status, body)
}

// writeBadRequest reports a malformed request.
func writeBadRequest(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusBadRequest, errorBody{Code: codeBadRequest, Message: msg})
}

// remoteError is an error reported by the agent. It wraps the agent's
// error, restored from the response, and only adds "agent: " in front of
// it, so that Localizer.Error translates the agent's error.
type remoteError struct {
	code string
	err  error
}

func (e *remoteError) Error() string { return "agent: " + e.err.Error() }

// Unwrap returns the agent's error.
func (e *remoteError) Unwrap() error { return e.err }

// Is reports whether target is the sentinel error that corresponds to the
// code: ErrNotRunning or vm.ErrUnsupportedPath. The agent's error itself,
// restored from its encoded form, no longer matches them.
func (e *remoteError) Is(target error) bool {
	switch e.code {
	case codeNotRunning:
		return target == ErrNotRunning
	case codeUnsupportedPath:
		return target == vm.ErrUnsupportedPath
	}
	return false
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
	agentErr := l10n.Restore(body.Failure, body.Message)
	if agentErr == nil {
		agentErr = errors.New(body.Message)
	}
	return &remoteError{code: body.Code, err: agentErr}
}
