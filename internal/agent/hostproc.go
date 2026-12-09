package agent

import (
	"context"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/CagoDev/cago/internal/platform"
)

// outputGrace bounds the wait for the output of a host hook once its process
// has exited: a process the hook left running may keep the output pipe
// open. What the hook itself wrote is in the pipe already and read well
// within it.
const outputGrace = 250 * time.Millisecond

// copyGrace bounds the wait for the copy of the output to end once the
// pipe has been closed.
const copyGrace = time.Second

// runProcess runs cmd as a process of its own and returns its exit status
// once it has exited, and what it left running, to be closed once the
// virtual machine has stopped. If ctx ends first, the process and every
// process it has started in its job are ended and the error is ctx's, with
// leftovers set if a process outside the job holds the output; any other
// error means that the process could not be started, and then leftovers is
// nil.
//
// The process is assigned to a job object created for it right after it
// has started (hooks.md §5). Ending ctx closes the job, which ends the whole
// tree. A process that exits by itself leaves the job open: what it started
// in the background goes on until the job is closed, when the virtual
// machine has stopped. Processes started with CREATE_BREAKAWAY_FROM_JOB, as
// platform.SpawnDetached starts the agent of another virtual machine, leave
// the job. Processes the hook starts in the moment before it is assigned
// belong to the agent's own job only and end with the agent. Where job
// objects are not supported, only the process itself is killed, and what it
// leaves running is not ended.
//
// Processes left running may hold the hook's output. Once runProcess has
// returned, nothing reaches c.Output any more, but the output is still read
// and dropped, so that their writes neither fail nor block, until the
// returned leftovers are closed.
func runProcess(ctx context.Context, c hostCommand) (status int, leftovers io.Closer, err error) {
	// The process writes to the pipe directly: Wait then returns as soon as
	// it has exited, even if a process it started still holds the pipe.
	r, w, err := os.Pipe()
	if err != nil {
		return 0, nil, err
	}
	cmd := exec.Command(c.Path, c.Args...)
	cmd.Dir, cmd.Env = c.Dir, c.Env
	cmd.Stdout, cmd.Stderr = w, w // standard input stays empty (the null device)
	job, err := platform.NewBreakawayJob()
	if err != nil {
		job = nil // not supported: kill only the process
	}
	if err := cmd.Start(); err != nil {
		r.Close()
		w.Close()
		job.Close()
		return 0, nil, err
	}
	w.Close()
	if job != nil {
		if err := job.Assign(cmd.Process); err != nil {
			job.Close()
			job = nil
		}
	}

	// From the return of runProcess on, the copy goes on into nothing.
	out := &gatedWriter{w: c.Output}
	defer out.close()
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		_, _ = io.Copy(out, r)
	}()
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		_ = cmd.Wait()
	}()
	left := &leftover{job: job, r: r, copied: copied}

	killed := false
	select {
	case <-exited:
	case <-ctx.Done():
		killed = true
		if job != nil {
			job.Close()
		} else {
			_ = cmd.Process.Kill()
		}
		<-exited
	}
	timer := time.NewTimer(outputGrace)
	defer timer.Stop()
	select {
	case <-copied:
		r.Close()
		if killed {
			return 0, nil, ctx.Err()
		}
		if job == nil {
			return cmd.ProcessState.ExitCode(), nil, nil
		}
		return cmd.ProcessState.ExitCode(), job, nil
	case <-timer.C:
	}
	// A process left running holds the pipe. Also when the hook was ended:
	// a process outside its job (one that broke away, one started before
	// the hook was assigned, or any without job objects) survives that, and
	// its writes must not fail while the virtual machine runs either.
	if killed {
		return 0, left, ctx.Err()
	}
	return cmd.ProcessState.ExitCode(), left, nil
}

// leftover is what a host hook left running that holds its output: the job
// of the processes, if any, and the read end of the output pipe with the
// copy that drops what they write.
type leftover struct {
	job    *platform.Job // nil without job objects
	r      *os.File
	copied <-chan struct{} // closed once the copy has ended

	once sync.Once
}

// Close ends the processes, if there is a job, then closes the pipe and
// waits, at most copyGrace, for the copy to end.
func (l *leftover) Close() error {
	var err error
	l.once.Do(func() {
		err = l.job.Close()
		l.r.Close()
		timer := time.NewTimer(copyGrace)
		defer timer.Stop()
		select {
		case <-l.copied:
		case <-timer.C:
		}
	})
	return err
}

// gatedWriter passes writes on to w until it is closed, and then drops
// them. It reports success either way: io.Copy would stop at an error, and
// a process writing to the pipe would then block once the pipe is full.
type gatedWriter struct {
	mu     sync.Mutex
	w      io.Writer
	closed bool
}

func (g *gatedWriter) Write(p []byte) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.closed {
		_, _ = g.w.Write(p)
	}
	return len(p), nil
}

func (g *gatedWriter) close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
}
