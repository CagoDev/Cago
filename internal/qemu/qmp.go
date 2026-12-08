package qemu

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
)

// qmpClient is a client of the QEMU Machine Protocol (QMP) on one
// connection, normally QEMU's standard input and output. Asynchronous events
// are discarded.
//
// Commands are sent one at a time: the next command is written only after
// the reply to the previous one has arrived, also when the caller of the
// previous one stopped waiting for it. Without out-of-band execution, QEMU's
// monitor stops reading while it runs a command, and QEMU's Windows stdio
// chardev drops the input it receives meanwhile (chardev/char-win-stdio.c).
//
// The protocol is described in QEMU's docs/interop/qmp-spec.rst.
type qmpClient struct {
	conn io.ReadWriteCloser

	// slot holds a value while a command is in flight. The read loop
	// empties it when the reply arrives.
	slot chan struct{}

	mu       sync.Mutex
	nextID   uint64
	inflight string           // id of the command in flight, or ""
	reply    chan qmpResponse // receives its reply; nil if nobody waits
	err      error            // why the connection was lost

	failOnce sync.Once
	failed   chan struct{} // closed when the connection is lost or closed
	readDone chan struct{} // closed when the read loop has returned
}

// qmpResponse is a message from the server after the greeting: a response,
// or an event, which has no id.
type qmpResponse struct {
	Return json.RawMessage `json:"return"`
	Error  *qmpError       `json:"error"`
	ID     json.RawMessage `json:"id"`
}

// qmpError is an error response of QMP.
type qmpError struct {
	Class string `json:"class"`
	Desc  string `json:"desc"`
}

func (e *qmpError) Error() string {
	return e.Class + ": " + e.Desc
}

// newQMPClient reads the server's greeting from conn and negotiates the
// capabilities, which leaves the server in command mode. The client owns
// conn: close closes it, and so does a failed handshake.
func newQMPClient(ctx context.Context, conn io.ReadWriteCloser) (*qmpClient, error) {
	r := bufio.NewReader(conn)
	// Closing conn is what interrupts a pending read, also on pipes.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	var greet struct {
		QMP *struct {
			Version      json.RawMessage `json:"version"`
			Capabilities []string        `json:"capabilities"`
		} `json:"QMP"`
	}
	for {
		line, err := r.ReadBytes('\n')
		if ctx.Err() != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("qmp: read greeting: %w", ctx.Err())
		}
		if err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("qmp: read greeting: %w", err)
		}
		// Text that is not JSON, such as a warning, is skipped, as it is
		// after the greeting.
		if json.Unmarshal(line, &greet) == nil {
			break
		}
	}
	if !stop() {
		_ = conn.Close()
		return nil, fmt.Errorf("qmp: read greeting: %w", ctx.Err())
	}
	if greet.QMP == nil || greet.QMP.Version == nil || greet.QMP.Capabilities == nil {
		_ = conn.Close()
		return nil, errors.New("qmp: the server did not send a QMP greeting")
	}

	c := &qmpClient{
		conn:     conn,
		slot:     make(chan struct{}, 1),
		failed:   make(chan struct{}),
		readDone: make(chan struct{}),
	}
	go c.readLoop(r)
	if err := c.execute(ctx, "qmp_capabilities", nil, nil); err != nil {
		// Not close: it waits for the read loop, which may wait until QEMU
		// has exited (see pipeConn.Close). The caller kills QEMU.
		c.fail(err)
		return nil, fmt.Errorf("qmp: negotiate capabilities: %w", err)
	}
	return c, nil
}

// execute runs command with the given arguments, which may be nil, and
// decodes its result into result unless result is nil. If ctx ends while
// the command waits for its turn or for its reply, execute returns ctx's
// error; the command may still run.
func (c *qmpClient) execute(ctx context.Context, command string, args, result any) error {
	if err := c.executeRaw(ctx, command, args, result); err != nil {
		return fmt.Errorf("qmp: %s: %w", command, err)
	}
	return nil
}

func (c *qmpClient) executeRaw(ctx context.Context, command string, args, result any) error {
	select {
	case c.slot <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	case <-c.failed:
		return c.lost()
	}

	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return c.lost()
	}
	c.nextID++
	id := strconv.FormatUint(c.nextID, 10)
	msg, err := json.Marshal(struct {
		Execute   string          `json:"execute"`
		Arguments any             `json:"arguments,omitempty"`
		ID        json.RawMessage `json:"id"`
	}{command, args, json.RawMessage(id)})
	if err != nil {
		c.mu.Unlock()
		<-c.slot
		return err
	}
	ch := make(chan qmpResponse, 1)
	c.inflight, c.reply = id, ch
	c.mu.Unlock()

	if err := c.write(ctx, append(msg, '\n')); err != nil {
		return err
	}

	select {
	case resp := <-ch:
		return decodeResponse(resp, result)
	case <-ctx.Done():
		c.mu.Lock()
		if c.reply == ch {
			c.reply = nil // the read loop still frees the slot
		}
		c.mu.Unlock()
		return ctx.Err()
	case <-c.failed:
		select {
		case resp := <-ch:
			return decodeResponse(resp, result)
		default:
			return c.lost()
		}
	}
}

// decodeResponse returns the error of resp, or decodes its result into
// result unless result is nil.
func decodeResponse(resp qmpResponse, result any) error {
	if resp.Error != nil {
		return resp.Error
	}
	if result != nil {
		return json.Unmarshal(resp.Return, result)
	}
	return nil
}

// write writes msg to the connection. If ctx ends first, the connection is
// closed, which interrupts the write: part of msg may have been written, so
// the connection is unusable anyway.
func (c *qmpClient) write(ctx context.Context, msg []byte) error {
	done := make(chan error, 1)
	go func() {
		_, err := c.conn.Write(msg)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			c.fail(err)
			return c.lost()
		}
		return nil
	case <-ctx.Done():
		c.fail(ctx.Err())
		<-done
		return ctx.Err()
	}
}

// lost returns the error that describes why the connection was lost.
func (c *qmpClient) lost() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// fail marks the connection as lost because of err and closes it. Only the
// first error is kept.
func (c *qmpClient) fail(err error) {
	c.failOnce.Do(func() {
		c.mu.Lock()
		c.err = fmt.Errorf("connection lost: %w", err)
		c.mu.Unlock()
		close(c.failed)
		_ = c.conn.Close()
	})
}

// readLoop delivers the reply to the command in flight, read from r, until
// the connection fails.
func (c *qmpClient) readLoop(r *bufio.Reader) {
	defer close(c.readDone)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			c.fail(err)
			return
		}
		var resp qmpResponse
		if err := json.Unmarshal(line, &resp); err != nil {
			continue // not a message
		}
		// QEMU answers a request it cannot parse with an error without an
		// id. Only one command is in flight, so that is its reply. Other
		// messages without an id are events.
		idless := resp.ID == nil && resp.Error != nil
		if resp.ID == nil && !idless {
			continue
		}
		c.mu.Lock()
		if c.inflight != "" && (idless || string(resp.ID) == c.inflight) {
			if c.reply != nil {
				c.reply <- resp // buffered; the only send
			}
			c.inflight, c.reply = "", nil
			<-c.slot
		}
		c.mu.Unlock()
	}
}

// close closes the connection and waits for the read loop to return.
func (c *qmpClient) close() error {
	c.fail(net.ErrClosed)
	<-c.readDone
	return nil
}
