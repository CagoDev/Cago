package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/CagoDev/cago/internal/vm"
)

// stateType is the envelope type of the first line of an event stream, which
// carries the current vm.State.
const stateType = "state"

// envelope is one line of an event stream as written by the server.
type envelope struct {
	Type string `json:"type"`
	Data any    `json:"data"`
}

// rawEnvelope is one line of an event stream as read by the client.
type rawEnvelope struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

// serveEvents streams the current state and then the events of b until the
// backend closes the channel or the client goes away.
func serveEvents(b Backend) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		state, events := b.Watch(r.Context())
		w.Header().Set("Content-Type", "application/x-ndjson")
		rc := http.NewResponseController(w)
		send := func(typ string, data any) error {
			line, err := json.Marshal(envelope{Type: typ, Data: data})
			if err != nil {
				// Ending normally would look like a clean end of the stream;
				// aborting makes the client see an unexpected EOF.
				panic(http.ErrAbortHandler)
			}
			if _, err := w.Write(append(line, '\n')); err != nil {
				return err
			}
			return rc.Flush()
		}
		if send(stateType, state) != nil {
			return
		}
		for {
			select {
			case <-r.Context().Done():
				return
			case ev, ok := <-events:
				if !ok || send(ev.EventType(), ev) != nil {
					return
				}
			}
		}
	}
}

// decodeEvent converts the data of an envelope back into the vm event type
// named by typ. Unknown types are an error, so that a vm event type missing
// here is noticed instead of silently dropped.
func decodeEvent(env rawEnvelope) (vm.Event, error) {
	switch env.Type {
	case vm.StateChanged{}.EventType():
		return decodeAs[vm.StateChanged](env.Data)
	case vm.Progress{}.EventType():
		return decodeAs[vm.Progress](env.Data)
	}
	return nil, fmt.Errorf("unknown event type %q", env.Type)
}

// decodeAs decodes data as an E.
func decodeAs[E vm.Event](data json.RawMessage) (vm.Event, error) {
	var ev E
	if err := json.Unmarshal(data, &ev); err != nil {
		return nil, fmt.Errorf("decode %s event: %w", ev.EventType(), err)
	}
	return ev, nil
}

// Subscription is an open event stream from an agent.
type Subscription struct {
	state  vm.State
	events chan vm.Event
	done   chan struct{}
	err    error
}

// Events subscribes to the events of the virtual machine. It returns once the
// agent has reported the current state. The subscription ends when the agent
// ends the stream or ctx is cancelled; the caller must cancel ctx or drain
// Events to release the subscription. The agent does not wait for slow
// consumers: a consumer that stops draining Events will eventually have its
// subscription ended by the agent, and may subscribe again.
func (c *Client) Events(ctx context.Context) (*Subscription, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, agentURL+"/v1/events", nil)
	if err != nil {
		return nil, fmt.Errorf("subscribe to events: %w", err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("subscribe to events: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, fmt.Errorf("subscribe to events: %w", readError(resp))
	}
	dec := json.NewDecoder(resp.Body)
	var first rawEnvelope
	err = dec.Decode(&first)
	if err == nil && first.Type != stateType {
		err = fmt.Errorf("stream starts with %q, want %q", first.Type, stateType)
	}
	var state vm.State
	if err == nil {
		err = json.Unmarshal(first.Data, &state)
	}
	if err != nil {
		resp.Body.Close()
		return nil, fmt.Errorf("subscribe to events: %w", err)
	}
	s := &Subscription{state: state, events: make(chan vm.Event), done: make(chan struct{})}
	go s.run(ctx, resp.Body, dec)
	return s, nil
}

// run delivers decoded events until the stream ends.
// done is closed, with err set, strictly before events, so that a consumer
// that sees Events closed always gets the final Err.
func (s *Subscription) run(ctx context.Context, body io.Closer, dec *json.Decoder) {
	s.err = s.pump(ctx, dec)
	body.Close()
	close(s.done)
	close(s.events)
}

// pump decodes and delivers events. It returns nil when the agent ended the
// stream.
func (s *Subscription) pump(ctx context.Context, dec *json.Decoder) error {
	for {
		var env rawEnvelope
		if err := dec.Decode(&env); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("read event: %w", err)
		}
		ev, err := decodeEvent(env)
		if err != nil {
			return err
		}
		select {
		case s.events <- ev:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// State returns the state of the virtual machine when the subscription
// started.
func (s *Subscription) State() vm.State { return s.state }

// Events returns the channel of events that followed State. It is closed when
// the subscription ends.
func (s *Subscription) Events() <-chan vm.Event { return s.events }

// Err returns why the subscription ended: nil if it has not ended or the agent
// ended the stream, the context's error if ctx was cancelled, or the error
// that broke the stream.
func (s *Subscription) Err() error {
	select {
	case <-s.done:
		return s.err
	default:
		return nil
	}
}
