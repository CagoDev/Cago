//go:build e2e && windows

// Package e2e holds the end-to-end tests of Cago (code-structure.md §6.6):
// the bundled QEMU with WHPX, the Debian 13 base image, the real cago.exe
// and its agents.
//
// Configuration, read from the environment:
//
//   - CAGO_E2E_QEMU (required): directory of the bundled QEMU build. It is
//     installed into each run's data directory as runtime\qemu\<version>.
//   - CAGO_E2E_DIR (optional, default %TEMP%\cago-e2e): root of the
//     end-to-end data. <root>\cache holds the downloaded base image, kept
//     between runs; each run uses <root>\run-<id> as CAGO_HOME and removes
//     it at the end. Nothing outside the root is written.
//
// The flag -e2e.keep keeps the run directory for inspection.
//
// Run with:
//
//	go test -tags e2e -count=1 -timeout 30m ./e2e/
package e2e

import (
	"context"
	"flag"
	"fmt"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/CagoDev/cago/internal/platform"
)

var keep = flag.Bool("e2e.keep", false, "keep the run directory of the end-to-end tests")

var (
	envOnce sync.Once
	envVal  *environment
	envErr  error
)

// setup returns the shared environment of the run, preparing it on first
// use. A test that needs no virtual machine does not call it, so that
// `go test -run` of such a test, or of no test, prepares nothing.
func setup(t *testing.T) *environment {
	t.Helper()
	envOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), setupTimeout)
		defer cancel()
		envVal, envErr = prepare(ctx)
	})
	if envErr != nil {
		t.Fatalf("end-to-end environment: %v", envErr)
	}
	return envVal
}

func TestMain(m *testing.M) {
	// Before anything else: every process started from now on, the go
	// build, cago.exe, the agents and QEMU, belongs to this job and is
	// terminated when the test process exits, however it exits. The job
	// is never closed explicitly: closing it would terminate the test
	// process too.
	job, err := platform.NewJob()
	if err == nil {
		err = job.AssignCurrentProcess()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2e: %v\n", err)
		os.Exit(1)
	}
	flag.Parse()

	code := m.Run()
	if envVal != nil {
		if err := envVal.teardown(); err != nil {
			fmt.Fprintf(os.Stderr, "e2e: teardown: %v\n", err)
			code = 1
		}
	}
	runtime.KeepAlive(job)
	os.Exit(code)
}

// Timeouts of the harness.
const (
	// setupTimeout bounds the preparation of the run, including the first
	// download of the base image.
	setupTimeout = 30 * time.Minute
	// stopTimeout bounds stopping the virtual machines at the end.
	stopTimeout = 3 * time.Minute
	// settleTimeout bounds the wait for exited processes to leave the job
	// and for their files to become deletable.
	settleTimeout = time.Minute
	// pollInterval is how often the harness checks a condition it waits
	// for.
	pollInterval = 250 * time.Millisecond
)

// poll calls cond every pollInterval until it returns true or timeout has
// passed, and returns the last result.
func poll(timeout time.Duration, cond func() bool) bool {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	for {
		if cond() {
			return true
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			return cond()
		}
	}
}
