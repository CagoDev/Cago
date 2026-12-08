package agenttest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// process is a shell running in the guest: the program of an exec or shell
// request, or a nested bash -c.
type process struct {
	m    *Machine
	sess *session // the session the process runs in
	// ctx ends when the program is to stop: its cause is a signalError for
	// a signal, or the machine's exit.
	ctx    context.Context
	stdin  *input
	stdout io.Writer
	stderr io.Writer
	dir    string // working directory, an absolute clean path
	status int    // status of the last command
	pty    bool   // standard input and output are a terminal

	source   int // where the commands come from: fromCommand, fromStdin or fromTerminal
	lineBase int // lines of input read before the current command line
	line     int // line of the running command

	top     bool // the process is the session's program, not a child shell
	execing bool // the exec builtin is replacing the process
}

// signalError is the cancellation cause of a program killed by a signal.
type signalError string

func (s signalError) Error() string { return "killed by signal " + string(s) }

// result returns the exit status of a shell that has ended with code,
// unless a signal has ended it.
func (p *process) result(code int) exitStatus {
	if sig, ok := context.Cause(p.ctx).(signalError); ok {
		return exitStatus{signal: string(sig)}
	}
	return exitStatus{code: code}
}

// runScript runs a command line to its end or until exit or exec ends the
// shell. It reports the status and whether the shell has ended.
func (p *process) runScript(script string) (status int, ended bool) {
	lists, err := parse(script)
	if err != nil {
		var se *syntaxError
		line := 1
		if errors.As(err, &se) {
			line = se.line
		}
		switch p.source {
		case fromCommand:
			fmt.Fprintf(p.stderr, "bash: -c: line %d: %v\n", line, err)
		case fromStdin:
			fmt.Fprintf(p.stderr, "bash: line %d: %v\n", p.lineBase+line, err)
		default:
			fmt.Fprintf(p.stderr, "bash: %v\n", err)
		}
		p.status = 2
		return 2, false
	}
	for _, list := range lists {
		for i, cmd := range list.commands {
			if i > 0 && (list.ops[i-1] == "&&") != (p.status == 0) {
				continue
			}
			p.line = p.lineBase + cmd.line
			p.status, ended = p.runCommand(cmd)
			if ended || p.ctx.Err() != nil {
				return p.status, true
			}
		}
	}
	return p.status, false
}

// errorf writes an error message of the shell, with the prefix bash 5.2
// uses: "bash: " when interactive, "bash: line N: " otherwise.
func (p *process) errorf(format string, args ...any) {
	prefix := "bash: "
	if p.source != fromTerminal {
		prefix = fmt.Sprintf("bash: line %d: ", p.line)
	}
	fmt.Fprintf(p.stderr, prefix+format+"\n", args...)
}

// runCommand runs one simple command and reports its status and whether it
// ended the shell (exit, or exec).
func (p *process) runCommand(cmd simpleCommand) (int, bool) {
	stdout, stderr := p.stdout, p.stderr
	defer func() { p.stdout, p.stderr = stdout, stderr }()
	for _, r := range cmd.redirects {
		var w io.Writer
		switch {
		case r.isDup && r.dup == 1:
			w = p.stdout
		case r.isDup && r.dup == 2:
			w = p.stderr
		case r.isDup:
			fmt.Fprintf(stderr, "bash: line %d: %d: Bad file descriptor\n", p.line, r.dup)
			return 1, false
		case r.path == "/dev/null":
			w = io.Discard
		default:
			fmt.Fprintf(stderr, "bash: line %d: %s: the stand-in redirects only to /dev/null\n", p.line, r.path)
			return 1, false
		}
		switch r.fd {
		case 1:
			p.stdout = w
		case 2:
			p.stderr = w
		default:
			fmt.Fprintf(stderr, "bash: line %d: %d: Bad file descriptor\n", p.line, r.fd)
			return 1, false
		}
	}
	if len(cmd.argv) == 0 {
		return 0, false
	}
	return p.exec(cmd.argv)
}

// exec runs argv and reports its status and whether it ended the shell.
func (p *process) exec(argv []string) (int, bool) {
	switch argv[0] {
	case "exit":
		code := p.status
		if len(argv) > 1 {
			n, err := strconv.Atoi(argv[1])
			if err != nil {
				p.errorf("exit: %s: numeric argument required", argv[1])
				return 2, true
			}
			code = n & 0xff
		}
		return code, true
	case "exec":
		if len(argv) == 1 {
			return 0, false
		}
		p.execing = true
		code, _ := p.exec(argv[1:])
		p.execing = false
		return code, true
	case "bash", "sh":
		return p.shell(argv), false
	case "true":
		return 0, false
	case "false":
		return 1, false
	case "echo":
		fmt.Fprintln(p.stdout, strings.Join(argv[1:], " "))
		return 0, false
	case "pwd":
		fmt.Fprintln(p.stdout, p.dir)
		return 0, false
	case "cd":
		return p.cd(argv[1:]), false
	case "cat":
		return p.cat(argv[1:]), false
	case "tee":
		return p.tee(argv[1:]), false
	case "cloud-init":
		return p.cloudInit(argv[1:]), false
	case "fusermount3":
		return p.fusermount3(argv[1:]), false
	case "sudo":
		return p.sudo(argv[1:]), false
	case "sshfs":
		if !p.m.cloudInitDone() {
			break // cloud-init installs sshfs during the first boot
		}
		return p.sshfs(argv[1:]), false
	case "mountpoint":
		return p.mountpoint(argv[1:]), false
	case "timeout":
		return p.timeout(argv[1:]), false
	}
	p.errorf("%s: command not found", argv[0])
	return 127, false
}

// abs returns the absolute clean path of name relative to the working
// directory.
func (p *process) abs(name string) string {
	if !path.IsAbs(name) {
		name = path.Join(p.dir, name)
	}
	return path.Clean(name)
}

// cd changes the working directory: cd [--] [DIR], to the home directory
// without DIR.
func (p *process) cd(args []string) int {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) > 1 {
		p.errorf("cd: too many arguments")
		return 1
	}
	dir := homeDir
	if len(args) == 1 {
		dir = p.abs(args[0])
	}
	if err := p.m.fs.isDir(dir); err != nil {
		p.errorf("cd: %s: %v", args[0], err)
		return 1
	}
	p.dir = dir
	return 0
}

// cat writes the files named in args, or standard input for "-" or without
// arguments, to standard output.
func (p *process) cat(args []string) int {
	if len(args) == 0 {
		args = []string{"-"}
	}
	status := 0
	for _, name := range args {
		if name == "-" {
			if _, err := io.Copy(p.stdout, p.stdin.reader(p.ctx)); err != nil {
				return 1
			}
			continue
		}
		data, err := p.m.fs.readFile(p.abs(name))
		if err != nil {
			fmt.Fprintf(p.stderr, "cat: %s: %v\n", name, err)
			status = 1
			continue
		}
		p.stdout.Write(data)
	}
	return status
}

// tee copies standard input to standard output and to the file
// named by its only argument.
func (p *process) tee(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(p.stderr, "tee: the stand-in supports exactly one file argument")
		return 1
	}
	status := 0
	out := p.stdout
	f, err := p.m.fs.create(p.abs(args[0]))
	if err != nil {
		fmt.Fprintf(p.stderr, "tee: %s: %v\n", args[0], err)
		status = 1
	} else {
		defer f.Close()
		out = io.MultiWriter(p.stdout, f)
	}
	if _, err := io.Copy(out, p.stdin.reader(p.ctx)); err != nil {
		return 1
	}
	return status
}

// shell runs bash or sh: NAME [-l] -c SCRIPT [ARG0 [ARG...]]. The script
// runs in a new shell that starts in the working directory; positional
// arguments are accepted and ignored, since there is no expansion.
func (p *process) shell(argv []string) int {
	name, args := argv[0], argv[1:]
	command, login := false, false
	for len(args) > 0 && strings.HasPrefix(args[0], "-") && len(args[0]) > 1 {
		for _, opt := range args[0][1:] {
			switch opt {
			case 'c':
				command = true
			case 'l':
				login = true
			default:
				fmt.Fprintf(p.stderr, "%s: -%c: invalid option\n", name, opt)
				return 2
			}
		}
		args = args[1:]
	}
	sub := &process{
		m: p.m, sess: p.sess, ctx: p.ctx, stdin: p.stdin, stdout: p.stdout, stderr: p.stderr,
		dir: p.dir, pty: p.pty, top: p.top && p.execing,
	}
	switch {
	case !command && len(args) == 0:
		return sub.readCommands(login)
	case !command:
		fmt.Fprintf(p.stderr, "%s: the stand-in cannot run script files\n", name)
		return 2
	case len(args) == 0:
		fmt.Fprintf(p.stderr, "%s: -c: option requires an argument\n", name)
		return 2
	case args[0] == mountWaitScript && len(args) == 3:
		return sub.waitMountPoint(args[2])
	}
	code, _ := sub.runScript(args[0])
	return code
}

// cloudInit runs cloud-init status --wait: as cloud-init 25 does, it prints
// a dot every quarter second until the first boot is done, then the status
// line, and exits with the status of CloudInitResult.
func (p *process) cloudInit(args []string) int {
	if !slices.Equal(args, []string{"status", "--wait"}) {
		fmt.Fprintln(p.stderr, "cloud-init: the stand-in supports only: cloud-init status --wait")
		return 2
	}
	for !p.m.cloudInitDone() {
		fmt.Fprint(p.stdout, ".")
		timer := time.NewTimer(250 * time.Millisecond)
		select {
		case <-timer.C:
		case <-p.ctx.Done():
			timer.Stop()
			return 1
		}
	}
	switch p.m.cloudInitResult() {
	case CloudInitError:
		fmt.Fprintln(p.stdout, "\nstatus: error")
		return 1
	case CloudInitDegraded:
		fmt.Fprintln(p.stdout, "\nstatus: done")
		return 2
	}
	fmt.Fprintln(p.stdout, "\nstatus: done")
	return 0
}

// readCommands runs the command lines it reads from standard input until
// exit or the end of input, and returns the exit status. On a terminal it is
// an interactive shell: it prompts, reports errors without line numbers,
// lets Ctrl-C interrupt the command it runs and, if it is the session's
// program, ignores SIGTERM and SIGINT. It says logout when it ends as a
// login shell, exit otherwise. Without a terminal it runs a script read from
// standard input.
func (p *process) readCommands(login bool) int {
	interactive := p.pty
	p.source = fromStdin
	if interactive {
		p.source = fromTerminal
		if p.top {
			p.sess.setInteractive()
		}
	}
	for lines := 0; ; lines++ {
		if interactive {
			fmt.Fprint(p.stdout, p.prompt())
		}
		line, err := p.stdin.readLine(p.ctx)
		if errors.Is(err, errInterrupted) {
			p.status = 130
			continue
		}
		if err != nil && line == "" {
			if interactive && p.ctx.Err() == nil {
				p.farewell(login)
			}
			return p.status
		}
		p.lineBase = lines
		code, ended := p.runLine(line, interactive)
		if ended {
			if interactive && p.ctx.Err() == nil {
				p.farewell(login)
			}
			return code
		}
		if err != nil {
			return p.status
		}
	}
}

// runLine runs a command line read by readCommands. An interactive shell
// runs it as its foreground command, which Ctrl-C interrupts with status
// 130.
func (p *process) runLine(line string, interactive bool) (int, bool) {
	if !interactive {
		return p.runScript(line)
	}
	shellCtx := p.ctx
	fg, cancel := context.WithCancelCause(shellCtx)
	defer cancel(nil)
	p.sess.setForeground(cancel)
	p.ctx = fg
	code, ended := p.runScript(line)
	p.ctx = shellCtx
	p.sess.setForeground(nil)
	if errors.Is(context.Cause(fg), errInterrupted) && shellCtx.Err() == nil {
		p.status = 130
		return 130, false
	}
	return code, ended
}

// prompt returns bash's default prompt on Debian: user@host:dir$ with the
// home directory shown as ~.
func (p *process) prompt() string {
	dir := p.dir
	if dir == homeDir || strings.HasPrefix(dir, homeDir+"/") {
		dir = "~" + strings.TrimPrefix(dir, homeDir)
	}
	return fmt.Sprintf("%s@%s:%s$ ", User, p.m.hostname(), dir)
}

// farewell is what an interactive bash prints when it ends.
func (p *process) farewell(login bool) {
	if login {
		fmt.Fprintln(p.stderr, "logout")
	} else {
		fmt.Fprintln(p.stderr, "exit")
	}
}

// Where a shell reads its commands from; this decides the prefix of its
// error messages.
const (
	fromCommand  = iota // bash -c SCRIPT, and the command of an exec request
	fromStdin           // a shell reading a script from standard input
	fromTerminal        // an interactive shell on a terminal
)
