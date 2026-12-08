package tui

import (
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
)

// A job is an operation that runs in its own goroutine and reports
// progress while it runs. The goroutine never blocks on the TUI: progress
// is kept in a slot that holds only the latest report, and the end has a
// buffered slot of its own, so that neither waits for a reader, also after
// the program has quit.
type job struct {
	progress chan tea.Msg
	done     chan tea.Msg
}

func newJob() *job {
	return &job{progress: make(chan tea.Msg, 1), done: make(chan tea.Msg, 1)}
}

// report replaces the pending progress, if any, with msg. Only the
// goroutine of the job calls it.
func (j *job) report(msg tea.Msg) {
	for {
		select {
		case j.progress <- msg:
			return
		default:
		}
		select {
		case <-j.progress:
		default:
		}
	}
}

// finish delivers msg, the end of the job. It is called once.
func (j *job) finish(msg tea.Msg) {
	j.done <- msg
}

// wait returns the command that waits for the next progress or the end of
// the job. Progress still pending when the job has ended is dropped.
func (j *job) wait() tea.Cmd {
	return func() tea.Msg {
		select {
		case msg := <-j.done:
			return msg
		case msg := <-j.progress:
			return msg
		}
	}
}

// inflight counts the operations on app.Service that are running, so that
// Run can wait for them before it returns.
type inflight struct {
	mu sync.Mutex
	n  int
	// idle is closed when n drops to zero.
	idle chan struct{}
}

// begin records that an operation has started.
func (o *inflight) begin() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.n == 0 {
		o.idle = make(chan struct{})
	}
	o.n++
}

// end records that an operation has ended.
func (o *inflight) end() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.n--
	if o.n == 0 {
		close(o.idle)
	}
}

// wait waits until no operation runs, but at most limit.
func (o *inflight) wait(limit time.Duration) {
	o.mu.Lock()
	n, idle := o.n, o.idle
	o.mu.Unlock()
	if n == 0 {
		return
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-idle:
	case <-timer.C:
	}
}
