package platform

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

// SpawnDetached is like os.StartProcess, but the new process keeps running
// when the caller's terminal is closed:
//
//   - It gets its own hidden console (CREATE_NO_WINDOW) instead of sharing
//     the caller's, so closing the terminal does not signal it, and console
//     programs it starts in turn do not open console windows either.
//   - It is the root of a new process group, so Ctrl+C in the caller's
//     console does not reach it.
//   - It breaks away from the Job Object the caller is in
//     (CREATE_BREAKAWAY_FROM_JOB), because terminals such as Windows Terminal
//     kill every process in their job when they close. If the job does not
//     allow breaking away, the process is started inside the job instead.
//     If the caller's job allows breaking away but a job it is nested in
//     does not, the process leaves only the jobs below that one.
//
// Other fields of attr.Sys are kept; attr itself is not modified.
func SpawnDetached(name string, argv []string, attr *os.ProcAttr) (*os.Process, error) {
	const detached = windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP

	p, err := startWithFlags(name, argv, attr, detached|windows.CREATE_BREAKAWAY_FROM_JOB)
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		// The current job does not allow breaking away.
		p, err = startWithFlags(name, argv, attr, detached)
	}
	if err != nil {
		return nil, fmt.Errorf("spawn %s: %w", name, err)
	}
	return p, nil
}

// startWithFlags starts the process with flags added to the creation flags
// of attr.Sys.
func startWithFlags(name string, argv []string, attr *os.ProcAttr, flags uint32) (*os.Process, error) {
	a := *attr
	var sys syscall.SysProcAttr
	if attr.Sys != nil {
		sys = *attr.Sys
	}
	sys.CreationFlags |= flags
	a.Sys = &sys
	return os.StartProcess(name, argv, &a)
}
