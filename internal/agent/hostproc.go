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
// open. Its output after that is not read; what the hook itself wrote is in
// the pipe already and read well within it.
const outputGrace = 250 * time.Millisecond

// copyGrace bounds the wait for the copy of the output to end once the
// pipe has been closed.
const copyGrace = time.Second

// runProcess runs cmd as a process of its own and returns its exit status
// once it has exited, and what it left running, to be closed once the
// virtual machine has stopped. If ctx ends first, the process and every
// process it has started are ended and the error is ctx's; any other error
// means that the process could not be started.
//
// The process is assigned to a job object created for it right after it
// has started (hooks.md §5). Ending ctx closes the job, which ends the whole
// tree. A process that exits by itself leaves the job open: what it started
// in the background goes on until the job is closed, when the virtual
// machine has stopped. Processes started with CREATE_BREAKAWAY_FROM_JOB, as
// platform.SpawnDetached starts the agent of another virtual machine, leave
// the job. Processes the hook starts in the moment before it is assigned
// belong to the agent's own job only and end with the agent. Where job
// objects are not supported, only the process itself is killed, and nothing
// it leaves running is tracked.
func runProcess(ctx context.Context, c hostCommand) (status int, leftovers io.Closer, err error) {
	// The process writes to the pipe directly: Wait then returns as soon as
	// it has exited, even if a process it started still holds the pipe.
	r, w, err := os.Pipe()
	if err != nil {
		return 0, nil, err
	}
	defer r.Close()
	cmd := exec.Command(c.Path, c.Args...)
	cmd.Dir, cmd.Env = c.Dir, c.Env
	cmd.Stdout, cmd.Stderr = w, w // standard input stays empty (the null device)
	job, err := platform.NewBreakawayJob()
	if err != nil {
		job = nil // not supported: kill only the process
	}
	if err := cmd.Start(); err != nil {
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

	// Nothing reaches c.Output once runProcess has returned, even if the
	// copy outlives it.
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
	case <-timer.C:
		// A process left running holds the pipe: closing the read end
		// ends the copy.
		r.Close()
		wait := time.NewTimer(copyGrace)
		defer wait.Stop()
		select {
		case <-copied:
		case <-wait.C:
		}
	}
	if killed {
		return 0, nil, ctx.Err()
	}
	if job != nil {
		leftovers = job
	}
	return cmd.ProcessState.ExitCode(), leftovers, nil
}

// gatedWriter passes writes on to w until it is closed, and then drops them.
type gatedWriter struct {
	mu     sync.Mutex
	w      io.Writer
	closed bool
}

func (g *gatedWriter) Write(p []byte) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return 0, os.ErrClosed
	}
	return g.w.Write(p)
}

func (g *gatedWriter) close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
}
