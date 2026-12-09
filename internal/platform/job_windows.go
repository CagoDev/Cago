package platform

import (
	"fmt"
	"os"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Job is a Windows Job Object that terminates every process assigned to it
// when it is closed, including when the process holding it exits for any
// reason. Processes started by an assigned process belong to the job as
// well, unless they break away from it.
//
// A Job is safe for concurrent use.
type Job struct {
	mu     sync.Mutex
	handle windows.Handle // 0 once closed
}

// NewJob creates a Job. Processes in it are not allowed to break away.
func NewJob() (*Job, error) { return newJob(0) }

// NewBreakawayJob creates a Job whose processes may start processes outside
// it with CREATE_BREAKAWAY_FROM_JOB, as SpawnDetached does. Other processes
// they start stay in the job. The agent and its host hooks run in such jobs,
// so that the agent of another virtual machine, started from a hook, does
// not end with them.
func NewBreakawayJob() (*Job, error) { return newJob(windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK) }

// newJob creates a kill-on-close Job with the additional limit flags.
func newJob(flags uint32) (*Job, error) {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("create job object: %w", err)
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | flags
	_, err = windows.SetInformationJobObject(h, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	if err != nil {
		windows.CloseHandle(h)
		return nil, fmt.Errorf("set job object limits: %w", err)
	}
	return &Job{handle: h}, nil
}

// Assign adds the running process p to the job. Processes p has already
// started are not affected. After Close it returns an error wrapping
// os.ErrClosed.
func (j *Job) Assign(p *os.Process) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.handle == 0 {
		return fmt.Errorf("assign process %d to job: %w", p.Pid, os.ErrClosed)
	}
	var assignErr error
	err := p.WithHandle(func(h uintptr) {
		assignErr = windows.AssignProcessToJobObject(j.handle, windows.Handle(h))
	})
	if err == nil {
		err = assignErr
	}
	if err != nil {
		return fmt.Errorf("assign process %d to job: %w", p.Pid, err)
	}
	return nil
}

// Close closes the job, which terminates all processes in it. Closing a
// job that is already closed, or a nil *Job, does nothing and returns nil.
func (j *Job) Close() error {
	if j == nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.handle == 0 {
		return nil
	}
	h := j.handle
	j.handle = 0
	if err := windows.CloseHandle(h); err != nil {
		return fmt.Errorf("close job object: %w", err)
	}
	return nil
}

// AssignCurrentProcess adds the calling process to the job. Processes it
// starts afterwards belong to the job too, unless they break away, so they
// are all terminated once the job is closed or the calling process exits.
func (j *Job) AssignCurrentProcess() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.handle == 0 {
		return fmt.Errorf("assign current process to job: %w", os.ErrClosed)
	}
	if err := windows.AssignProcessToJobObject(j.handle, windows.CurrentProcess()); err != nil {
		return fmt.Errorf("assign current process to job: %w", err)
	}
	return nil
}
