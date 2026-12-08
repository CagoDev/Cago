package agenttest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"time"
)

// Stop shuts the machine down as a real guest shuts down: the SSH server
// stops accepting connections, every program in the guest gets SIGTERM
// (commands end, an interactive shell ignores it), and after
// Config.ShutdownDelay the remaining connections drop and the machine
// exits; Wait then returns nil. Stop returns nil once the machine has
// exited, or ctx's error if ctx ends first; the shutdown goes on and a
// later Stop or Done reports its end. Stop returns nil at once when the
// machine has not been started or has already exited.
func (m *Machine) Stop(ctx context.Context) error {
	m.mu.Lock()
	state := m.state
	if state == stopping {
		m.rebooting = false // a Stop during a reboot ends the machine
	}
	m.mu.Unlock()
	if state == notStarted {
		return nil
	}
	m.shutdown(false)
	select {
	case <-m.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Crash makes a running machine exit unexpectedly with err, at once: guest
// connections drop, Done is closed and Wait returns an error wrapping err.
// It returns once the machine has exited. It does nothing if the machine is
// not running.
func (m *Machine) Crash(err error) {
	if err == nil {
		err = errors.New("crashed")
	}
	if m.exit(fmt.Errorf("agenttest: machine exited unexpectedly: %w", err)) {
		<-m.done
	}
}

// shutdown starts shutting a running machine down: for good, or to reboot.
// It does not wait.
func (m *Machine) shutdown(reboot bool) {
	m.mu.Lock()
	if m.state != running {
		m.mu.Unlock()
		return
	}
	m.state = stopping
	m.rebooting = reboot
	sessions := slices.Collect(maps.Keys(m.active))
	m.mu.Unlock()

	for _, s := range sessions {
		s.signal("TERM")
	}
	go func() {
		timer := time.NewTimer(m.cfg.ShutdownDelay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-m.done: // crashed meanwhile
			return
		}
		m.mu.Lock()
		reboot := m.rebooting
		m.mu.Unlock()
		if reboot {
			m.restart()
		} else {
			m.exit(nil)
		}
	}()
}

// restart ends the boot of a machine that is shutting down to reboot and
// boots it again: every connection drops, mounts and /tmp are gone, and SSH
// becomes reachable after Config.BootDelay. cloud-init does not run again.
func (m *Machine) restart() {
	m.mu.Lock()
	if m.state != stopping {
		m.mu.Unlock()
		return
	}
	conns := m.conns
	m.conns = make(map[net.Conn]struct{})
	cancel := m.cancel
	m.ctx, m.cancel = context.WithCancel(context.Background())
	m.boot(time.Now())
	if m.cloudInitAt.After(m.bootAt) {
		m.cloudInitAt = m.bootAt
	}
	m.state = running
	m.mu.Unlock()

	cancel()
	for c := range conns {
		c.Close()
	}
	m.fs.reboot()
}

// boot sets the times of a boot that starts at now. Callers hold m.mu.
func (m *Machine) boot(now time.Time) {
	m.networkAt = now.Add(m.cfg.BootDelay / 2)
	m.bootAt = now.Add(m.cfg.BootDelay)
}

// exit ends a running machine with err as the result of Wait, and reports
// whether it did. It does not wait for the guest's goroutines, so that guest
// programs can call it; Done is closed once they have ended.
func (m *Machine) exit(err error) bool {
	m.mu.Lock()
	if m.state != running && m.state != stopping {
		m.mu.Unlock()
		return false
	}
	m.state = exited
	m.exitErr = err
	conns := m.conns
	m.conns = nil
	m.mu.Unlock()

	m.cancel()
	for c := range conns {
		c.Close()
	}
	go func() {
		m.serving.Wait()
		close(m.done)
	}()
	return true
}
