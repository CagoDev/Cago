package agenttest_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/CagoDev/cago/internal/guestssh"
	"github.com/CagoDev/cago/internal/vm"
	"golang.org/x/crypto/ssh"
)

// guest starts a stand-in and returns an SSH client connected to it.
func guest(t *testing.T) *ssh.Client {
	t.Helper()
	k := newKeys(t)
	return connect(t, startMachine(t, k.config()), k)
}

func TestExecCommands(t *testing.T) {
	t.Parallel()
	c := guest(t)
	for _, tc := range []struct {
		name    string
		command string
		stdin   string
		want    result
	}{
		{name: "echo", command: `echo hello 'big  world' "it's" it\'s`, want: result{stdout: "hello big  world it's it's\n"}},
		{name: "echo quoting", command: `echo '' "a\"b\\c\$d\e" 'x'\''y' $HOME`, want: result{stdout: ` a"b\c$d\e x'y /home/cago` + "\n"}},
		{name: "lists", command: "false && echo 1; true || echo 2; false || echo 3; true && echo 4; false", want: result{stdout: "3\n4\n", status: 1}},
		{name: "and-or chain", command: "false && echo 1 || echo 2 && echo 3", want: result{stdout: "2\n3\n"}},
		{name: "exit stops the script", command: "echo a; exit 7; echo b", want: result{stdout: "a\n", status: 7}},
		{name: "exit without status", command: "false; exit", want: result{status: 1}},
		{name: "exit status modulo 256", command: "exit 258", want: result{status: 2}},
		{name: "status of last command", command: "true; false", want: result{status: 1}},
		{name: "unknown command", command: "frobnicate --now", want: result{stderr: "bash: line 1: frobnicate: command not found\n", status: 127}},
		{name: "error on line 2", command: "true\nfrobnicate", want: result{stderr: "bash: line 2: frobnicate: command not found\n", status: 127}},
		{name: "stdout to stderr", command: "echo out; echo err >&2; echo err2 1>&2", want: result{stdout: "out\n", stderr: "err\nerr2\n"}},
		{name: "stderr to stdout", command: "frobnicate 2>&1", want: result{stdout: "bash: line 1: frobnicate: command not found\n", status: 127}},
		{name: "bad duplication", command: "echo x >&7", want: result{stderr: "7: Bad file descriptor", status: 1}},
		{name: "pipe unsupported", command: "echo a | cat", want: result{stderr: "bash: -c: line 1: unsupported syntax `|'", status: 2}},
		{name: "unterminated quote", command: "echo 'a", want: result{stderr: "bash: -c: line 1: unexpected EOF while looking for matching `''\n", status: 2}},
		{name: "dangling operator", command: "true &&", want: result{stderr: "bash: -c: line 1: syntax error: unexpected end of file\n", status: 2}},
		{name: "leading semicolon", command: "; true", want: result{stderr: "bash: -c: line 1: syntax error near unexpected token `;'\n", status: 2}},
		{name: "stderr to /dev/null", command: "frobnicate 2>/dev/null; echo $?", want: result{stdout: "127\n"}},
		{name: "stdout to /dev/null", command: "echo hidden >/dev/null; echo shown 1> /dev/null; echo last", want: result{stdout: "last\n"}},
		{name: "newlines and comments", command: "echo a # comment\n\necho b\n", want: result{stdout: "a\nb\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := run(t, c, tc.command, tc.stdin); !got.matches(tc.want) {
				t.Errorf("%s:\n got %+v\nwant %+v", tc.command, got, tc.want)
			}
		})
	}
}

func TestWorkingDirectory(t *testing.T) {
	t.Parallel()
	c := guest(t)
	for _, tc := range []struct {
		command string
		want    result
	}{
		{"pwd", result{stdout: "/home/cago\n"}},
		{"cd -- '/tmp' || exit 125; pwd", result{stdout: "/tmp\n"}},
		{"cd /tmp; cd ..; pwd; cd; pwd; cd /home; cd cago/; pwd", result{stdout: "/\n/home/cago\n/home/cago\n"}},
		{"cd -- '/nope' || exit 125; echo unreachable", result{stderr: "cd: /nope: No such file or directory\n", status: 125}},
		{"cd /tmp; cd /home/cago/.. && pwd", result{stdout: "/home\n"}},
	} {
		if got := run(t, c, tc.command, ""); !got.matches(tc.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", tc.command, got, tc.want)
		}
	}
}

func TestFiles(t *testing.T) {
	t.Parallel()
	c := guest(t)
	for _, tc := range []struct {
		command string
		stdin   string
		want    result
	}{
		{"tee /tmp/f", "data\n", result{stdout: "data\n"}},
		{"cat /tmp/f", "", result{stdout: "data\n"}},
		{"cd /tmp && cat f f", "", result{stdout: "data\ndata\n"}},
		{"cat", "from stdin", result{stdout: "from stdin"}},
		{"cat - /tmp/f", "in ", result{stdout: "in data\n"}},
		{"cd /home/cago; tee notes", "x", result{stdout: "x"}},
		{"cat /home/cago/notes", "", result{stdout: "x"}},
		{"cat /tmp/none", "", result{stderr: "cat: /tmp/none: No such file or directory\n", status: 1}},
		{"cat /tmp", "", result{stderr: "cat: /tmp: Is a directory\n", status: 1}},
		{"tee /mnt/f", "x", result{stdout: "x", stderr: "tee: /mnt/f: Permission denied\n", status: 1}},
		{"tee /nope/f", "x", result{stdout: "x", stderr: "tee: /nope/f: No such file or directory\n", status: 1}},
		{"cd /tmp/f", "", result{stderr: "cd: /tmp/f: Not a directory\n", status: 1}},
	} {
		if got := run(t, c, tc.command, tc.stdin); !got.matches(tc.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", tc.command, got, tc.want)
		}
	}
}

func TestNestedShells(t *testing.T) {
	t.Parallel()
	c := guest(t)
	for _, tc := range []struct {
		command string
		want    result
	}{
		{"bash -c 'cd /tmp; exit 3'; echo $? ; pwd", result{stdout: "3\n/home/cago\n"}},
		{"bash -lc 'exit 3'", result{status: 3}},
		{"sh -c 'echo in sh'", result{stdout: "in sh\n"}},
		{"exec echo replaced; echo unreachable", result{stdout: "replaced\n"}},
		{"exec false; echo unreachable", result{status: 1}},
		{"bash -lc", result{stderr: "bash: -c: option requires an argument\n", status: 2}},
	} {
		if got := run(t, c, tc.command, ""); !got.matches(tc.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", tc.command, got, tc.want)
		}
	}
}

// guestsshExec runs command in dir with guestssh.Exec, as cago -d NAME --
// COMMAND does.
func guestsshExec(t *testing.T, c *guestssh.Client, dir, command, stdin string) result {
	t.Helper()
	var stdout, stderr bytes.Buffer
	st, err := c.Exec(context.Background(), command, guestssh.Options{
		Dir: dir, Stdin: strings.NewReader(stdin), Stdout: &stdout, Stderr: &stderr,
	})
	if err != nil {
		t.Fatalf("Exec %q in %q: %v", command, dir, err)
	}
	return result{stdout: stdout.String(), stderr: stderr.String(), status: st.Code, signal: st.Signal}
}

func TestGuestsshExec(t *testing.T) {
	t.Parallel()
	k := newKeys(t)
	c := guestsshClient(t, startMachine(t, k.config()), k)
	for _, tc := range []struct {
		dir, command, stdin string
		want                result
	}{
		{"/tmp", vm.ShellQuote([]string{"echo", "it's", "a b"}), "", result{stdout: "it's a b\n"}},
		{"", "pwd", "", result{stdout: "/home/cago\n"}},
		{"/tmp", "pwd", "", result{stdout: "/tmp\n"}},
		{"/nope", "echo x", "", result{stderr: "cd: /nope: No such file or directory\n", status: 125}},
		{"/tmp", "exit 4", "", result{status: 4}},
		{"/tmp", "cat", "piped", result{stdout: "piped"}},
		{"/tmp", "frobnicate", "", result{stderr: "bash: line 1: frobnicate: command not found\n", status: 127}},
	} {
		if got := guestsshExec(t, c, tc.dir, tc.command, tc.stdin); !got.matches(tc.want) {
			t.Errorf("%s in %q:\n got %+v\nwant %+v", tc.command, tc.dir, got, tc.want)
		}
	}
}

func TestSignalEndsTheCommand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := guest(t)
		s, err := c.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		stdin, err := s.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		defer stdin.Close()
		// cat blocks reading the open standard input.
		if err := s.Start("cat; echo after"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if err := s.Signal(ssh.SIGTERM); err != nil {
			t.Fatal(err)
		}
		var exitErr *ssh.ExitError
		if err := s.Wait(); !errors.As(err, &exitErr) || exitErr.Signal() != "TERM" {
			t.Errorf("Wait = %v, want exit-signal TERM", err)
		}
	})
}
