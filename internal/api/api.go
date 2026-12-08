// Package api is the protocol between the CLI/TUI process and the agent
// process of one virtual machine: NewHandler serves it on the agent side for a
// Backend, and Client speaks it on the other side.
//
// The protocol is HTTP/1.1 with JSON bodies over a byte stream supplied by the
// caller (in production a named pipe). An agent serves exactly one virtual
// machine, so requests do not name it. The routes are:
//
//	GET  /v1/status  200 {"state":"stopping","error":"...","failure":{...},"pid":1234}
//	POST /v1/mounts  {"hostDir":"E:\\Project"} -> 200 {"guestDir":"/mnt/e/Project"}
//	                 (at most 64 KiB, one object, no other fields,
//	                 non-empty hostDir; otherwise "bad-request")
//	POST /v1/stop    202, once the stop has been accepted
//	GET  /v1/events  200, a stream of JSON Lines (application/x-ndjson)
//	GET  /v1/ssh     with "Connection: Upgrade" and "Upgrade: cago-ssh":
//	                 101, after which the connection is a raw byte stream
//	                 to the guest's TCP port 22
//
// Each line of an event stream is an envelope {"type":T,"data":D}. The first
// line has type "state" and the current vm.State as data, for example
// {"type":"state","data":"running"}. Every following line carries a vm.Event,
// with T its EventType and D its JSON form, for example
// {"type":"progress","data":{"stage":"provisioning"}}. The stream ends when the
// agent closes it or the client goes away. If the agent cannot encode an
// event it aborts the response, so the client sees a broken stream rather
// than a clean end.
//
// Errors are reported with a non-2xx status and the body
// {"code":C,"message":M,"failure":F}, where C is one of "not-running" (409),
// "unsupported-path" (422), "bad-request" (400) or "internal" (500), M is
// the agent's error text and F, which a bad request has not, the same error
// in its l10n.Encode form. Client turns "not-running" into an error matching
// ErrNotRunning and "unsupported-path" into one matching vm.ErrUnsupportedPath.
//
// Errors are sent in both forms wherever they occur, also as "error" and
// "failure" in a status and in a vm.StateChanged event: the text for people
// and programs that read the JSON, the encoded form so that the receiver can
// translate the error (see l10n.Decode). A receiver given only the text, as
// an agent of an earlier version sends it, uses the text as the error's
// message.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"

	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

// Status is a snapshot of the virtual machine served by an agent.
type Status struct {
	// State is the current lifecycle state.
	State vm.State
	// Err is the failure carried by the last state change, or nil if there
	// is none.
	Err error
	// PID is the process ID of the agent.
	PID int
}

// statusJSON is the JSON form of Status: Error is the English text of
// Status.Err and Failure its l10n.Encode form.
type statusJSON struct {
	State   vm.State      `json:"state"`
	Error   string        `json:"error,omitempty"`
	Failure *l10n.Encoded `json:"failure,omitempty"`
	PID     int           `json:"pid"`
}

// MarshalJSON implements json.Marshaler.
func (s Status) MarshalJSON() ([]byte, error) {
	j := statusJSON{State: s.State, PID: s.PID}
	if s.Err != nil && s.Err.Error() != "" {
		j.Error, j.Failure = s.Err.Error(), l10n.Encode(s.Err)
	}
	return json.Marshal(j)
}

// UnmarshalJSON implements json.Unmarshaler. An agent of an earlier version
// sends only the text of the error (see l10n.Restore).
func (s *Status) UnmarshalJSON(data []byte) error {
	var j statusJSON
	if err := json.Unmarshal(data, &j); err != nil {
		return err
	}
	*s = Status{State: j.State, Err: l10n.Restore(j.Failure, j.Error), PID: j.PID}
	return nil
}

// Backend is implemented by the agent and serves the requests of clients.
// Errors wrapping ErrNotRunning or vm.ErrUnsupportedPath reach the client as
// errors matching the same sentinel; other errors reach it with their text.
//
// All methods must be safe for concurrent use: several clients (for example
// the CLI and the TUI) can be connected at the same time. In particular,
// EnsureMount may be called concurrently for the same directory.
type Backend interface {
	// Status returns the current status of the virtual machine.
	Status() Status
	// EnsureMount makes sure that the host directory hostDir is reachable in
	// the virtual machine and returns its path there.
	EnsureMount(ctx context.Context, hostDir string) (guestDir string, err error)
	// Stop starts stopping the virtual machine and returns once the request
	// has been accepted, without waiting for the virtual machine to stop.
	Stop(ctx context.Context) error
	// Watch returns the current state together with a channel of the events
	// that follow it. The backend closes the channel to end the stream, and
	// must stop sending, and may close the channel, once ctx is done.
	//
	// The backend must never block when sending to a watcher: if a watcher
	// does not keep up, the backend ends that watch by closing its channel.
	// The client then sees the stream end and may subscribe again.
	Watch(ctx context.Context) (vm.State, <-chan vm.Event)
	// DialSSH connects to the guest's TCP port 22. ctx bounds only
	// establishing the connection. The handler copies bytes between the
	// connection and the client until either side closes, and then closes
	// both: there is no half-close, which SSH does not need.
	DialSSH(ctx context.Context) (net.Conn, error)
}

type mountRequest struct {
	HostDir string `json:"hostDir"`
}

type mountResponse struct {
	GuestDir string `json:"guestDir"`
}

// NewHandler returns an http.Handler that serves the protocol for b.
func NewHandler(b Backend) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, b.Status())
	})
	mux.HandleFunc("POST /v1/mounts", func(w http.ResponseWriter, r *http.Request) {
		req, err := decodeMountRequest(w, r)
		if err != nil {
			writeBadRequest(w, "invalid mount request: "+err.Error())
			return
		}
		guestDir, err := b.EnsureMount(r.Context(), req.HostDir)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, mountResponse{GuestDir: guestDir})
	})
	mux.HandleFunc("POST /v1/stop", func(w http.ResponseWriter, r *http.Request) {
		if err := b.Stop(r.Context()); err != nil {
			writeError(w, err)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("GET /v1/events", serveEvents(b))
	mux.HandleFunc("GET /v1/ssh", serveSSH(b))
	return mux
}

// maxRequestBody is the largest request body the handler reads.
const maxRequestBody = 64 << 10

// decodeMountRequest reads the body of a mount request: exactly one JSON
// object with a non-empty hostDir and no other fields.
func decodeMountRequest(w http.ResponseWriter, r *http.Request) (mountRequest, error) {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBody))
	dec.DisallowUnknownFields()
	var req mountRequest
	if err := dec.Decode(&req); err != nil {
		return mountRequest{}, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("unexpected data after the request object")
		}
		return mountRequest{}, err
	}
	if req.HostDir == "" {
		return mountRequest{}, errors.New("hostDir is empty")
	}
	return req, nil
}

// writeJSON writes v as the JSON body of a response with the given status.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// agentURL is the base of request URLs. The host is a placeholder: every
// connection is opened by the dial function given to NewClient.
const agentURL = "http://agent"

// Client sends requests to an agent.
type Client struct {
	dial func(ctx context.Context) (net.Conn, error)
	http *http.Client
}

// NewClient returns a client that reaches the agent through connections
// opened by dial, one per call. Every call honours its context, including
// while waiting for an agent that accepted the connection but does not answer.
func NewClient(dial func(ctx context.Context) (net.Conn, error)) *Client {
	return &Client{dial: dial, http: &http.Client{Transport: &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) },
		DisableKeepAlives: true,
	}}}
}

// Status returns the current status of the virtual machine.
func (c *Client) Status(ctx context.Context) (Status, error) {
	var s Status
	if err := c.call(ctx, http.MethodGet, "/v1/status", nil, &s); err != nil {
		return Status{}, fmt.Errorf("query status: %w", err)
	}
	return s, nil
}

// EnsureMount asks the agent to make the absolute Windows directory hostDir
// reachable in the virtual machine, and returns its path there.
func (c *Client) EnsureMount(ctx context.Context, hostDir string) (string, error) {
	var resp mountResponse
	if err := c.call(ctx, http.MethodPost, "/v1/mounts", mountRequest{HostDir: hostDir}, &resp); err != nil {
		return "", fmt.Errorf("ensure mount: %w", err)
	}
	return resp.GuestDir, nil
}

// Stop asks the agent to stop the virtual machine. It returns once the agent
// has accepted the request; the virtual machine stops afterwards.
func (c *Client) Stop(ctx context.Context) error {
	if err := c.call(ctx, http.MethodPost, "/v1/stop", nil, nil); err != nil {
		return fmt.Errorf("stop: %w", err)
	}
	return nil
}

// call sends a request with in, if not nil, as its JSON body and decodes the
// JSON response body into out, if not nil.
func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, agentURL+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return readError(resp)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
