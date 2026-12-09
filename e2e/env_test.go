//go:build e2e && windows

package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/image"
	"github.com/CagoDev/cago/internal/platform"
	"github.com/CagoDev/cago/internal/qemu"
	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
)

// Environment variables of the harness.
const (
	qemuEnv = "CAGO_E2E_QEMU"
	dirEnv  = "CAGO_E2E_DIR"
	homeEnv = "CAGO_HOME" // read by cago.exe (cmd/cago/home.go)
	// langEnv selects the language of cago.exe (architecture.md §2.6). The
	// harness sets it to English, so that the expected texts do not depend
	// on the display language of the machine.
	langEnv = "CAGO_LANG"
)

// Entries of the end-to-end root and of a run directory.
const (
	cacheDirName = "cache"
	runPrefix    = "run-"
	// ownerFile, in a run directory, records the process that owns it.
	ownerFile = "e2e-owner"
	// harnessDir, in a run directory, holds what the harness itself
	// creates: cago.exe and the host directories of the sessions. The rest
	// of the run directory is the CAGO_HOME layout.
	harnessDir = "e2e"
	// cacheLock serializes downloads into the cache across runs.
	cacheLock = ".lock"
	// orphanAge is how old a run directory without a readable owner must
	// be to count as abandoned; younger ones may belong to a run that is
	// just starting.
	orphanAge = 10 * time.Minute
)

// environment is the run's data directory with the built cago.exe, the
// bundled QEMU, the base image and an in-process app.Service on it.
type environment struct {
	root    string // the end-to-end root, canonical
	run     string // the run directory, CAGO_HOME, canonical
	exe     string // the built cago.exe
	qemuDir string // the bundled QEMU in the run's runtime directory
	store   *store.Store
	svc     *app.Service
}

// prepare creates the run directory and everything in it.
func prepare(ctx context.Context) (_ *environment, err error) {
	if err := checkPinned(); err != nil {
		return nil, err
	}
	qemuSrc := os.Getenv(qemuEnv)
	if qemuSrc == "" {
		return nil, fmt.Errorf("%s is not set: it must name the directory of the bundled QEMU build", qemuEnv)
	}
	if qemuSrc, err = filepath.Abs(qemuSrc); err != nil {
		return nil, err
	}
	root := os.Getenv(dirEnv)
	if root == "" {
		root = filepath.Join(os.TempDir(), "cago-e2e")
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	// Canonical paths make the pipe names and guest paths that the harness
	// computes agree with those of cago.exe, and expand 8.3 names that
	// %TEMP% may contain.
	if root, err = platform.CanonicalPath(root); err != nil {
		return nil, err
	}
	removeAbandonedRuns(root)

	run, err := os.MkdirTemp(root, runPrefix)
	if err != nil {
		return nil, err
	}
	if run, err = platform.CanonicalPath(run); err != nil {
		return nil, err
	}
	e := &environment{root: root, run: run}
	defer func() {
		if err != nil {
			// Nothing runs yet that could hold files open, except possibly
			// QEMU's -version check, which has returned.
			if !*keep {
				_ = os.RemoveAll(run)
			}
			err = fmt.Errorf("%w (run directory %s)", err, run)
		}
	}()
	if err := writeOwner(run); err != nil {
		return nil, err
	}
	logf("run directory %s", run)

	if e.store, err = store.Open(run); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(run, harnessDir), 0o755); err != nil {
		return nil, err
	}
	e.exe = filepath.Join(run, harnessDir, "cago.exe")
	if err := buildCago(ctx, e.exe); err != nil {
		return nil, err
	}
	e.qemuDir = filepath.Join(e.store.RuntimeDir(), "qemu", qemuVersion)
	if err := installQEMU(ctx, qemuSrc, e.qemuDir); err != nil {
		return nil, err
	}
	client := httpClient()
	if err := installImage(ctx, filepath.Join(root, cacheDirName), e.store.ImagesDir(), client); err != nil {
		return nil, err
	}
	e.svc, err = app.New(app.Config{
		Store:      e.store,
		Image:      baseImage,
		HTTPClient: client,
		CreateDisk: func(ctx context.Context, base, disk string, size vm.Size) error {
			return qemu.CreateDisk(ctx, e.qemuDir, base, disk, size)
		},
		LaunchAgent: e.launchAgent,
		DialAgent: func(ctx context.Context, name vm.Name) (net.Conn, error) {
			return platform.DialPipe(ctx, platform.PipeName(run, name.String()))
		},
	})
	if err != nil {
		return nil, err
	}
	return e, nil
}

// logf reports the progress of the harness, which has no *testing.T.
func logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "e2e: "+format+"\n", args...)
}

// httpClient returns the client that downloads the base image, configured
// as that of cmd/cago (cmd/cago/main.go).
func httpClient() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = time.Minute
	return &http.Client{Transport: t}
}

// launchAgent starts `cago.exe agent --home <run> <name>` detached, as
// cmd/cago/launch.go does. The process stays in the test's job, which does
// not allow breaking away.
func (e *environment) launchAgent(_ context.Context, name vm.Name) (err error) {
	logs := e.store.VMPaths(name).Logs
	if err := os.MkdirAll(logs, 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(filepath.Join(logs, "agent-stderr.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	null, err := os.Open(os.DevNull)
	if err != nil {
		return err
	}
	defer null.Close()
	p, err := platform.SpawnDetached(e.exe, []string{"cago", "agent", "--home", e.run, name.String()}, &os.ProcAttr{
		Dir:   e.run,
		Files: []*os.File{null, out, out},
	})
	if err != nil {
		return err
	}
	return p.Release()
}

// writeOwner records the test process, with its creation time against PID
// reuse, as the owner of the run directory run.
func writeOwner(run string) error {
	pid := uint32(os.Getpid())
	start, err := processStart(pid)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(run, ownerFile), fmt.Appendf(nil, "%d %d\n", pid, start), 0o644)
}

// ownerAlive reports whether the process recorded in the run directory run
// still runs; known is false if the owner cannot be read.
func ownerAlive(run string) (alive, known bool) {
	data, err := os.ReadFile(filepath.Join(run, ownerFile))
	if err != nil {
		return false, false
	}
	fields := strings.Fields(string(data))
	if len(fields) != 2 {
		return false, false
	}
	pid, err1 := strconv.ParseUint(fields[0], 10, 32)
	start, err2 := strconv.ParseInt(fields[1], 10, 64)
	if err1 != nil || err2 != nil {
		return false, false
	}
	got, err := processStart(uint32(pid))
	return err == nil && got == start, true
}

// removeAbandonedRuns removes the run directories of root whose owning
// process has exited. Only plain directories named run-* directly in root
// are considered. Failures are reported and otherwise ignored.
func removeAbandonedRuns(root string) {
	entries, err := os.ReadDir(root)
	if err != nil {
		logf("list %s: %v", root, err)
		return
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), runPrefix) || entry.Type() != fs.ModeDir {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		alive, known := ownerAlive(dir)
		if alive {
			continue
		}
		if !known {
			fi, err := entry.Info()
			if err != nil || time.Since(fi.ModTime()) < orphanAge {
				continue
			}
		}
		logf("removing the abandoned run directory %s", dir)
		if err := os.RemoveAll(dir); err != nil {
			logf("remove %s: %v", dir, err)
		}
	}
}

// buildCago builds cmd/cago into exe.
func buildCago(ctx context.Context, exe string) error {
	repo, err := filepath.Abs("..")
	if err != nil {
		return err
	}
	start := time.Now()
	cmd := exec.CommandContext(ctx, "go", "build", "-o", exe, "./cmd/cago")
	cmd.Dir = repo
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go build ./cmd/cago: %w\n%s", err, out)
	}
	logf("built %s in %v", exe, time.Since(start).Round(time.Millisecond))
	return nil
}

// installQEMU installs the QEMU build in src as the bundled QEMU at dst,
// with hard links where possible and copies otherwise, and checks that it
// is the bundled build.
func installQEMU(ctx context.Context, src, dst string) error {
	if _, err := os.Stat(filepath.Join(src, "qemu-system-x86_64.exe")); err != nil {
		return fmt.Errorf("%s does not hold the bundled QEMU: %w", qemuEnv, err)
	}
	start := time.Now()
	linked, copied := 0, 0
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(target, 0o755)
		case !d.Type().IsRegular():
			return fmt.Errorf("%s is not a regular file", path)
		}
		wasLinked, err := linkOrCopy(path, target)
		if wasLinked {
			linked++
		} else {
			copied++
		}
		return err
	})
	if err != nil {
		return fmt.Errorf("install QEMU: %w", err)
	}
	logf("installed QEMU into %s (%d files linked, %d copied) in %v", dst, linked, copied, time.Since(start).Round(time.Millisecond))
	if err := qemu.Verify(ctx, dst); err != nil {
		return err
	}
	return nil
}

// linkOrCopy makes dst a hard link of src or, if that fails (another
// volume, for example), a copy. It reports whether it linked.
func linkOrCopy(src, dst string) (linked bool, err error) {
	if err := os.Link(src, dst); err == nil {
		return true, nil
	}
	in, err := os.Open(src)
	if err != nil {
		return false, err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return false, err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return false, err
	}
	return false, out.Close()
}

// installImage makes sure the cache directory holds the verified base image,
// downloading it if needed, and links it into the images directory of the
// run, under the name that image.Cache gives it there.
func installImage(ctx context.Context, cacheDir, imagesDir string, client *http.Client) error {
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return err
	}
	unlock, err := lockCache(ctx, filepath.Join(cacheDir, cacheLock))
	if err != nil {
		return err
	}
	defer unlock()
	start := time.Now()
	lastPercent := int64(-1)
	path, err := image.New(cacheDir, client).Ensure(ctx, baseImage, func(done, total int64) {
		if total <= 0 {
			return
		}
		if percent := done * 100 / total; percent/5 != lastPercent/5 {
			lastPercent = percent
			logf("downloading the base image: %d%% (%d of %d bytes)", percent, done, total)
		}
	})
	if err != nil {
		return fmt.Errorf("base image: %w", err)
	}
	logf("base image %s ready in %v", path, time.Since(start).Round(time.Millisecond))
	if err := os.MkdirAll(imagesDir, 0o755); err != nil {
		return err
	}
	_, err = linkOrCopy(path, filepath.Join(imagesDir, filepath.Base(path)))
	return err
}

// lockCache takes the lock file path, waiting while another run holds it.
func lockCache(ctx context.Context, path string) (unlock func() error, err error) {
	waiting := false
	for {
		unlock, err := platform.TryLock(path)
		if !errors.Is(err, platform.ErrLocked) {
			return unlock, err
		}
		if !waiting {
			logf("waiting for another run to release %s", path)
			waiting = true
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil, fmt.Errorf("lock %s: %w", path, ctx.Err())
		}
	}
}

// teardown stops every virtual machine of the run, checks that no process
// started by the run is left and removes the run directory unless
// -e2e.keep is given.
func (e *environment) teardown() error {
	ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	var errs []error
	infos, _, err := e.svc.List(ctx)
	if err != nil {
		errs = append(errs, err)
	}
	for _, info := range infos {
		if err := e.svc.Stop(ctx, info.Name); err != nil {
			errs = append(errs, err)
		}
	}
	if left := e.waitForNoLeftovers(); len(left) > 0 {
		for _, p := range left {
			if err := terminate(p.pid); err != nil {
				logf("%v", err)
			}
		}
		errs = append(errs, fmt.Errorf("processes left after the tests (terminated): %v", left))
		// Their files can be deleted once they have exited.
		_ = e.waitForNoLeftovers()
	}
	if *keep {
		logf("keeping the run directory %s (-e2e.keep)", e.run)
		return errors.Join(errs...)
	}
	var removeErr error
	poll(settleTimeout, func() bool {
		removeErr = os.RemoveAll(e.run)
		return removeErr == nil
	})
	if removeErr != nil {
		errs = append(errs, fmt.Errorf("remove the run directory: %w", removeErr))
	} else if _, err := os.Lstat(e.run); !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, fmt.Errorf("the run directory %s is still there: %v", e.run, err))
	}
	return errors.Join(errs...)
}

// waitForNoLeftovers waits up to settleTimeout until no process started by
// the run is left (see leftovers) and returns those still left. Processes
// that have just been asked to exit, and the console hosts of detached
// processes, may take a moment to go.
func (e *environment) waitForNoLeftovers() []process {
	var left []process
	poll(settleTimeout, func() bool {
		var err error
		left, err = leftovers(e.run)
		if err != nil {
			logf("%v", err)
			left = []process{{exe: err.Error()}}
			return false
		}
		return len(left) == 0
	})
	return left
}

// result is the outcome of a cago.exe command.
type result struct {
	code           int
	stdout, stderr string
}

// cago runs cago.exe with args in the host directory dir, with stdin as its
// standard input, the run directory as CAGO_HOME and English as its
// language, and waits at most timeout for it.
func (e *environment) cago(t *testing.T, dir, stdin string, timeout time.Duration, args ...string) result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, e.exe, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), homeEnv+"="+e.run, langEnv+"=en")
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = 10 * time.Second
	start := time.Now()
	err := cmd.Run()
	r := result{stdout: stdout.String(), stderr: stderr.String()}
	var exitErr *exec.ExitError
	switch {
	case ctx.Err() != nil:
		t.Fatalf("cago %q: no result after %v; stderr %q", args, timeout, r.stderr)
	case errors.As(err, &exitErr):
		r.code = exitErr.ExitCode()
	case err != nil:
		t.Fatalf("cago %q: %v", args, err)
	}
	t.Logf("cago %q: exit %d in %v; stdout %q; stderr %q", args, r.code, time.Since(start).Round(time.Millisecond), r.stdout, r.stderr)
	return r
}
