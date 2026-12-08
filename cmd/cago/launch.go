package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"

	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/platform"
	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
)

// agentCommand is the hidden subcommand that runs an agent
// (architecture §4.1).
const agentCommand = "agent"

// agentStderrLog is the file in a virtual machine's log directory that
// receives the agent's standard output and error, so that a crash before
// the agent's own log is open is still visible.
const agentStderrLog = "agent-stderr.log"

// homeFlag passes the canonical data directory to the agent, so that the
// agent does not resolve it again, possibly differently (a relative
// CAGO_HOME, for example).
const homeFlag = "--home"

// agentArgv returns the argument vector, program name included, of the
// agent process for the virtual machine called name in the data directory
// home: cago agent --home <home> <name>.
func agentArgv(home string, name vm.Name) []string {
	return []string{"cago", agentCommand, homeFlag, home, name.String()}
}

var msgStartAgent = &i18n.Message{
	ID:          "main.startAgent",
	Description: "Error: the background process that runs the virtual machine Name could not be started. The reason follows after a colon.",
	Other:       "start the agent of {{.Name}}",
}

// launchAgent returns the app.Config.LaunchAgent that starts exe, this
// program, as the detached agent of a virtual machine. The agent runs in
// home, so that it does not keep the caller's current directory in use.
func launchAgent(exe, home string, st *store.Store) func(ctx context.Context, name vm.Name) error {
	return func(_ context.Context, name vm.Name) (err error) {
		logs := st.VMPaths(name).Logs
		if err := os.MkdirAll(logs, 0o755); err != nil {
			return err
		}
		out, err := os.OpenFile(filepath.Join(logs, agentStderrLog), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, out.Close()) }()
		null, err := os.Open(os.DevNull)
		if err != nil {
			return err
		}
		defer null.Close()
		p, err := platform.SpawnDetached(exe, agentArgv(home, name), &os.ProcAttr{
			Dir:   home,
			Files: []*os.File{null, out, out},
		})
		if err != nil {
			return l10n.Wrap(err, msgStartAgent, l10n.Data{"Name": name.String()})
		}
		return p.Release()
	}
}

// dialAgent returns the app.Config.DialAgent that connects to the named
// pipe of an agent of the data directory home.
func dialAgent(home string) func(ctx context.Context, name vm.Name) (net.Conn, error) {
	return func(ctx context.Context, name vm.Name) (net.Conn, error) {
		return platform.DialPipe(ctx, platform.PipeName(home, name.String()))
	}
}
