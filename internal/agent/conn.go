package agent

import (
	"context"
	"sync"
	"time"

	"github.com/CagoDev/cago/internal/api"
	"github.com/CagoDev/cago/internal/guestssh"
	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

// Probing of the agent's own SSH connection.
const (
	// keepaliveInterval is how often the connection is probed.
	keepaliveInterval = 15 * time.Second
	// keepaliveMisses is how many intervals may pass without a reply
	// before the connection is considered dead.
	keepaliveMisses = 3
	// probeTimeout bounds the wait for the reply to an explicit probe.
	probeTimeout = 10 * time.Second
	// keepaliveRequest is the global request that probes a connection, as
	// OpenSSH's ServerAliveInterval does. Any reply, also a refusal, shows
	// that the guest is there.
	keepaliveRequest = "keepalive@openssh.com"
)

// guestConn is the agent's own SSH connection to the guest, used for mounts.
type guestConn struct {
	*guestssh.Client

	mu   sync.Mutex
	last *probe // the latest probe
}

// probe is one keepalive request.
type probe struct {
	done chan struct{} // closed once the reply has arrived or the request failed
	err  error         // set before done is closed
}

// probe returns the outstanding probe of the connection, sending a new one
// if none is outstanding. The SSH library handles one global request at a
// time and waits for its reply while holding a lock, so a second request
// would only queue behind the first.
func (c *guestConn) probe() *probe {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last != nil {
		select {
		case <-c.last.done:
		default:
			return c.last
		}
	}
	p := &probe{done: make(chan struct{})}
	c.last = p
	go func() {
		// Without a reply, the request ends when the connection is closed.
		_, _, p.err = c.SSHClient().SendRequest(keepaliveRequest, true, nil)
		close(p.done)
	}()
	return p
}

// setClient makes client the agent's own SSH connection to the guest, until
// the connection drops, for example because the guest reboots, or stops
// answering. It returns the connection, or nil if the virtual machine is
// stopping or the agent is tearing down; then it closes client.
func (a *agent) setClient(client *guestssh.Client) *guestConn {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.tearingDown || (a.state != vm.Starting && a.state != vm.Running) {
		client.Close()
		return nil
	}
	c := &guestConn{Client: client}
	a.ssh = c
	closed := make(chan struct{})
	// teardown waits for watching only after beginTeardown, and Add happens
	// only before it, under a.mu.
	a.watching.Add(2)
	go func() {
		defer a.watching.Done()
		_ = client.SSHClient().Wait()
		close(closed)
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.ssh == c {
			a.ssh = nil
			a.log.Info("SSH connection to the guest dropped")
		}
	}()
	go func() {
		defer a.watching.Done()
		a.keepalive(c, closed)
	}()
	return c
}

// keepalive probes c every keepaliveInterval until it is closed, and closes
// it once it has not answered for keepaliveMisses intervals. Mounts on it
// then end, and the next mount connects again.
func (a *agent) keepalive(c *guestConn, closed <-chan struct{}) {
	ticker := time.NewTicker(keepaliveInterval)
	defer ticker.Stop()
	var last *probe
	missed := 0
	for {
		select {
		case <-closed:
			return
		case <-ticker.C:
		}
		if last != nil {
			select {
			case <-last.done:
				if last.err != nil {
					return // the connection is closed
				}
				missed = 0
			default:
				if missed++; missed >= keepaliveMisses {
					a.dropClient(c)
					return
				}
				continue
			}
		}
		last = c.probe()
	}
}

// alive reports whether c still answers: a probe is answered within
// probeTimeout.
func (a *agent) alive(c *guestConn) bool {
	p := c.probe()
	timer := time.NewTimer(probeTimeout)
	defer timer.Stop()
	select {
	case <-p.done:
		return p.err == nil
	case <-timer.C:
		return false
	}
}

// dropClient closes c, which no longer works, so that the next use of the
// agent's SSH connection connects again.
func (a *agent) dropClient(c *guestConn) {
	a.mu.Lock()
	if a.ssh == c {
		a.ssh = nil
	}
	a.mu.Unlock()
	c.Close()
	a.log.Warn("SSH connection to the guest does not answer; closed it")
}

// sshClient returns the agent's own SSH connection to the guest. If it has
// dropped while the virtual machine kept running, sshClient makes one
// attempt to connect again.
func (a *agent) sshClient(ctx context.Context) (*guestConn, error) {
	a.reconnect.Lock()
	defer a.reconnect.Unlock()
	a.mu.Lock()
	c := a.ssh
	a.mu.Unlock()
	if c != nil {
		return c, nil
	}
	if err := a.checkRunning(); err != nil {
		return nil, l10n.Wrap(err, msgConnectGuest, nil)
	}
	client, err := a.connect(ctx)
	if err != nil {
		return nil, l10n.Wrap(err, msgConnectGuest, nil)
	}
	if c = a.setClient(client); c == nil {
		return nil, l10n.Wrap(api.ErrNotRunning, msgConnectGuest, nil)
	}
	a.log.Info("SSH connection to the guest restored")
	return c, nil
}
