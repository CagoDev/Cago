package systemtest

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CagoDev/cago/internal/agent"
	"github.com/CagoDev/cago/internal/agent/agenttest"
	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/cli"
	"github.com/CagoDev/cago/internal/image"
	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
	"github.com/goccy/go-yaml"
	"github.com/kdomanski/iso9660"
	"golang.org/x/crypto/ssh"
)

// Timing of the stand-in guests, in the fake time of the synctest bubble.
const (
	bootDelay      = 2 * time.Second
	cloudInitDelay = 3 * time.Second
	shutdownDelay  = time.Second
)

// imageURL is where the in-memory image server serves the base image.
const imageURL = "http://images.test/debian.qcow2"

// world is everything a user of cago has: a data directory (a store on
// t.TempDir()), a current host directory, and a cago whose agents run in
// process. It must be created inside a synctest bubble; the agents it
// launched are stopped, and their goroutines have ended, when the test
// ends.
type world struct {
	t     *testing.T
	home  string // the data directory
	store *store.Store
	svc   *app.Service
	// hostDir is the current directory of the user, returned by Getwd
	// unless getwd is set.
	hostDir string
	// getwd, if not nil, replaces the current directory.
	getwd  func() (string, error)
	ioDir  string // where the standard files of each cago run are kept
	runs   atomic.Int32
	agents *launcher
	image  []byte
	// tuiRuns counts the calls of Env.RunTUI.
	tuiRuns atomic.Int32
	// languages are the preferred languages of the user; none means
	// English.
	languages []string
}

// newWorld returns a new world.
func newWorld(t *testing.T) *world {
	t.Helper()
	// The directories are made before the launcher, so that they are
	// removed after its cleanup has stopped every agent (cleanups run in
	// reverse order): the mounts of the agents use the host directory.
	home, hostDir, ioDir := t.TempDir(), t.TempDir(), t.TempDir()
	st, err := store.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	w := &world{
		t: t, home: home, store: st, hostDir: hostDir, ioDir: ioDir,
		image: []byte("qcow2 base image for the system tests"),
	}
	w.agents = newLauncher(t, st)
	sum := sha512.Sum512(w.image)
	svc, err := app.New(app.Config{
		Store: st,
		Image: image.Source{URL: imageURL, SHA512: hex.EncodeToString(sum[:]), Size: int64(len(w.image))},
		HTTPClient: &http.Client{Transport: roundTripper(func(req *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			w.serveImage(rec, req)
			return rec.Result(), nil
		})},
		CreateDisk:  createDisk,
		LaunchAgent: w.agents.launch,
		DialAgent:   w.agents.dial,
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	w.svc = svc
	return w
}

// roundTripper adapts a function to http.RoundTripper.
type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// serveImage serves the base image at imageURL.
func (w *world) serveImage(rw http.ResponseWriter, r *http.Request) {
	if r.URL.String() != imageURL {
		http.NotFound(rw, r)
		return
	}
	http.ServeContent(rw, r, "debian.qcow2", time.Time{}, bytes.NewReader(w.image))
}

// createDisk stands in for qemu.CreateDisk: it writes a file at disk.
func createDisk(_ context.Context, base, disk string, _ vm.Size) error {
	return os.WriteFile(disk, []byte("disk backed by "+base), 0o644)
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

// create creates the virtual machine s with the default spec, as the TUI
// does: the CLI cannot create virtual machines.
func (w *world) create(s string) vm.Name {
	w.t.Helper()
	n := name(w.t, s)
	if err := w.svc.Create(context.Background(), n, vm.DefaultSpec(), nil); err != nil {
		w.t.Fatalf("Create(%s): %v", s, err)
	}
	return n
}

// result is how one run of cago ended.
type result struct {
	code           int
	stdout, stderr string
}

func (r result) String() string {
	return fmt.Sprintf("exit code %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
}

// cago runs cago with args and empty standard input.
func (w *world) cago(args ...string) result {
	w.t.Helper()
	return w.cagoWithInput("", args...)
}

// cagoWithInput runs cago with args as a user does from a script: its
// standard files are regular files (not terminals), stdin holding input,
// and its current directory is the world's host directory.
func (w *world) cagoWithInput(input string, args ...string) result {
	w.t.Helper()
	prefix := filepath.Join(w.ioDir, fmt.Sprint(w.runs.Add(1)))
	if err := os.WriteFile(prefix+".stdin", []byte(input), 0o644); err != nil {
		w.t.Fatal(err)
	}
	stdin, err := os.Open(prefix + ".stdin")
	if err != nil {
		w.t.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := os.Create(prefix + ".stdout")
	if err != nil {
		w.t.Fatal(err)
	}
	defer stdout.Close()
	stderr, err := os.Create(prefix + ".stderr")
	if err != nil {
		w.t.Fatal(err)
	}
	defer stderr.Close()

	getwd := w.getwd
	if getwd == nil {
		getwd = func() (string, error) { return w.hostDir, nil }
	}
	code := cli.Run(context.Background(), cli.Env{
		Args:       args,
		Stdin:      stdin,
		Stdout:     stdout,
		Stderr:     stderr,
		Service:    w.svc,
		Getwd:      getwd,
		IsTerminal: func(*os.File) bool { return false },
		NewTerminal: func() *app.Terminal {
			w.t.Error("NewTerminal called although no standard file is a terminal")
			return nil
		},
		RunTUI: func(context.Context) error {
			w.tuiRuns.Add(1)
			return nil
		},
		Localizer: l10n.New(w.languages...),
	})
	return result{code: code, stdout: w.read(prefix + ".stdout"), stderr: w.read(prefix + ".stderr")}
}

// read returns the content of the file at path.
func (w *world) read(path string) string {
	w.t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		w.t.Fatal(err)
	}
	return string(b)
}

// guestPath is the path of the host directory dir in the virtual machine,
// worked out by the rule of architecture §2.4 for a path with a drive
// letter: /mnt/, the drive letter in lower case, then the rest of the path
// with forward slashes.
func guestPath(t *testing.T, dir string) string {
	t.Helper()
	if len(dir) < 3 || dir[1] != ':' || dir[2] != '\\' {
		t.Fatalf("%s is not a path with a drive letter", dir)
	}
	return "/mnt/" + strings.ToLower(dir[:1]) + strings.ReplaceAll(dir[2:], `\`, "/")
}

// checkProgressOnly fails the test unless every line of stderr is a
// progress line of the start of the virtual machine n.
func checkProgressOnly(t *testing.T, stderr string, n string) {
	t.Helper()
	for line := range strings.Lines(stderr) {
		if !strings.HasPrefix(line, "cago: starting "+n+": ") {
			t.Errorf("stderr has %q, want only progress lines", line)
		}
	}
}

// launcher runs agents in-process, as the detached `cago agent <name>`
// process does in production: it reads the user's key from the store and
// the guest's identity from the seed image, the way cloud-init does, and
// serves the api on an in-memory listener per launch.
type launcher struct {
	t     *testing.T
	store *store.Store
	ctx   context.Context

	mu sync.Mutex
	// machine, if not nil, adjusts the configuration of the stand-ins.
	machine func(*agenttest.Config)
	runs    map[vm.Name][]*run
	wg      sync.WaitGroup
}

// run is one launched agent.
type run struct {
	l       *listener
	machine *agenttest.Machine
	result  chan error // receives the result of agent.Run
}

// newLauncher returns a launcher whose agents are stopped, and waited
// for, when the test ends.
func newLauncher(t *testing.T, st *store.Store) *launcher {
	ctx, cancel := context.WithCancel(context.Background())
	l := &launcher{t: t, store: st, ctx: ctx, runs: make(map[vm.Name][]*run)}
	t.Cleanup(func() {
		cancel()
		l.wg.Wait()
	})
	return l
}

// setMachine makes f adjust the configuration of the stand-ins launched
// from now on.
func (l *launcher) setMachine(f func(*agenttest.Config)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.machine = f
}

// launch is the Config.LaunchAgent of the world.
func (l *launcher) launch(_ context.Context, n vm.Name) error {
	p := l.store.VMPaths(n)
	priv, err := os.ReadFile(filepath.Join(l.store.SSHDir(), "id_ed25519"))
	if err != nil {
		return err
	}
	hostLine, err := os.ReadFile(p.KnownHosts)
	if err != nil {
		return err
	}
	hostKey, authorized, err := readSeed(p.CIData)
	if err != nil {
		return err
	}
	spec, err := l.store.Load(n)
	if err != nil {
		return err
	}
	mcfg := agenttest.Config{
		HostKey: hostKey, AuthorizedKey: authorized,
		BootDelay: bootDelay, CloudInitDelay: cloudInitDelay, ShutdownDelay: shutdownDelay,
		Hostname: n.String(),
	}
	l.mu.Lock()
	if l.machine != nil {
		l.machine(&mcfg)
	}
	r := &run{l: newListener(), machine: agenttest.New(mcfg), result: make(chan error, 1)}
	l.runs[n] = append(l.runs[n], r)
	pid := 1000 + len(l.runs[n])
	l.mu.Unlock()
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		r.result <- agent.Run(l.ctx, agent.Config{
			Name: n, Store: l.store, Machine: r.machine, Listener: r.l,
			PrivateKey: priv, HostKey: hostLine, PID: pid, Spec: spec,
			Logger: slog.New(slog.DiscardHandler),
		})
	}()
	return nil
}

// dial is the Config.DialAgent of the world: it connects to the newest
// agent of n that still serves, as dialling the named pipe of n does.
func (l *launcher) dial(ctx context.Context, n vm.Name) (net.Conn, error) {
	l.mu.Lock()
	runs := l.runs[n]
	l.mu.Unlock()
	for i := len(runs) - 1; i >= 0; i-- {
		if !runs[i].l.closed() {
			return runs[i].l.dial(ctx)
		}
	}
	return nil, errors.New("no agent serves " + n.String())
}

// launched returns the agents launched for n so far, oldest first.
func (l *launcher) launched(n vm.Name) []*run {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]*run(nil), l.runs[n]...)
}

// readSeed reads the guest's host key and the user's authorized key from
// the seed image at path, as cloud-init does on the first boot.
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
