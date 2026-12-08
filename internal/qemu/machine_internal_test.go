package qemu

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CagoDev/cago/internal/netstack"
)

// fakeProcess simulates the QEMU process of a Machine: it exits when the
// test says so or when it is killed.
type fakeProcess struct {
	m      *Machine
	kills  atomic.Int32
	once   sync.Once
	onExit func() // if not nil, called when the process exits
}

// exit makes the process exit with err, as reported by exec.Cmd.Wait.
func (p *fakeProcess) exit(err error) {
	p.once.Do(func() {
		if p.onExit != nil {
			p.onExit()
		}
		go p.m.exited(err)
	})
}

func (p *fakeProcess) kill() error {
	p.kills.Add(1)
	p.exit(errors.New("exit status 1"))
	return nil
}

// runningMachine returns a Machine in the state that Start leaves it in,
// with QMP served by srv and its process simulated by p. It has no network.
func runningMachine(t *testing.T) (*Machine, *fakeQMP, *fakeProcess) {
	t.Helper()
	m := New(Config{ErrorLog: `C:\cago\data\work\logs\qemu.log`})
	c, srv := connectQMP(t)
	p := &fakeProcess{m: m}
	m.started = true
	m.qmp = c
	m.kill = p.kill
	t.Cleanup(func() {
		p.exit(nil)
		<-m.Done()
	})
	return m, srv, p
}

// startingMachine is a Machine whose (simulated) QEMU process has just
// been started: run and connect are given qmpConn and netLn, as Start gives
// them the process's standard input and output and the network listener.
type startingMachine struct {
	m       *Machine
	p       *fakeProcess
	netLn   *pipeListener
	qmpConn net.Conn // the machine's end of QMP
	qmp     *fakeQMP // QEMU's end of QMP
}

// newStartingMachine returns a starting machine. With withNetwork it has a
// real network; such tests cannot run in a synctest bubble, because the
// network stack uses mutexes and timers of its own (see the netstack tests).
func newStartingMachine(t *testing.T, withNetwork bool) *startingMachine {
	t.Helper()
	m := New(Config{ErrorLog: `C:\cago\data\work\logs\qemu.log`})
	if withNetwork {
		network, err := netstack.New(netstack.Options{})
		if err != nil {
			t.Fatalf("netstack.New: %v", err)
		}
		m.network = network
	}
	p := &fakeProcess{m: m}
	netLn := newPipeListener()
	m.started = true
	m.starting = true
	m.kill = p.kill
	m.pid = qemuPID
	m.peerPID = netLn.peerPID
	qmpConn, qemuEnd := net.Pipe()
	t.Cleanup(func() {
		p.exit(nil)
		<-m.Done()
		_ = qmpConn.Close()
	})
	return &startingMachine{m: m, p: p, netLn: netLn, qmpConn: qmpConn, qmp: fakeQMPOn(t, qemuEnd)}
}

// dialNetwork connects QEMU's network card as QEMU does.
func (s *startingMachine) dialNetwork(ctx context.Context, t *testing.T) bool {
	t.Helper()
	conn, err := s.netLn.dial(ctx)
	if err != nil {
		t.Errorf("dial network: %v", err)
		return false
	}
	t.Cleanup(func() { _ = conn.Close() })
	return true
}

func TestConnectRecordsAccelerator(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s := newStartingMachine(t, true)
	go func() {
		s.qmp.negotiate()
		if !s.dialNetwork(ctx, t) {
			return
		}
		req := s.qmp.recv()
		if req.Execute != "query-accelerators" {
			t.Errorf("command %q, want query-accelerators", req.Execute)
		}
		s.qmp.reply(req, `{"enabled": "tcg", "present": ["qtest", "tcg", "whpx"]}`)
	}()
	if err := s.m.connect(ctx, s.netLn, s.qmpConn); err != nil {
		t.Fatalf("connect: %v", err)
	}
	if got := s.m.Accelerator(); got != "tcg" {
		t.Errorf("Accelerator() = %q, want tcg", got)
	}
}

func TestConnectWithoutAcceleratorQuery(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s := newStartingMachine(t, true)
	go func() {
		s.qmp.negotiate()
		if !s.dialNetwork(ctx, t) {
			return
		}
		req := s.qmp.recv()
		s.qmp.send(`{"error": {"class": "CommandNotFound", "desc": "The command query-accelerators has not been found"}, "id": ` + string(req.ID) + `}`)
	}()
	if err := s.m.connect(ctx, s.netLn, s.qmpConn); err != nil {
		t.Fatalf("connect: %v", err)
	}
	if got := s.m.Accelerator(); got != "" {
		t.Errorf("Accelerator() = %q, want \"\"", got)
	}
}

func TestConnectEndsWhenQEMUExits(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStartingMachine(t, false)
		// QEMU exits before it sends the greeting.
		s.p.exit(errors.New("exit status 1"))
		if err := s.m.connect(t.Context(), s.netLn, s.qmpConn); !errors.Is(err, errExited) {
			t.Errorf("connect error %v, want %v", err, errExited)
		}
	})
}

func TestConnectDoesNotServeNetworkAfterQEMUExited(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// QEMU connects its network card and exits right away, before the
		// connection is served: the machine is cleaned up by then, so the
		// connection must be closed rather than served. (The machine has no
		// network, so serving it would crash the test.)
		s := newStartingMachine(t, false)
		lookup := s.m.peerPID
		s.m.peerPID = func(c net.Conn) (int, error) {
			s.p.exit(nil)
			<-s.m.Done()
			return lookup(c)
		}
		qemuNet := make(chan net.Conn, 1)
		go func() {
			s.qmp.negotiate()
			if c, err := s.netLn.dial(t.Context()); err == nil {
				qemuNet <- c
			}
			close(qemuNet)
		}()
		if err := s.m.connect(t.Context(), s.netLn, s.qmpConn); !errors.Is(err, errExited) {
			t.Errorf("connect error %v, want %v", err, errExited)
		}
		if c, ok := <-qemuNet; ok {
			if !isClosed(c) {
				t.Error("QEMU's network connection is still open")
			}
			_ = c.Close()
		}
	})
}

func TestConnectEndsWithContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStartingMachine(t, false)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := s.m.connect(ctx, s.netLn, s.qmpConn); !errors.Is(err, context.Canceled) {
			t.Errorf("connect error %v, want %v", err, context.Canceled)
		}
		if c, err := s.netLn.dial(t.Context()); err == nil {
			_ = c.Close()
			t.Error("network listener still accepts connections")
		}
	})
}

func TestStopWhileStarting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStartingMachine(t, false)
		result := make(chan error, 1)
		go func() { result <- s.m.run(t.Context(), s.netLn, s.qmpConn) }() // QEMU never greets
		if err := s.m.Stop(t.Context()); err != nil {
			t.Errorf("Stop: %v", err)
		}
		if err := <-result; err == nil {
			t.Error("start succeeded after Stop, want an error")
		}
		if n := s.p.kills.Load(); n != 1 {
			t.Errorf("QEMU killed %d times, want 1", n)
		}
		if err := s.m.Wait(); err != nil {
			t.Errorf("Wait: %v", err)
		}
	})
}

func TestStartGivesUpWithoutQMPGreeting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStartingMachine(t, false) // QEMU hangs before it greets
		begin := time.Now()
		err := s.m.run(t.Context(), s.netLn, s.qmpConn)
		if err == nil || !strings.Contains(err.Error(), "QMP") {
			t.Errorf("start error %v, want one that names QMP", err)
		}
		if waited := time.Since(begin); waited != startTimeout {
			t.Errorf("start gave up after %v, want %v", waited, startTimeout)
		}
		if n := s.p.kills.Load(); n != 1 {
			t.Errorf("QEMU killed %d times, want 1", n)
		}
	})
}

// stubbornConn is a connection whose Close does not interrupt a pending
// Read, as happens at times with pipes on Windows: only the other end
// closing does.
type stubbornConn struct{ net.Conn }

func (stubbornConn) Close() error { return nil }

func TestStartGivesUpOnQEMUWhoseOutputCannotBeInterrupted(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// The start must kill QEMU when it gives up: that closes QEMU's
		// end of the pipe and so ends the wait for the greeting.
		s := newStartingMachine(t, false) // QEMU hangs before it greets
		s.p.onExit = func() { _ = s.qmp.conn.Close() }
		err := s.m.run(t.Context(), s.netLn, stubbornConn{s.qmpConn})
		if err == nil || !strings.Contains(err.Error(), "QMP") {
			t.Errorf("start error %v, want one that names QMP", err)
		}
		if n := s.p.kills.Load(); n != 1 {
			t.Errorf("QEMU killed %d times, want 1", n)
		}
	})
}

func TestStartGivesUpWithoutNetworkConnection(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStartingMachine(t, false)
		go s.qmp.negotiate() // but QEMU never connects its network card
		begin := time.Now()
		err := s.m.run(t.Context(), s.netLn, s.qmpConn)
		if err == nil || !strings.Contains(err.Error(), "network") {
			t.Errorf("start error %v, want one that names the network", err)
		}
		if waited := time.Since(begin); waited != startTimeout {
			t.Errorf("start gave up after %v, want %v", waited, startTimeout)
		}
		if n := s.p.kills.Load(); n != 1 {
			t.Errorf("QEMU killed %d times, want 1", n)
		}
	})
}

func TestExitDuringStartIsReportedByStartAndWait(t *testing.T) {
	t.Parallel()
	for _, status := range []error{nil, errors.New("exit status 1")} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				// Even exit status 0 is a failure while starting.
				s := newStartingMachine(t, false)
				s.p.exit(status) // before the QMP greeting
				err := s.m.run(t.Context(), s.netLn, s.qmpConn)
				if !errors.Is(err, errExited) {
					t.Fatalf("start error %v, want %v", err, errExited)
				}
				if werr := s.m.Wait(); werr != err {
					t.Errorf("Wait error %v, want the start error %v", werr, err)
				}
			})
		})
	}
}

func TestStartFailureIsReportedByWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStartingMachine(t, false)
		go s.qmp.send("not QMP")
		err := s.m.run(t.Context(), s.netLn, s.qmpConn)
		if err == nil {
			t.Fatal("start succeeded, want an error")
		}
		if n := s.p.kills.Load(); n != 1 {
			t.Errorf("QEMU killed %d times, want 1", n)
		}
		if werr := s.m.Wait(); !errors.Is(werr, err) {
			t.Errorf("Wait error %v, want the start error %v", werr, err)
		}
	})
}

func TestStartSucceeds(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s := newStartingMachine(t, true)
	go func() {
		s.qmp.negotiate()
		if s.dialNetwork(ctx, t) {
			s.qmp.reply(s.qmp.recv(), `{"enabled": "whpx", "present": ["tcg", "whpx"]}`)
		}
	}()
	if err := s.m.run(ctx, s.netLn, s.qmpConn); err != nil {
		t.Fatalf("start: %v", err)
	}
	if n := s.p.kills.Load(); n != 0 {
		t.Errorf("QEMU killed %d times, want 0", n)
	}
	select {
	case <-s.m.Done():
		t.Error("machine done after a successful start")
	default:
	}
}

func TestStartIgnoresOtherProcessesOnNetworkPort(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s := newStartingMachine(t, true)
	go func() {
		s.qmp.negotiate()
		intruder, err := s.netLn.dialAs(ctx, intruderPID)
		if err != nil {
			t.Errorf("intruder dial: %v", err)
			return
		}
		defer intruder.Close()
		if !s.dialNetwork(ctx, t) {
			return
		}
		s.qmp.reply(s.qmp.recv(), `{"enabled": "whpx", "present": ["tcg", "whpx"]}`)
		if !isClosed(intruder) {
			t.Error("the intruder's connection is still open")
		}
	}()
	if err := s.m.run(ctx, s.netLn, s.qmpConn); err != nil {
		t.Fatalf("start: %v", err)
	}
}

func TestDialGuestNeedsRunningMachine(t *testing.T) {
	t.Parallel()
	if conn, err := New(Config{}).DialGuest(t.Context(), 22); err == nil {
		_ = conn.Close()
		t.Error("DialGuest before Start succeeded, want an error")
	}

	s := newStartingMachine(t, true)
	s.p.exit(nil)
	<-s.m.Done()
	if conn, err := s.m.DialGuest(t.Context(), 22); err == nil {
		_ = conn.Close()
		t.Error("DialGuest after exit succeeded, want an error")
	}
}

func TestStopPowersDownGracefully(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, srv, p := runningMachine(t)
		go func() {
			req := srv.recv()
			if req.Execute != "system_powerdown" {
				t.Errorf("command %q, want system_powerdown", req.Execute)
			}
			srv.reply(req, "{}")
			p.exit(nil) // the guest shuts down and QEMU exits
		}()
		if err := m.Stop(t.Context()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if err := m.Wait(); err != nil {
			t.Errorf("Wait: %v", err)
		}
		if n := p.kills.Load(); n != 0 {
			t.Errorf("QEMU killed %d times, want 0", n)
		}
	})
}

func TestWaitReportsUnexpectedExit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, _, p := runningMachine(t)
		p.exit(errors.New("exit status 1"))
		err := m.Wait()
		if err == nil || !strings.Contains(err.Error(), `C:\cago\data\work\logs\qemu.log`) {
			t.Errorf("Wait error %v, want an error that names the error log", err)
		}
	})
}

func TestWaitBeforeStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		if err := New(Config{}).Wait(); err == nil {
			t.Error("Wait before Start returned nil, want an error")
		}
	})
}

func TestStopWithExpiredContextStillAsksQEMU(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// Only the wait for the guest is bound to ctx: the QMP commands are
		// sent even when there is no time left, so that QEMU can still shut
		// down cleanly before it is killed.
		m, srv, p := runningMachine(t)
		var commands []string
		go func() {
			for range 2 {
				req := srv.recv()
				commands = append(commands, req.Execute)
				srv.reply(req, "{}") // but QEMU does not exit
			}
		}()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := m.Stop(ctx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if want := []string{"system_powerdown", "quit"}; !slices.Equal(commands, want) {
			t.Errorf("commands %q, want %q", commands, want)
		}
		if n := p.kills.Load(); n != 1 {
			t.Errorf("QEMU killed %d times, want 1", n)
		}
	})
}

func TestStopIsIdempotent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		if err := New(Config{}).Stop(t.Context()); err != nil {
			t.Errorf("Stop before Start: %v", err)
		}

		m, srv, p := runningMachine(t)
		go func() {
			srv.reply(srv.recv(), "{}")
			p.exit(nil)
		}()
		for i := range 2 {
			if err := m.Stop(t.Context()); err != nil {
				t.Errorf("Stop #%d: %v", i+1, err)
			}
		}
		if n := p.kills.Load(); n != 0 {
			t.Errorf("QEMU killed %d times, want 0", n)
		}
	})
}

func TestStopAfterGuestPoweredOff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, _, p := runningMachine(t)
		p.exit(nil)
		<-m.Done()
		if err := m.Stop(t.Context()); err != nil {
			t.Errorf("Stop: %v", err)
		}
		if err := m.Wait(); err != nil {
			t.Errorf("Wait: %v", err)
		}
	})
}

func TestStopKillsQEMUThatDoesNotQuit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, srv, p := runningMachine(t)
		go func() {
			for {
				req := srv.recv()
				srv.reply(req, "{}") // system_powerdown is ignored
				if req.Execute != "system_powerdown" {
					return // quit, but QEMU hangs
				}
			}
		}()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if err := m.Stop(ctx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if n := p.kills.Load(); n != 1 {
			t.Errorf("QEMU killed %d times, want 1", n)
		}
		// The machine was stopped on request, so the exit status of the
		// killed process is not an error.
		if err := m.Wait(); err != nil {
			t.Errorf("Wait: %v", err)
		}
	})
}

// sentCommand is a QMP command as the fake server received it, with the fake
// time since the test began.
type sentCommand struct {
	execute string
	at      time.Duration
}

func TestStopResendsPowerdownUntilGuestPowersOff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// A guest that misses the first ACPI event, for example because it
		// is rebooting, handles a later one.
		m, srv, p := runningMachine(t)
		start := time.Now()
		var commands []sentCommand
		go func() {
			for range 2 {
				req := srv.recv()
				commands = append(commands, sentCommand{req.Execute, time.Since(start)})
				srv.reply(req, "{}")
			}
			p.exit(nil) // the guest handled the second powerdown
		}()
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		if err := m.Stop(ctx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if elapsed := time.Since(start); elapsed != powerdownInterval {
			t.Errorf("Stop took %v, want %v", elapsed, powerdownInterval)
		}
		want := []sentCommand{{"system_powerdown", 0}, {"system_powerdown", powerdownInterval}}
		if !slices.Equal(commands, want) {
			t.Errorf("commands %v, want %v", commands, want)
		}
		if n := p.kills.Load(); n != 0 {
			t.Errorf("QEMU killed %d times, want 0", n)
		}
	})
}

func TestStopResendsPowerdownUntilContextEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, srv, p := runningMachine(t)
		start := time.Now()
		var commands []sentCommand
		go func() {
			for {
				req := srv.recv()
				commands = append(commands, sentCommand{req.Execute, time.Since(start)})
				if req.Execute != "system_powerdown" {
					p.exit(nil) // QEMU quits
					return
				}
				srv.reply(req, "{}") // ignored by the guest
			}
		}()
		ctx, cancel := context.WithTimeout(t.Context(), 3*powerdownInterval+powerdownInterval/2)
		defer cancel()
		if err := m.Stop(ctx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		want := []sentCommand{
			{"system_powerdown", 0},
			{"system_powerdown", powerdownInterval},
			{"system_powerdown", 2 * powerdownInterval},
			{"system_powerdown", 3 * powerdownInterval},
			{"quit", 3*powerdownInterval + powerdownInterval/2},
		}
		if !slices.Equal(commands, want) {
			t.Errorf("commands %v, want %v", commands, want)
		}
		if n := p.kills.Load(); n != 0 {
			t.Errorf("QEMU killed %d times, want 0", n)
		}
	})
}

func TestStopResendsPowerdownAfterFailedCommand(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// A powerdown that QEMU rejects does not end the wait for the guest.
		m, srv, p := runningMachine(t)
		go func() {
			req := srv.recv()
			srv.send(`{"error": {"class": "GenericError", "desc": "busy"}, "id": ` + string(req.ID) + `}`)
			req = srv.recv()
			if req.Execute != "system_powerdown" {
				t.Errorf("command %q, want system_powerdown", req.Execute)
			}
			srv.reply(req, "{}")
			p.exit(nil)
		}()
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		if err := m.Stop(ctx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if n := p.kills.Load(); n != 0 {
			t.Errorf("QEMU killed %d times, want 0", n)
		}
	})
}

func TestStopQuitsWhenGuestIgnoresPowerdown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, srv, p := runningMachine(t)
		go func() {
			req := srv.recv()
			for req.Execute == "system_powerdown" {
				srv.reply(req, "{}") // ignored by the guest
				req = srv.recv()
			}
			if req.Execute != "quit" {
				t.Errorf("command %q, want quit", req.Execute)
			}
			// QEMU may exit before its reply to quit is sent.
			p.exit(nil)
		}()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if err := m.Stop(ctx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if err := m.Wait(); err != nil {
			t.Errorf("Wait: %v", err)
		}
		if n := p.kills.Load(); n != 0 {
			t.Errorf("QEMU killed %d times, want 0", n)
		}
	})
}
