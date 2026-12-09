package agent_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/CagoDev/cago/internal/agent"
	"github.com/CagoDev/cago/internal/agent/agenttest"
	"github.com/CagoDev/cago/internal/api"
	"github.com/CagoDev/cago/internal/guestssh"
	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/mount"
	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
	"golang.org/x/crypto/ssh"
)

// agentPID is the PID the tests give the agent to record.
const agentPID = 4242

// keys are the SSH credentials of one virtual machine.
type keys struct {
	user     guestssh.KeyPair   // the user's key pair
	userPub  ssh.PublicKey      // the user's public key
	host     ed25519.PrivateKey // the guest's host key
	hostLine []byte             // the guest's public host key, authorized_keys line
}

func newKeys(t *testing.T) keys {
	t.Helper()
	user, err := guestssh.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	userPub, _, _, _, err := ssh.ParseAuthorizedKey(user.AuthorizedKey)
	if err != nil {
		t.Fatal(err)
	}
	_, host, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(host)
	if err != nil {
		t.Fatal(err)
	}
	return keys{user: user, userPub: userPub, host: host, hostLine: ssh.MarshalAuthorizedKey(signer.PublicKey())}
}

// harness is one virtual machine with a store, a stand-in machine and an
// agent serving the api on an in-memory listener.
type harness struct {
	t       *testing.T
	home    string // the data directory of store
	store   *store.Store
	name    vm.Name
	keys    keys
	machine *agenttest.Machine
	l       *listener
	client  *api.Client
	result  chan error
	// guestMessagesLeft exempts the machine from the check that no message
	// file of a guest hook is left in its /tmp: a guest hook that a stop
	// request ended leaves it (hooks.md §5). See leavesGuestMessages.
	guestMessagesLeft bool
}

// leavesGuestMessages exempts the harness's machine from the check that no
// message file of a guest hook is left, for a test in which a stop request
// ends a guest hook.
func (h *harness) leavesGuestMessages() { h.guestMessagesLeft = true }

// checkNoMessages fails the test if a message file of a hook is left: of a
// host hook in the data directory, or, unless exempted, of a guest hook in
// the guest's /tmp (hooks.md §5, §10). It is run when the test ends, after
// the agents have stopped.
func (h *harness) checkNoMessages() {
	h.t.Helper()
	h.checkNoMessageFiles()
	if h.guestMessagesLeft {
		return
	}
	for _, f := range h.machine.Files("/tmp") {
		if strings.HasPrefix(f, "/tmp/cago-hook-message-") {
			h.t.Errorf("message file %s left in the guest", f)
		}
	}
}

// newHarness creates the virtual machine "work" in a store on a temporary
// directory and a stand-in machine for it; change, if not nil, adjusts the
// stand-in's configuration.
func newHarness(t *testing.T, change func(*agenttest.Config)) *harness {
	t.Helper()
	home := t.TempDir()
	st, err := store.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	name, err := vm.ParseName("work")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Create(name, vm.DefaultSpec()); err != nil {
		t.Fatal(err)
	}
	k := newKeys(t)
	mcfg := agenttest.Config{HostKey: k.host, AuthorizedKey: k.userPub}
	if change != nil {
		change(&mcfg)
	}
	l := newListener()
	h := &harness{
		t: t, home: home, store: st, name: name, keys: k, machine: agenttest.New(mcfg),
		l: l, client: api.NewClient(l.dial),
	}
	// Registered before any agent starts, so it runs after the cleanups
	// that stop them, whatever the test did.
	t.Cleanup(h.checkNoMessages)
	return h
}

// again returns a harness for the next start of the same virtual machine:
// the same store and keys, a new stand-in machine (a machine starts only
// once) and a new listener.
func (h *harness) again() *harness {
	l := newListener()
	next := &harness{
		t: h.t, home: h.home, store: h.store, name: h.name, keys: h.keys,
		machine: agenttest.New(agenttest.Config{HostKey: h.keys.host, AuthorizedKey: h.keys.userPub}),
		l:       l, client: api.NewClient(l.dial),
	}
	h.t.Cleanup(next.checkNoMessages)
	return next
}

// config returns the agent configuration for the harness.
func (h *harness) config() agent.Config {
	return agent.Config{
		Name:       h.name,
		Store:      h.store,
		Machine:    h.machine,
		Listener:   h.l,
		PrivateKey: h.keys.user.PrivateKey,
		HostKey:    h.keys.hostLine,
		PID:        agentPID,
		Logger:     slog.New(slog.DiscardHandler),
	}
}

// start runs the agent with cfg in the background. The agent is stopped
// when the test ends.
func (h *harness) start(cfg agent.Config) {
	h.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h.result = make(chan error, 1)
	go func() { h.result <- agent.Run(ctx, cfg) }()
	h.t.Cleanup(func() {
		cancel()
		<-h.result
	})
}

// wait waits for Run to return and returns its result. It may be called
// once.
func (h *harness) wait() error {
	h.t.Helper()
	err := <-h.result
	h.result <- err // for the cleanup of start
	return err
}

// subscribe subscribes to the agent's events until the test ends.
func (h *harness) subscribe() *api.Subscription {
	h.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h.t.Cleanup(cancel)
	sub, err := h.client.Events(ctx)
	if err != nil {
		h.t.Fatalf("Events: %v", err)
	}
	return sub
}

// waitState subscribes to the agent's events and returns once the virtual
// machine is in state want. It fails the test if the event stream ends
// first.
func (h *harness) waitState(want vm.State) {
	h.t.Helper()
	sub := h.subscribe()
	if sub.State() == want {
		return
	}
	for ev := range sub.Events() {
		if sc, ok := ev.(vm.StateChanged); ok && sc.To == want {
			return
		}
	}
	h.t.Fatalf("event stream ended before state %v (err %v)", want, sub.Err())
}

// boot starts the agent with the default configuration and waits until the
// virtual machine is running.
func (h *harness) boot() {
	h.t.Helper()
	h.start(h.config())
	h.waitState(vm.Running)
}

// loadState reads state.json.
func (h *harness) loadState() store.State {
	h.t.Helper()
	s, err := h.store.LoadState(h.name)
	if err != nil {
		h.t.Fatalf("LoadState: %v", err)
	}
	return s
}

// errText returns the English message of err, or "" if err is nil.
func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// messageIDs returns the IDs of the l10n messages in err, in the order in
// which its encoded form lists them. A failure that crossed a process
// boundary keeps them.
func messageIDs(err error) []string {
	var ids []string
	var walk func(e *l10n.Encoded)
	walk = func(e *l10n.Encoded) {
		if e == nil {
			return
		}
		if e.ID != "" {
			ids = append(ids, e.ID)
		}
		for _, j := range e.Join {
			walk(j)
		}
		walk(e.Cause)
	}
	walk(l10n.Encode(err))
	return ids
}

// guestShell connects guestssh through the agent's DialSSH, as the CLI does.
func (h *harness) guestShell() *guestssh.Client {
	h.t.Helper()
	conn, err := h.client.DialSSH(context.Background())
	if err != nil {
		h.t.Fatalf("DialSSH: %v", err)
	}
	c, err := guestssh.Connect(context.Background(), conn, guestssh.Config{
		PrivateKey:   h.keys.user.PrivateKey,
		KnownHostKey: h.keys.hostLine,
	})
	if err != nil {
		h.t.Fatalf("guestssh.Connect: %v", err)
	}
	h.t.Cleanup(func() { c.Close() })
	return c
}

// collect reads the events of sub until the stream ends.
func collect(sub *api.Subscription) []vm.Event {
	var evs []vm.Event
	for ev := range sub.Events() {
		evs = append(evs, ev)
	}
	return evs
}

// gatedMachine is a stand-in whose Start waits until release is closed or
// ctx ends, so that a test can look at the agent while the machine is
// starting. Either way, the stand-in's Start then runs with ctx: with ctx
// done, it fails, closes Done and Wait returns ctx's error, as a real
// machine whose start is cancelled does.
type gatedMachine struct {
	*agenttest.Machine
	release chan struct{}
}

func (g gatedMachine) Start(ctx context.Context) error {
	select {
	case <-g.release:
	case <-ctx.Done():
	}
	return g.Machine.Start(ctx)
}

// startGated starts the agent with a machine whose Start waits until the
// returned function is called, and returns once the agent waits for it.
func (h *harness) startGated() (release func()) {
	h.t.Helper()
	g := gatedMachine{Machine: h.machine, release: make(chan struct{})}
	cfg := h.config()
	cfg.Machine = g
	h.start(cfg)
	synctest.Wait()
	return sync.OnceFunc(func() { close(g.release) })
}

// countingMachine is a stand-in that counts the calls of DialGuest.
type countingMachine struct {
	*agenttest.Machine
	dials *atomic.Int32
}

func (c countingMachine) DialGuest(ctx context.Context, port uint16) (net.Conn, error) {
	c.dials.Add(1)
	return c.Machine.DialGuest(ctx, port)
}

// startCounting starts the agent with a machine that counts the calls of
// DialGuest.
func (h *harness) startCounting() *atomic.Int32 {
	h.t.Helper()
	c := countingMachine{Machine: h.machine, dials: new(atomic.Int32)}
	cfg := h.config()
	cfg.Machine = c
	h.start(cfg)
	return c.dials
}

// mountGate holds the start of mounts of chosen host directories.
type mountGate struct {
	mu    sync.Mutex
	gates map[string]chan struct{} // by host directory
	// honourCtx makes a held start give up when its context ends, as
	// mount.Start does; otherwise it waits for the release regardless.
	honourCtx bool
	// after makes a held start hold after mount.Start has returned instead
	// of before: the mount is made, but the agent learns it only later.
	after bool
}

// hold makes the starts of mounts of hostDir wait until the returned
// function is called; then they start the mount with mount.Start.
func (g *mountGate) hold(hostDir string) (release func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.gates == nil {
		g.gates = make(map[string]chan struct{})
	}
	ch := make(chan struct{})
	g.gates[hostDir] = ch
	return sync.OnceFunc(func() { close(ch) })
}

func (g *mountGate) start(ctx context.Context, client *ssh.Client, hostDir, guestDir string) (*mount.Mount, error) {
	g.mu.Lock()
	ch := g.gates[hostDir]
	g.mu.Unlock()
	if ch != nil && g.after {
		m, err := mount.Start(ctx, client, hostDir, guestDir)
		<-ch
		return m, err
	}
	if ch != nil {
		if g.honourCtx {
			select {
			case <-ch:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		} else {
			<-ch
		}
	}
	return mount.Start(ctx, client, hostDir, guestDir)
}

// withMountGate returns cfg with mounts started through g.
func withMountGate(cfg agent.Config, g *mountGate) agent.Config {
	agent.SetMountStarter(&cfg, g.start)
	return cfg
}

// freezingMachine is a stand-in whose guest connections can be frozen: a
// frozen connection holds what it receives, so the guest seems to hang
// without the connection closing.
type freezingMachine struct {
	*agenttest.Machine
	mu    sync.Mutex
	conns []*freezableConn
}

func (f *freezingMachine) DialGuest(ctx context.Context, port uint16) (net.Conn, error) {
	conn, err := f.Machine.DialGuest(ctx, port)
	if err != nil {
		return nil, err
	}
	c := &freezableConn{Conn: conn}
	c.cond = sync.NewCond(&c.mu)
	f.mu.Lock()
	f.conns = append(f.conns, c)
	f.mu.Unlock()
	return c, nil
}

// freeze freezes the connections made so far.
func (f *freezingMachine) freeze() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.conns {
		c.mu.Lock()
		c.frozen = true
		c.mu.Unlock()
	}
}

// startFreezing starts the agent with a machine whose connections can be
// frozen.
func (h *harness) startFreezing() *freezingMachine {
	h.t.Helper()
	f := &freezingMachine{Machine: h.machine}
	cfg := h.config()
	cfg.Machine = f
	h.start(cfg)
	return f
}

type freezableConn struct {
	net.Conn
	mu     sync.Mutex
	cond   *sync.Cond
	frozen bool
	closed bool
}

func (c *freezableConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.frozen && !c.closed {
		c.cond.Wait()
	}
	if c.closed && c.frozen {
		return 0, net.ErrClosed
	}
	return n, err
}

func (c *freezableConn) Close() error {
	c.mu.Lock()
	c.closed = true
	c.cond.Broadcast()
	c.mu.Unlock()
	return c.Conn.Close()
}

// drop closes the connections made so far, on the agent's side, as a
// connection that breaks does.
func (f *freezingMachine) drop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.conns {
		c.Close()
	}
}

// failingStarter is a mount start that counts its calls and fails with err
// once released.
type failingStarter struct {
	err     error
	release chan struct{}
	calls   atomic.Int32
}

func (f *failingStarter) start(ctx context.Context, _ *ssh.Client, _, _ string) (*mount.Mount, error) {
	f.calls.Add(1)
	select {
	case <-f.release:
		return nil, f.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
