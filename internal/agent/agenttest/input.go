package agenttest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
)

// input is the standard input of a session. A goroutine reads the session
// channel into a queue from the start, so that reads can be cancelled
// without losing input meant for the next reader, and so that a terminal
// sees Ctrl-C even while no program reads.
//
// With a PTY, the input passes through a line discipline in canonical mode,
// as a Linux terminal's: input is handed out by lines, a carriage return
// ends a line like a line feed, Backspace (DEL or BS) erases a character,
// Ctrl-D at the start of a line is the end of input for its reader and
// Ctrl-C discards the pending input and interrupts (see terminal). The
// end of the session's input stream is not passed on: on a terminal,
// closing the SSH input does not end the program. Input is echoed when a
// reader takes it, as bash's line editor does, rather than when it arrives;
// only ^C is echoed at once.
type input struct {
	r   io.Reader
	tty *terminal // nil without PTY

	mu     sync.Mutex
	items  []inputItem
	ended  bool  // the input has ended for its readers
	err    error // why, once ended
	notify chan struct{}
	pump   sync.WaitGroup
}

// inputItem is a piece of queued input: data, or a terminal's end of input
// (Ctrl-D) or interrupt (Ctrl-C) for the reader.
type inputItem struct {
	data      []byte
	eof, intr bool
}

// errInterrupted is what a shell's read returns after Ctrl-C at its prompt,
// and the cancellation cause of an interrupted foreground command.
var errInterrupted = errors.New("interrupted")

// terminal is the line discipline of a PTY.
type terminal struct {
	// echo receives the echo of the input.
	echo io.Writer
	// interrupt handles Ctrl-C. It returns false if the reader of the
	// input is to receive the interrupt, as a shell at its prompt does.
	interrupt func() bool

	line []byte // the line being typed
}

func newInput(r io.Reader, tty *terminal) *input {
	in := &input{r: r, tty: tty, notify: make(chan struct{})}
	in.pump.Go(in.run)
	return in
}

// run reads the session's input until it ends.
func (in *input) run() {
	buf := make([]byte, 32*1024)
	for {
		n, err := in.r.Read(buf)
		if n > 0 {
			data := bytes.Clone(buf[:n])
			if in.tty != nil {
				in.tty.feed(in, data)
			} else {
				in.push(inputItem{data: data})
			}
		}
		if err != nil {
			if in.tty == nil {
				in.mu.Lock()
				in.ended, in.err = true, err
				in.notifyLocked()
				in.mu.Unlock()
			}
			return
		}
	}
}

// feed processes input typed on the terminal.
func (t *terminal) feed(in *input, data []byte) {
	for _, b := range data {
		switch b {
		case 0x03: // Ctrl-C
			t.echo.Write([]byte("^C\r\n"))
			t.line = nil
			in.flush()
			if !t.interrupt() {
				in.push(inputItem{intr: true})
			}
		case 0x04: // Ctrl-D
			if len(t.line) == 0 {
				in.push(inputItem{eof: true})
			} else {
				in.push(inputItem{data: t.line})
				t.line = nil
			}
		case '\r', '\n':
			in.push(inputItem{data: append(t.line, '\n')})
			t.line = nil
		case 0x7f, 0x08: // Backspace
			if len(t.line) > 0 {
				t.line = t.line[:len(t.line)-1]
			}
		default:
			t.line = append(t.line, b)
		}
	}
}

func (in *input) push(it inputItem) {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.items = append(in.items, it)
	in.notifyLocked()
}

// flush discards the queued data, as a terminal does on Ctrl-C.
func (in *input) flush() {
	in.mu.Lock()
	defer in.mu.Unlock()
	kept := in.items[:0]
	for _, it := range in.items {
		if it.data == nil {
			kept = append(kept, it)
		}
	}
	in.items = kept
}

func (in *input) notifyLocked() {
	close(in.notify)
	in.notify = make(chan struct{})
}

// wait waits until the queue changes or ctx is done; it is called with
// in.mu held and returns with it held.
func (in *input) wait(ctx context.Context) error {
	notify := in.notify
	in.mu.Unlock()
	defer in.mu.Lock()
	select {
	case <-notify:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// echo echoes input taken by a reader on a terminal.
func (in *input) echo(data []byte) {
	if in.tty != nil && len(data) > 0 {
		in.tty.echo.Write(bytes.ReplaceAll(data, []byte("\n"), []byte("\r\n")))
	}
}

// read reads into b, waiting until data arrives, the input ends or ctx is
// done. A terminal's Ctrl-D makes it return io.EOF once.
func (in *input) read(ctx context.Context, b []byte) (int, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	for {
		if len(in.items) > 0 {
			it := &in.items[0]
			switch {
			case it.eof:
				in.items = in.items[1:]
				return 0, io.EOF
			case it.intr:
				in.items = in.items[1:]
				continue
			}
			n := copy(b, it.data)
			in.echo(it.data[:n])
			if it.data = it.data[n:]; len(it.data) == 0 {
				in.items = in.items[1:]
			}
			return n, nil
		}
		if in.ended {
			return 0, in.err
		}
		if err := in.wait(ctx); err != nil {
			return 0, err
		}
	}
}

// readLine returns the next line without its line feed. It returns io.EOF
// at the end of input, with the last unterminated line if there is one, and
// errInterrupted for a terminal's Ctrl-C.
func (in *input) readLine(ctx context.Context) (string, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	var line []byte
	for {
		for len(in.items) > 0 {
			it := &in.items[0]
			switch {
			case it.intr:
				in.items = in.items[1:]
				return "", errInterrupted
			case it.eof:
				if len(line) > 0 {
					return string(line), nil
				}
				in.items = in.items[1:]
				return "", io.EOF
			}
			if i := bytes.IndexByte(it.data, '\n'); i >= 0 {
				line = append(line, it.data[:i]...)
				in.echo(it.data[:i+1])
				if it.data = it.data[i+1:]; len(it.data) == 0 {
					in.items = in.items[1:]
				}
				return string(line), nil
			}
			line = append(line, it.data...)
			in.echo(it.data)
			in.items = in.items[1:]
		}
		if in.ended {
			return string(line), in.err
		}
		if err := in.wait(ctx); err != nil {
			return string(line), err
		}
	}
}

// close waits for the pump, which returns once the session channel's
// reads fail: the channel must have been closed.
func (in *input) close() {
	in.pump.Wait()
}

// reader returns in as an io.Reader whose reads end when ctx is done.
func (in *input) reader(ctx context.Context) io.Reader {
	return readerFunc(func(b []byte) (int, error) { return in.read(ctx, b) })
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(b []byte) (int, error) { return f(b) }
