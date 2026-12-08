package app_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CagoDev/cago/internal/agent"
	"github.com/CagoDev/cago/internal/agent/agenttest"
	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/image"
	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
	"github.com/goccy/go-yaml"
	"github.com/kdomanski/iso9660"
	"golang.org/x/crypto/ssh"
)

// Timing of the stand-in guests started by the launcher.
const (
	bootDelay      = 2 * time.Second
	cloudInitDelay = 3 * time.Second
)

// imageURL is where the in-memory image server serves the base image.
const imageURL = "http://images.test/debian.qcow2"

// env is a Service on a store in a temporary directory, whose agents run
// in-process (see launcher), whose base image comes from an in-memory HTTP
// handler and whose disks are created by a fake.
type env struct {
	t        *testing.T
	store    *store.Store
	svc      *app.Service
	cfg      app.Config // the configuration of svc
	agents   *launcher
	image    []byte
	requests atomic.Int32 // image requests served

	mu    sync.Mutex
	disks []diskCall
	// diskErr, if not nil, makes disk creation fail.
	diskErr error
	// diskGate, if not nil, holds disk creation until it is closed.
	diskGate chan struct{}
}

// diskCall records a call of Config.CreateDisk.
type diskCall struct {
	base, disk string
	size       vm.Size
}

// envOption adjusts the configuration of a new env.
type envOption func(*app.Config)

// newEnv returns a new env. The agents it launched are stopped when the
// test ends.
func newEnv(t *testing.T, opts ...envOption) *env {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, store: st, image: []byte("qcow2 base image for the tests")}
	e.agents = newLauncher(t, st)
	sum := sha512.Sum512(e.image)
	cfg := app.Config{
		Store: st,
		Image: image.Source{URL: imageURL, SHA512: hex.EncodeToString(sum[:]), Size: int64(len(e.image))},
		HTTPClient: &http.Client{Transport: roundTripper(func(req *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			e.serveImage(rec, req)
			return rec.Result(), nil
		})},
		CreateDisk:  e.createDisk,
		LaunchAgent: e.agents.launch,
		DialAgent:   e.agents.dial,
	}
	for _, o := range opts {
		o(&cfg)
	}
	svc, err := app.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	e.svc, e.cfg = svc, cfg
	return e
}

// roundTripper adapts a function to http.RoundTripper.
type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// serveImage serves the base image at imageURL.
func (e *env) serveImage(w http.ResponseWriter, r *http.Request) {
	e.requests.Add(1)
	if r.URL.String() != imageURL {
		http.NotFound(w, r)
		return
	}
	http.ServeContent(w, r, "debian.qcow2", time.Time{}, bytes.NewReader(e.image))
}

// createDisk is the fake Config.CreateDisk: it records the call and writes a
// file at disk.
func (e *env) createDisk(ctx context.Context, base, disk string, size vm.Size) error {
	e.mu.Lock()
	gate := e.diskGate
	e.mu.Unlock()
	if gate != nil {
		<-gate
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.disks = append(e.disks, diskCall{base: base, disk: disk, size: size})
	if e.diskErr != nil {
		return e.diskErr
	}
	return os.WriteFile(disk, []byte("disk backed by "+base), 0o644)
}

// diskCalls returns the calls of createDisk so far.
func (e *env) diskCalls() []diskCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]diskCall(nil), e.disks...)
}

// name parses s as a virtual machine name.
func name(t *testing.T, s string) vm.Name {
	t.Helper()
	n, err := vm.ParseName(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// create creates the virtual machine s with the default spec.
func (e *env) create(s string) vm.Name {
	e.t.Helper()
	n := name(e.t, s)
	if err := e.svc.Create(context.Background(), n, vm.DefaultSpec(), nil); err != nil {
		e.t.Fatalf("Create(%s): %v", s, err)
	}
	return n
}

// start creates the virtual machine s and starts it.
func (e *env) start(s string) vm.Name {
	e.t.Helper()
	n := e.create(s)
	if err := e.svc.Start(context.Background(), n, nil); err != nil {
		e.t.Fatalf("Start(%s): %v", s, err)
	}
	return n
}

// info returns the entry of List for n.
func (e *env) info(n vm.Name) app.Info {
	e.t.Helper()
	infos, _, err := e.svc.List(context.Background())
	if err != nil {
		e.t.Fatalf("List: %v", err)
	}
	for _, i := range infos {
		if i.Name == n {
			return i
		}
	}
	e.t.Fatalf("List has no %s: %+v", n, infos)
	return app.Info{}
}

// lockPath is the lock file of the agent of n.
func (e *env) lockPath(n vm.Name) string {
	return filepath.Join(e.store.RunDir(), n.String()+".lock")
}

// launcher runs agents in-process, as the detached `cago agent <name>`
// process does in production: it reads the keys from the store and the
// guest's identity from the seed image, the way cloud-init does, and serves
// the api on an in-memory listener per launch.
type launcher struct {
	t     *testing.T
	store *store.Store
	ctx   context.Context

	mu sync.Mutex
	// machine, if not nil, adjusts the configuration of the stand-ins.
	machine func(*agenttest.Config)
	// serveDelay is how long a launched agent takes to serve its api, as
	// a slow agent process takes to create its pipe. The agent holds its
	// lock meanwhile.
	serveDelay time.Duration
	runs       map[vm.Name][]*run
	launches   atomic.Int32
	wg         sync.WaitGroup
}

// run is one launched agent.
type run struct {
	l       *listener
	serving atomic.Bool // whether dial reaches l
	machine *agenttest.Machine
	result  chan error // receives the result of agent.Run
}

func newLauncher(t *testing.T, st *store.Store) *launcher {
	ctx, cancel := context.WithCancel(context.Background())
	l := &launcher{t: t, store: st, ctx: ctx, runs: make(map[vm.Name][]*run)}
	t.Cleanup(func() {
		cancel()
		l.wg.Wait()
	})
	return l
}

// launch is the fake Config.LaunchAgent.
func (l *launcher) launch(_ context.Context, n vm.Name) error {
	_, err := l.startAgent(n)
	return err
}

// startAgent launches an agent for n and returns its run.
func (l *launcher) startAgent(n vm.Name) (*run, error) {
	l.launches.Add(1)
	p := l.store.VMPaths(n)
	priv, err := os.ReadFile(filepath.Join(l.store.SSHDir(), "id_ed25519"))
	if err != nil {
		return nil, err
	}
	hostLine, err := os.ReadFile(p.KnownHosts)
	if err != nil {
		return nil, err
	}
	hostKey, authorized, err := readSeed(p.CIData)
	if err != nil {
		return nil, err
	}
	mcfg := agenttest.Config{
		HostKey: hostKey, AuthorizedKey: authorized,
		BootDelay: bootDelay, CloudInitDelay: cloudInitDelay, Hostname: n.String(),
	}
	l.mu.Lock()
	if l.machine != nil {
		l.machine(&mcfg)
	}
	r := &run{l: newListener(), machine: agenttest.New(mcfg), result: make(chan error, 1)}
	l.runs[n] = append(l.runs[n], r)
	pid := 1000 + len(l.runs[n])
	if l.serveDelay > 0 {
		time.AfterFunc(l.serveDelay, func() { r.serving.Store(true) })
	} else {
		r.serving.Store(true)
	}
	l.mu.Unlock()
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		r.result <- agent.Run(l.ctx, agent.Config{
			Name: n, Store: l.store, Machine: r.machine, Listener: r.l,
			PrivateKey: priv, HostKey: hostLine, PID: pid,
			Logger: slog.New(slog.DiscardHandler),
		})
	}()
	return r, nil
}

// dial is the fake Config.DialAgent: it connects to the newest agent of n
// that still serves, as dialling the named pipe of n does.
func (l *launcher) dial(ctx context.Context, n vm.Name) (net.Conn, error) {
	l.mu.Lock()
	runs := l.runs[n]
	l.mu.Unlock()
	for i := len(runs) - 1; i >= 0; i-- {
		if runs[i].serving.Load() && !runs[i].l.closed() {
			return runs[i].l.dial(ctx)
		}
	}
	return nil, errors.New("no agent serves " + n.String())
}

// last returns the newest run for n.
func (l *launcher) last(n vm.Name) *run {
	l.t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	runs := l.runs[n]
	if len(runs) == 0 {
		l.t.Fatalf("no agent was launched for %s", n)
	}
	return runs[len(runs)-1]
}

// readSeed reads the guest's host key and the user's authorized key from the
// seed image at path, as cloud-init does on the first boot.
func readSeed(path string) (ed25519.PrivateKey, ssh.PublicKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	img, err := iso9660.OpenImage(bytes.NewReader(data))
	if err != nil {
		return nil, nil, err
	}
	root, err := img.RootDir()
	if err != nil {
		return nil, nil, err
	}
	children, err := root.GetChildren()
	if err != nil {
		return nil, nil, err
	}
	var userData []byte
	for _, c := range children {
		if c.Name() == "user-data" {
			if userData, err = io.ReadAll(c.Reader()); err != nil {
				return nil, nil, err
			}
		}
	}
	var doc struct {
		Users []struct {
			SSHAuthorizedKeys []string `yaml:"ssh_authorized_keys"`
		} `yaml:"users"`
		SSHKeys struct {
			ED25519Private string `yaml:"ed25519_private"`
		} `yaml:"ssh_keys"`
	}
	if err := yaml.Unmarshal(userData, &doc); err != nil {
		return nil, nil, err
	}
	if len(doc.Users) != 1 || len(doc.Users[0].SSHAuthorizedKeys) != 1 {
		return nil, nil, errors.New("seed: want one user with one authorized key")
	}
	authorized, _, _, _, err := ssh.ParseAuthorizedKey([]byte(doc.Users[0].SSHAuthorizedKeys[0]))
	if err != nil {
		return nil, nil, err
	}
	raw, err := ssh.ParseRawPrivateKey([]byte(doc.SSHKeys.ED25519Private))
	if err != nil {
		return nil, nil, err
	}
	key, ok := raw.(*ed25519.PrivateKey)
	if !ok {
		return nil, nil, errors.New("seed: host key is not ed25519")
	}
	return *key, authorized, nil
}
