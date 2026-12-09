package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/CagoDev/cago/internal/api"
	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/platform"
	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
)

// Timing of the interaction with agents.
const (
	// probeTimeout bounds connecting to an agent and getting its first
	// answer. An agent that does not answer within it counts as not
	// running.
	probeTimeout = 2 * time.Second
	// pollInterval is the pause between two attempts while waiting for an
	// agent to appear or to go away. While waiting for an agent to go away
	// the pause doubles up to maxPollInterval.
	pollInterval    = 100 * time.Millisecond
	maxPollInterval = 500 * time.Millisecond
	// launchTimeout bounds the wait for a launched agent to serve its
	// api.
	launchTimeout = 30 * time.Second
	// relaunchInterval is how long a launched agent may take to take its
	// lock. An agent that has not taken it by then has exited, for example
	// because the previous one still held the lock, and is launched again,
	// up to maxLaunches times in all. An agent that holds its lock is never
	// launched again, however long it takes to serve.
	relaunchInterval = 2 * time.Second
	maxLaunches      = 3
	// exitTimeout bounds the wait for an agent to go away: for its stop to
	// complete and for the agent to exit and release its lock. A stop takes
	// the agent about 95 seconds at most (hooks.md §8): 15 for the pre-stop
	// hooks, 60 for the virtual machine to shut down (the default
	// StopTimeout), 15 for the post-stop hooks and 5 to shut down its api
	// server, plus a few seconds for ending the hooks and collecting their
	// output. Two minutes leave a margin for the agent to exit.
	exitTimeout = 2 * time.Minute
)

// client returns an api client for the agent of the virtual machine called
// name.
func (s *Service) client(name vm.Name) *api.Client {
	return api.NewClient(func(ctx context.Context) (net.Conn, error) {
		return s.cfg.DialAgent(ctx, name)
	})
}

// status asks the agent of the virtual machine called name for its status.
// ok is false if no agent answers within probeTimeout.
func (s *Service) status(ctx context.Context, name vm.Name) (st api.Status, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	st, err := s.client(name).Status(ctx)
	return st, err == nil
}

// subscribe subscribes to the events of the agent of the virtual machine
// called name. Establishing the subscription is bounded by probeTimeout;
// it then lasts until ctx ends or stop is called.
func (s *Service) subscribe(ctx context.Context, name vm.Name) (sub *api.Subscription, stop context.CancelFunc, err error) {
	ctx, cancel := context.WithCancel(ctx)
	timer := time.AfterFunc(probeTimeout, cancel)
	sub, err = s.client(name).Events(ctx)
	if !timer.Stop() && err == nil {
		err = fmt.Errorf("subscribe to events: no answer within %v", probeTimeout)
	}
	if err != nil {
		cancel()
		return nil, nil, err
	}
	return sub, cancel, nil
}

// lockPath returns the path of the lock that the agent of the virtual
// machine called name holds while it runs, store.VMPaths.Lock, creating its
// directory if needed.
func (s *Service) lockPath(name vm.Name) (string, error) {
	path := s.cfg.Store.VMPaths(name).Lock
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	return path, nil
}

// startLockPath returns the path of the lock that a client holds while it
// launches the agent of the virtual machine called name, so that clients
// starting it at the same time launch one agent: the agent's lock file
// with the extension .start.lock instead of .lock.
func (s *Service) startLockPath(name vm.Name) (string, error) {
	path, err := s.lockPath(name)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(path, filepath.Ext(path)) + ".start.lock", nil
}

// sleep waits for d or until ctx ends.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Start starts the virtual machine called name and returns once it is
// running. progress, if not nil, is called with the stages of the boot.
//
// If the virtual machine is running already, Start returns at once; if it
// is starting, Start waits for that start. Clients that start it at the
// same time launch one agent between them. An agent that is on its way
// out, after a stop or a failure, and an operation that holds the agent's
// lock, such as Create, are waited for (at most two minutes). If the
// virtual machine is deleted meanwhile, the error wraps ErrNotFound. If the
// start fails, the error carries the reason recorded by the agent.
func (s *Service) Start(ctx context.Context, name vm.Name, progress func(vm.Progress)) error {
	progress = monotonic(progress)
	if _, err := s.cfg.Store.Load(name); err != nil {
		return err
	}
	deadline := time.Now().Add(exitTimeout)
	for pause := pollInterval; ; pause = min(2*pause, maxPollInterval) {
		if st, ok := s.status(ctx, name); ok {
			switch st.State {
			case vm.Running:
				return nil
			case vm.Starting:
				if sub, stop, err := s.subscribe(ctx, name); err == nil {
					defer stop()
					return s.follow(ctx, name, sub, progress)
				}
			}
		}
		sub, stop, err := s.tryLaunch(ctx, name, progress)
		if err != nil {
			return err
		}
		if sub != nil {
			defer stop()
			return s.follow(ctx, name, sub, progress)
		}
		if !time.Now().Before(deadline) {
			return failed(msgStartFailed, name, after(msgLockStillHeld, exitTimeout, nil))
		}
		if err := sleep(ctx, pause); err != nil {
			return err
		}
	}
}

// tryLaunch launches the agent of the virtual machine called name and
// returns a subscription to it once it serves, unless another client is
// launching one or an agent holds the lock; then it returns no
// subscription and no error.
func (s *Service) tryLaunch(ctx context.Context, name vm.Name, progress func(vm.Progress)) (*api.Subscription, context.CancelFunc, error) {
	path, err := s.startLockPath(name)
	if err != nil {
		return nil, nil, failed(msgStartFailed, name, err)
	}
	unlock, err := platform.TryLock(path)
	if errors.Is(err, platform.ErrLocked) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, failed(msgStartFailed, name, err)
	}
	defer unlock()
	if gone, err := s.agentGone(name); err != nil || !gone {
		if err != nil {
			err = failed(msgStartFailed, name, err)
		}
		return nil, nil, err
	}
	return s.launch(ctx, name, progress)
}

// launch launches the agent of the virtual machine called name and returns
// a subscription to it once it serves, within launchTimeout. An agent that
// exits without serving is launched again (see relaunchInterval). The
// caller holds the start lock and has made sure that no agent runs.
func (s *Service) launch(ctx context.Context, name vm.Name, progress func(vm.Progress)) (*api.Subscription, context.CancelFunc, error) {
	before := s.stateMark(name)
	deadline := time.Now().Add(launchTimeout)
	progress(vm.Progress{Stage: vm.StageStartingVM})
	launches := 0
	var launched time.Time
	for {
		relaunch := launches == 0
		if !relaunch && time.Since(launched) >= relaunchInterval {
			gone, err := s.agentGone(name)
			if err != nil {
				return nil, nil, failed(msgStartFailed, name, err)
			}
			relaunch = gone
		}
		if relaunch {
			if launches == maxLaunches {
				return nil, nil, failed(msgStartFailed, name, l10n.NewError(msgAgentExited, l10n.Data{"Count": strconv.Itoa(launches)}))
			}
			// The virtual machine may have been deleted meanwhile.
			if _, err := s.cfg.Store.Load(name); err != nil {
				return nil, nil, err
			}
			if err := s.cfg.LaunchAgent(ctx, name); err != nil && !errors.Is(err, platform.ErrLocked) {
				return nil, nil, failed(msgStartFailed, name, l10n.Wrap(err, msgLaunchAgentFailed, nil))
			}
			launches++
			launched = time.Now()
		}
		sub, stop, err := s.subscribe(ctx, name)
		if err == nil {
			return sub, stop, nil
		}
		// An agent that failed at once may be gone before it could be
		// reached; it has recorded why.
		if mark := s.stateMark(name); mark.differs(before) && mark.state.State == vm.Stopped {
			return nil, nil, s.startFailure(name, nil, nil)
		}
		if !time.Now().Before(deadline) {
			return nil, nil, failed(msgStartFailed, name, after(msgAgentNoResponse, launchTimeout, err))
		}
		if err := sleep(ctx, pollInterval); err != nil {
			return nil, nil, err
		}
	}
}

// monotonic returns a progress callback that passes on to progress, if not
// nil, only stages later than those passed on before, so that a stage the
// start reports itself and the agent reports again is seen once. Stages
// that an agent reported before it could be reached are not seen, so the
// start reports the first stage itself.
//
// vm.StageRunningHooks is reported once for every hook (hooks.md §6): after
// it, a report of the same stage is passed on too if it names another hook
// than the last one passed on. Hook names are unique, so each hook is seen
// once.
func monotonic(progress func(vm.Progress)) func(vm.Progress) {
	var last vm.Progress
	return func(p vm.Progress) {
		nextHook := p.Stage == vm.StageRunningHooks && last.Stage == vm.StageRunningHooks && p.Hook != last.Hook
		if p.Stage <= last.Stage && !nextHook {
			return
		}
		last = p
		if progress != nil {
			progress(p)
		}
	}
}

// follow forwards the boot progress of sub to progress until the virtual
// machine is running, and returns why it is not if the agent ends the
// stream first.
func (s *Service) follow(ctx context.Context, name vm.Name, sub *api.Subscription, progress func(vm.Progress)) error {
	if sub.State() == vm.Running {
		return nil
	}
	var failure error
	for ev := range sub.Events() {
		switch ev := ev.(type) {
		case vm.Progress:
			progress(ev)
		case vm.StateChanged:
			if ev.To == vm.Running {
				return nil
			}
			if ev.Err != nil {
				failure = ev.Err
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.startFailure(name, failure, sub.Err())
}

// startFailure returns the error of a start that ended without the virtual
// machine running: the failure recorded by the agent, else failure (the
// error of the last state change seen, or nil), else streamErr.
func (s *Service) startFailure(name vm.Name, failure, streamErr error) error {
	if st, err := s.cfg.Store.LoadState(name); err == nil && st.Err != nil {
		failure = st.Err
	}
	switch {
	case failure != nil:
		return failed(msgStartFailed, name, failure)
	case streamErr != nil:
		return failed(msgStartFailed, name, streamErr)
	}
	return failed(msgStartFailed, name, l10n.NewError(msgStoppedBeforeReady, nil))
}

// stateMark identifies a version of the recorded runtime state, so that a
// change by a new agent can be noticed even if the state reads the same.
type stateMark struct {
	state   store.State
	modTime time.Time
}

// stateMark returns the current version of the runtime state of the
// virtual machine called name.
func (s *Service) stateMark(name vm.Name) stateMark {
	var m stateMark
	m.state, _ = s.cfg.Store.LoadState(name)
	if fi, err := os.Stat(s.cfg.Store.VMPaths(name).State); err == nil {
		m.modTime = fi.ModTime()
	}
	return m
}

// differs reports whether m and o are different versions. The recorded
// failures are compared by their text: each load restores a new error.
func (m stateMark) differs(o stateMark) bool {
	return m.state.State != o.state.State || m.state.PID != o.state.PID ||
		errText(m.state.Err) != errText(o.state.Err) || !m.modTime.Equal(o.modTime)
}

// errText returns the message of err, or "" if err is nil.
func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// Stop stops the virtual machine called name and returns once it has
// stopped, or once its agent has gone away. A virtual machine without an
// agent is stopped already; an agent that cannot be reached yet, for
// example one that is still starting up, is retried. Stop waits at most
// two minutes, the longest an agent takes to stop (see exitTimeout).
func (s *Service) Stop(ctx context.Context, name vm.Name) error {
	if _, err := s.cfg.Store.Load(name); errors.Is(err, ErrNotFound) {
		return err
	}
	return s.stop(ctx, name)
}

// stop is Stop without the check that the virtual machine exists.
func (s *Service) stop(parent context.Context, name vm.Name) error {
	ctx, cancel := context.WithTimeout(parent, exitTimeout)
	defer cancel()
	for pause := pollInterval; ; pause = min(2*pause, maxPollInterval) {
		// Subscribing first makes sure that the end of the stop is not
		// missed.
		if sub, stopSub, err := s.subscribe(ctx, name); err == nil {
			stopped := s.stopAgent(ctx, name, sub)
			stopSub()
			if stopped {
				return nil
			}
		}
		// Only an agent that holds the lock can be running.
		free, err := s.agentGone(name)
		if err != nil {
			return failed(msgStopFailed, name, err)
		}
		if free {
			return nil
		}
		if err := sleep(ctx, pause); err != nil {
			if parent.Err() != nil {
				return parent.Err()
			}
			return failed(msgStopFailed, name, after(msgStillRunning, exitTimeout, nil))
		}
	}
}

// stopAgent asks the agent behind sub to stop and reports whether it has
// stopped: it reported the virtual machine stopped or ended the stream, as
// it does when it exits.
func (s *Service) stopAgent(ctx context.Context, name vm.Name, sub *api.Subscription) bool {
	if sub.State() == vm.Stopped {
		return true // exiting already
	}
	if err := s.client(name).Stop(ctx); err != nil {
		return false
	}
	for ev := range sub.Events() {
		if sc, ok := ev.(vm.StateChanged); ok && sc.To == vm.Stopped {
			return true
		}
	}
	return ctx.Err() == nil
}

// agentGone reports whether no agent of the virtual machine called name
// runs: none holds its lock.
func (s *Service) agentGone(name vm.Name) (bool, error) {
	path, err := s.lockPath(name)
	if err != nil {
		return false, err
	}
	unlock, err := platform.TryLock(path)
	if errors.Is(err, platform.ErrLocked) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, unlock()
}

// Delete deletes the virtual machine called name, with its disk. A running
// virtual machine is stopped first. To make sure that no agent uses the
// files any more, Delete takes the agent's lock while it deletes them,
// waiting at most two minutes for an exiting agent to release it.
func (s *Service) Delete(ctx context.Context, name vm.Name) (err error) {
	if err := s.stop(ctx, name); err != nil {
		return err
	}
	unlock, err := s.lockVM(ctx, name)
	if err != nil {
		return failed(msgDeleteFailed, name, err)
	}
	defer func() { err = errors.Join(err, unlock()) }()
	return s.cfg.Store.Delete(name)
}

// lockVM takes the lock of the agent of the virtual machine called name,
// waiting at most exitTimeout for an agent to release it.
func (s *Service) lockVM(ctx context.Context, name vm.Name) (unlock func() error, err error) {
	path, err := s.lockPath(name)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(exitTimeout)
	for pause := pollInterval; ; pause = min(2*pause, maxPollInterval) {
		unlock, err := platform.TryLock(path)
		if err == nil || !errors.Is(err, platform.ErrLocked) {
			return unlock, err
		}
		if !time.Now().Before(deadline) {
			return nil, after(msgAgentStillRunning, exitTimeout, err)
		}
		if err := sleep(ctx, pause); err != nil {
			return nil, err
		}
	}
}

// Watch subscribes to the events of the virtual machine called name. It
// returns the current state together with a channel of the events that
// follow it, for example state changes and boot progress. The channel is
// closed when the agent exits, after the virtual machine has stopped, and
// when ctx ends; the caller must cancel ctx or drain the channel. A caller
// that does not keep up loses its subscription (the channel is closed) and
// may watch again.
//
// If the virtual machine has no agent, Watch returns an error wrapping
// ErrNotRunning: a stopped virtual machine has no events until it is
// started.
func (s *Service) Watch(ctx context.Context, name vm.Name) (vm.State, <-chan vm.Event, error) {
	sub, stop, err := s.subscribe(ctx, name)
	if err != nil {
		return vm.Stopped, nil, fmt.Errorf("watch %s: %w: %w", name, ErrNotRunning, err)
	}
	// Forwarding lets the subscription be released as soon as the stream
	// ends, not only when ctx does.
	events := make(chan vm.Event)
	go func() {
		defer close(events)
		defer stop()
		for ev := range sub.Events() {
			select {
			case events <- ev:
			case <-ctx.Done():
				return
			}
		}
	}()
	return sub.State(), events, nil
}
