// Command cago manages local virtual machines for AI agents
// (architecture §1). It is also the agent process of each running virtual
// machine, through the hidden subcommand `cago agent <name>` (§4.1).
//
// This package reads the environment and wires the other packages
// together; it is the only one that reads environment variables and the
// user's home directory.
package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/cli"
	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/platform"
	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/tui"
	"github.com/CagoDev/cago/internal/vm"
	"golang.org/x/term"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

// run runs cago with args, the arguments after the program name, and
// returns the exit code.
func run(args []string) int {
	if isAgentCommand(args) {
		// Ctrl-C and the close, logoff and shutdown events ask the agent
		// to stop the virtual machine.
		ctx, stop := interruptible(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runAgent(ctx, args[1:], os.Stderr)
	}
	// The signals are swallowed until run returns, when the session or
	// command has ended and the console is restored.
	ctx, stop := interruptible(context.Background(), os.Interrupt)
	defer stop()

	// Created first, so that even the failures below are shown in the
	// user's language.
	loc := l10n.New(languagePreferences(os.LookupEnv, platform.UILanguages)...)
	home, err := dataDir(os.LookupEnv, os.UserHomeDir)
	if err == nil {
		home, err = openDataDir(home, platform.RestrictToCurrentUser)
	}
	var st *store.Store
	if err == nil {
		st, err = store.Open(home)
	}
	if err != nil {
		return fail(os.Stderr, loc, err)
	}
	svc, err := newService(home, st)
	if err != nil {
		return fail(os.Stderr, loc, err)
	}
	newTerminal := func() *app.Terminal {
		return withVT(app.Console(os.Stdin, os.Stdout, "xterm-256color"), func() (func() error, error) {
			return platform.EnableVirtualTerminalOutput(os.Stdout)
		})
	}
	return cli.Run(ctx, cli.Env{
		Args:        args,
		Stdin:       os.Stdin,
		Stdout:      os.Stdout,
		Stderr:      os.Stderr,
		Service:     svc,
		Getwd:       os.Getwd,
		IsTerminal:  func(f *os.File) bool { return term.IsTerminal(int(f.Fd())) },
		NewTerminal: newTerminal,
		RunTUI: func(ctx context.Context) error {
			return tui.Run(ctx, tui.Options{
				Service: svc, In: os.Stdin, Out: os.Stdout, NewTerminal: newTerminal, Localizer: loc,
			})
		},
		Localizer: loc,
	})
}

// newService returns the app.Service of the data directory home, opened
// as st.
func newService(home string, st *store.Store) (*app.Service, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return app.New(app.Config{
		Store:       st,
		Image:       baseImage,
		HTTPClient:  httpClient(),
		CreateDisk:  createDisk(bundledQEMUDir(st.RuntimeDir())),
		LaunchAgent: launchAgent(exe, home, st),
		DialAgent:   dialAgent(home),
	})
}

// httpClient returns the client that downloads the base image. It bounds
// connecting, the TLS handshake and the wait for the response header, and
// uses the proxy from the environment, but has no overall timeout: the
// download may take long on a slow connection.
func httpClient() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = time.Minute
	return &http.Client{Transport: t}
}

// interruptible returns a context that is cancelled with cli.ErrInterrupted
// on the first of sigs. Until stop is called, sigs never end the process.
func interruptible(parent context.Context, sigs ...os.Signal) (ctx context.Context, stop func()) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, sigs...)
	ctx, cancel := cancelOnSignal(parent, signals)
	return ctx, func() {
		cancel()
		signal.Stop(signals)
	}
}

// cancelOnSignal returns a context that is cancelled with
// cli.ErrInterrupted when the first value arrives on signals. It keeps
// receiving, and ignoring, later values until stop is called, which also
// cancels the context.
func cancelOnSignal(parent context.Context, signals <-chan os.Signal) (ctx context.Context, stop func()) {
	ctx, cancel := context.WithCancelCause(parent)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-signals:
				cancel(cli.ErrInterrupted)
			case <-done:
				return
			}
		}
	}()
	return ctx, sync.OnceFunc(func() {
		close(done)
		cancel(nil)
	})
}

// fail reports err, which happened before the command line could be
// carried out, in the language of loc and returns the exit code of a
// failure of Cago itself.
func fail(w io.Writer, loc *l10n.Localizer, err error) int {
	fmt.Fprintf(w, "cago: %s\n", loc.Error(err))
	return vm.ExitCagoError
}
