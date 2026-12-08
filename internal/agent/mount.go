package agent

import (
	"context"
	"errors"
	"time"

	"github.com/CagoDev/cago/internal/api"
	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/mount"
	"github.com/CagoDev/cago/internal/vm"
)

// mountCall is a mount being started. Requests for directories it covers
// wait for it instead of starting mounts of their own.
type mountCall struct {
	done chan struct{} // closed once the mount is ready or has failed
	err  error         // why it failed; set before done is closed
}

// EnsureMount implements api.Backend. A directory inside one that is
// mounted, or being mounted, already is reached through that mount
// (architecture §2.4); otherwise hostDir is mounted at vm.GuestPath(hostDir)
// until the virtual machine stops or the mount ends by itself. Concurrent
// requests for the same directory share one mount.
func (a *agent) EnsureMount(ctx context.Context, hostDir string) (string, error) {
	// A request that waited for the mount of an enclosing directory tries
	// once more on its own if that mount fails.
	for attempt := 0; ; attempt++ {
		guestDir, call, root, err := a.findOrStartMount(hostDir)
		if err != nil {
			return "", mountErr(hostDir, err)
		}
		if call != nil {
			select {
			case <-call.done:
			case <-ctx.Done():
				// The mount goes on for the other requests and later ones.
				return "", ctx.Err()
			}
			err = call.err
		}
		if err != nil {
			// The directory may be reachable through a mount that started
			// meanwhile, for example one of an enclosing directory, which
			// is also why the mount inside it failed.
			if dir, ok := a.activeMount(hostDir); ok {
				guestDir, err = dir, nil
			}
		}
		// An error that says that the virtual machine is not running
		// already is kept; any other one is given as what ended the mount.
		var cause error
		if !errors.Is(err, api.ErrNotRunning) {
			cause = err
		}
		if runErr := a.checkRunningBecause(cause); runErr != nil {
			// Teardown has begun: whatever the mount did, it is over.
			if cause != nil || err == nil {
				err = runErr
			}
			return "", mountErr(hostDir, err)
		}
		if err == nil {
			return guestDir, nil
		}
		if attempt > 0 || sameDir(root, hostDir) {
			return "", mountErr(hostDir, err)
		}
	}
}

// mountErr returns the error of a request to mount hostDir that failed
// because of err.
func mountErr(hostDir string, err error) error {
	return l10n.Wrap(err, msgMount, l10n.Data{"Dir": hostDir})
}

// sameDir reports whether the host paths a and b name the same directory,
// as far as mounts are concerned: each contains the other.
func sameDir(a, b string) bool {
	_, _, ab := vm.ContainingMount([]string{a}, b)
	_, _, ba := vm.ContainingMount([]string{b}, a)
	return ab && ba
}

// activeMount returns the guest path of hostDir if a mount that has not
// ended contains it.
func (a *agent) activeMount(hostDir string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, guestDir, ok := vm.ContainingMount(a.activeRootsLocked(), hostDir)
	return guestDir, ok
}

// activeRootsLocked returns the host directories of the mounts that have
// not ended. a.mu must be held.
func (a *agent) activeRootsLocked() []string {
	roots := make([]string, 0, len(a.mounts))
	for root, m := range a.mounts {
		select {
		case <-m.Done():
			// Ended; the goroutine of the mount is about to remove it.
		default:
			roots = append(roots, root)
		}
	}
	return roots
}

// findOrStartMount returns the guest path of hostDir and, if that is not
// mounted yet, the call that is mounting it, starting one if needed, and the
// host directory that call mounts.
func (a *agent) findOrStartMount(hostDir string) (guestDir string, call *mountCall, root string, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkRunningLocked(); err != nil {
		return "", nil, "", err
	}
	roots := a.activeRootsLocked()
	for root := range a.pending {
		roots = append(roots, root)
	}
	if root, guestDir, ok := vm.ContainingMount(roots, hostDir); ok {
		return guestDir, a.pending[root], root, nil
	}
	guestDir, err = vm.GuestPath(hostDir)
	if err != nil {
		return "", nil, "", err
	}
	call = &mountCall{done: make(chan struct{})}
	a.pending[hostDir] = call
	// Mounts start only while running and not tearing down, under a.mu, and
	// teardown waits for them only after beginTeardown, so Add never races
	// with Wait.
	a.mounting.Add(1)
	go func() {
		defer a.mounting.Done()
		a.mount(call, hostDir, guestDir)
	}()
	return guestDir, call, hostDir, nil
}

// abandonStart gives up a mount start that has run out of time and whose
// context has been cancelled; wait waits until the start has returned and
// what it started has ended. A start blocked on a connection that no longer
// answers does not notice the cancellation, nor does one stuck for another
// reason; closing the connection is then all that is left. Either way, the
// start is waited for in the background, so that the requests for its
// directory get their answer now.
func (a *agent) abandonStart(c *guestConn, wait func()) {
	returned := make(chan struct{})
	// The caller is a mount goroutine, so mounting is above zero: Add does
	// not race with teardown's Wait.
	a.mounting.Add(1)
	go func() {
		defer a.mounting.Done()
		wait()
		close(returned)
	}()
	if !a.alive(c) {
		a.dropClient(c)
		return
	}
	grace := time.NewTimer(probeTimeout)
	defer grace.Stop()
	select {
	case <-returned:
	case <-grace.C:
		a.dropClient(c)
	}
}

// mountStartTimeout bounds the start of one mount, so that a start that
// hangs does not hold up the requests for its directory tree.
const mountStartTimeout = 30 * time.Second

// mount mounts hostDir at guestDir for call, records the mount while it
// lasts and removes it once it has ended.
func (a *agent) mount(call *mountCall, hostDir, guestDir string) {
	m, stop, err := a.startMount(hostDir, guestDir)
	a.mu.Lock()
	delete(a.pending, hostDir)
	if err == nil {
		a.mounts[hostDir] = m
	}
	call.err = err
	close(call.done)
	a.mu.Unlock()
	if err != nil {
		a.log.Warn("mount failed", "hostDir", hostDir, "guestDir", guestDir, "err", err)
		return
	}
	defer stop()
	a.log.Info("mounted", "hostDir", hostDir, "guestDir", guestDir)

	<-m.Done()
	a.mu.Lock()
	if a.mounts[hostDir] == m {
		delete(a.mounts, hostDir)
	}
	a.mu.Unlock()
	a.log.Info("mount ended", "hostDir", hostDir, "guestDir", guestDir, "err", m.Err())
}

// startMount starts a mount of hostDir at guestDir over the agent's SSH
// connection, within mountStartTimeout. The mount lasts until stop is
// called or teardown cancels every mount.
// If the attempt fails because the connection no longer works, startMount
// tries once more over a fresh connection.
func (a *agent) startMount(hostDir, guestDir string) (m *mount.Mount, stop context.CancelFunc, err error) {
	for attempt := 0; ; attempt++ {
		client, err := a.sshClient(a.mountCtx)
		if err != nil {
			return nil, nil, err
		}
		m, stop, err := a.tryMount(client, hostDir, guestDir)
		if err == nil || attempt > 0 || a.mountCtx.Err() != nil {
			return m, stop, err
		}
		a.mu.Lock()
		current := a.ssh == client
		a.mu.Unlock()
		if current && a.alive(client) {
			return nil, nil, err // the connection works: the mount failed
		}
		if current {
			a.dropClient(client)
		}
		a.log.Info("retrying the mount over a new SSH connection", "hostDir", hostDir, "err", err)
	}
}

// tryMount makes one attempt to start a mount over client.
func (a *agent) tryMount(client *guestConn, hostDir, guestDir string) (*mount.Mount, context.CancelFunc, error) {
	ctx, cancel := context.WithCancel(a.mountCtx)
	type result struct {
		m   *mount.Mount
		err error
	}
	started := make(chan result, 1)
	go func() {
		m, err := a.cfg.startMount(ctx, client.SSHClient(), hostDir, guestDir)
		started <- result{m, err}
	}()
	timer := time.NewTimer(mountStartTimeout)
	defer timer.Stop()
	var r result
	select {
	case r = <-started:
	case <-a.mountCtx.Done():
		// Teardown: the start ends with its context, unless it is stuck.
		cancel()
		a.abandonStart(client, func() {
			if r := <-started; r.err == nil {
				<-r.m.Done()
			}
		})
		r = result{err: a.mountCtx.Err()}
	case <-timer.C:
		cancel()
		a.abandonStart(client, func() {
			if r := <-started; r.err == nil {
				<-r.m.Done() // ends, since its context is cancelled
			}
		})
		r = result{err: l10n.NewError(msgMountNotReady, l10n.Data{"Timeout": mountStartTimeout.String()})}
	}
	if r.err != nil {
		cancel()
		return nil, nil, r.err
	}
	return r.m, cancel, nil
}
