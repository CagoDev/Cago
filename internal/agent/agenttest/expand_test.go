package agenttest_test

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CagoDev/cago/internal/vm"
	"golang.org/x/crypto/ssh"
)

// The expected values below follow bash 5.2 as Debian 13 runs it.

func TestParameterExpansion(t *testing.T) {
	t.Parallel()
	c := guest(t)
	for _, tc := range []struct {
		name    string
		command string
		want    result
	}{
		{name: "login variables", command: `echo $HOME ${USER} "$LOGNAME" "${SHELL}"`, want: result{stdout: "/home/cago cago cago /bin/bash\n"}},
		{name: "unset is empty", command: `echo "[$NOPE]" "[${NOPE}]" x${NOPE}y`, want: result{stdout: "[] [] xy\n"}},
		{name: "unset bare word vanishes", command: `echo a $NOPE b`, want: result{stdout: "a b\n"}},
		{name: "no expansion in single quotes or after backslash", command: `echo '$HOME' \$HOME "\$HOME" "a$"`, want: result{stdout: "$HOME $HOME $HOME a$\n"}},
		{name: "status", command: `false; echo $?; frobnicate 2>/dev/null; echo "$?"`, want: result{stdout: "1\n127\n"}},
		{name: "name ends at a non-name character", command: `echo $HOME/x $HOME-y`, want: result{stdout: "/home/cago/x /home/cago-y\n"}},
		// Deliberately unlike bash: the stand-in refuses the other forms of
		// ${...}, where bash would print "x".
		{name: "unsupported braces", command: `echo ${NOPE:-x}`, want: result{stderr: "unsupported syntax", status: 2}},
		// Deliberately unlike bash, which would print 1000: the stand-in has
		// no command substitution, and mount's sudo chown relies on the
		// literal text.
		{name: "command substitution is not expanded", command: `echo "$(id -u)"`, want: result{stdout: "$(id -u)\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := run(t, c, tc.command, ""); !got.matches(tc.want) {
				t.Errorf("%s:\n got %+v\nwant %+v", tc.command, got, tc.want)
			}
		})
	}
}

func TestAssignments(t *testing.T) {
	t.Parallel()
	c := guest(t)
	for _, tc := range []struct {
		name    string
		command string
		want    result
	}{
		{name: "shell variable", command: `A='a  b'; echo "$A" $A`, want: result{stdout: "a  b a b\n"}},
		{name: "several on a line", command: `A=1 B=2; echo $A$B`, want: result{stdout: "12\n"}},
		{name: "status of an assignment", command: `false; A=1; echo $?`, want: result{stdout: "0\n"}},
		{name: "value is not split", command: `A='x  y'; B=$A; echo "$B"`, want: result{stdout: "x  y\n"}},
		{name: "prefix reaches a nested shell", command: `A='it'\''s' B="two words" bash -lc 'echo "$A|$B"'`, want: result{stdout: "it's|two words\n"}},
		{name: "prefix reaches a shell nested twice", command: `A=deep bash -c "bash -c 'echo \$A'"`, want: result{stdout: "deep\n"}},
		{name: "prefix is only for its command", command: `A=1 true; echo "[$A]"`, want: result{stdout: "[]\n"}},
		{name: "prefix restores the old value", command: `A=old; A=new true; echo $A`, want: result{stdout: "old\n"}},
		{name: "arguments see the old value", command: `A=old; A=new echo $A`, want: result{stdout: "old\n"}},
		{name: "shell variables are not exported", command: `A=1; bash -c 'echo "[$A]"'`, want: result{stdout: "[]\n"}},
		{name: "exported login variables", command: `bash -c 'echo $HOME'`, want: result{stdout: "/home/cago\n"}},
		{name: "quoted name is a command", command: `'A=1'`, want: result{stderr: "A=1: command not found", status: 127}},
		{name: "invalid name is a command", command: `1A=1`, want: result{stderr: "1A=1: command not found", status: 127}},
		{name: "after the command name it is an argument", command: `echo A=1`, want: result{stdout: "A=1\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := run(t, c, tc.command, ""); !got.matches(tc.want) {
				t.Errorf("%s:\n got %+v\nwant %+v", tc.command, got, tc.want)
			}
		})
	}
}

func TestRedirectionToFiles(t *testing.T) {
	t.Parallel()
	c := guest(t)
	for _, tc := range []struct {
		command string
		want    result
	}{
		{"echo one > /tmp/r; echo two >>/tmp/r; cat /tmp/r", result{stdout: "one\ntwo\n"}},
		{"echo again >/tmp/r; cat /tmp/r", result{stdout: "again\n"}},
		{"cd /tmp; frobnicate 2> err; cat /tmp/err", result{stdout: "bash: line 1: frobnicate: command not found\n"}},
		{`F=/tmp/v; echo "via var" > "$F"; cat $F`, result{stdout: "via var\n"}},
		{"echo x > notes; cat /home/cago/notes", result{stdout: "x\n"}},
		{"echo x > /mnt/f; echo $?", result{stdout: "1\n", stderr: "bash: line 1: /mnt/f: Permission denied\n"}},
		{"echo x > /nope/f", result{stderr: "bash: line 1: /nope/f: No such file or directory\n", status: 1}},
		{"echo x > /tmp", result{stderr: "bash: line 1: /tmp: Is a directory\n", status: 1}},
		{"echo x > $NOPE", result{stderr: "bash: line 1: $NOPE: ambiguous redirect\n", status: 1}},
		{"echo x 2>/dev/null >/mnt/f", result{status: 1}},
		{`echo x > ""`, result{stderr: "bash: line 1: : No such file or directory\n", status: 1}},
		{`cd /tmp; echo x >> ''`, result{stderr: "bash: line 1: : No such file or directory\n", status: 1}},
	} {
		if got := run(t, c, tc.command, ""); !got.matches(tc.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", tc.command, got, tc.want)
		}
	}
}

func TestRemove(t *testing.T) {
	t.Parallel()
	c := guest(t)
	for _, tc := range []struct {
		command string
		want    result
	}{
		{"echo a > /tmp/a; echo b > /tmp/b; rm -f /tmp/a /tmp/b; cat /tmp/a /tmp/b 2>/dev/null; echo $?", result{stdout: "1\n"}},
		{"rm -f /tmp/none; echo $?", result{stdout: "0\n"}},
		{"rm -f", result{}},
		{"rm /tmp/none", result{stderr: "rm: cannot remove '/tmp/none': No such file or directory\n", status: 1}},
		{"rm", result{stderr: "rm: missing operand", status: 1}},
		{"rm -f /tmp", result{stderr: "rm: cannot remove '/tmp': Is a directory\n", status: 1}},
		{"echo x > notes; rm -- notes; cat notes", result{stderr: "cat: notes: No such file or directory\n", status: 1}},
		{"rm -f /home/cago/../../tmp/none /nope/x; echo $?", result{stdout: "0\n"}},
		{"rm ''", result{stderr: "rm: cannot remove '': No such file or directory\n", status: 1}},
		{"rm -f '' /tmp/none; echo $?", result{stdout: "0\n"}},
		{"rm -rf /tmp/x", result{stderr: "rm: the stand-in supports only", status: 1}},
	} {
		if got := run(t, c, tc.command, ""); !got.matches(tc.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", tc.command, got, tc.want)
		}
	}
}

func TestSetOptions(t *testing.T) {
	t.Parallel()
	c := guest(t)
	for _, tc := range []struct {
		name    string
		command string
		want    result
	}{
		{name: "errexit", command: "set -e; echo a; false; echo b", want: result{stdout: "a\n", status: 1}},
		{name: "errexit keeps the status", command: "set -e\nbash -c 'exit 3'\necho no", want: result{status: 3}},
		{name: "errexit ignores and-or lists", command: "set -e; false || true; false && true; echo yes", want: result{stdout: "yes\n"}},
		{name: "errexit on the last of a list", command: "set -e; true && false; echo no", want: result{status: 1}},
		{name: "errexit off", command: "set -e; set +e; false; echo yes", want: result{stdout: "yes\n"}},
		{name: "errexit is not inherited", command: "set -e; bash -c 'false; echo inner; exit 1'; echo no", want: result{stdout: "inner\n", status: 1}},
		{name: "nounset", command: "set -u; echo \"$HOME\"; echo $NOPE; echo after", want: result{stdout: "/home/cago\n", stderr: "bash: line 1: NOPE: unbound variable\n", status: 127}},
		{name: "nounset braces", command: "set -u; echo ${NOPE}", want: result{stderr: "bash: line 1: NOPE: unbound variable\n", status: 127}},
		{name: "nounset in an assignment", command: "set -u; A=$NOPE; echo after", want: result{stderr: "bash: line 1: NOPE: unbound variable\n", status: 127}},
		{name: "nounset allows the status", command: "set -u; echo $?", want: result{stdout: "0\n"}},
		{name: "combined", command: "set -eu; A=1; echo $A; false; echo no", want: result{stdout: "1\n", status: 1}},
		{name: "long names and pipefail", command: "set -euo pipefail; set -o errexit -o nounset; set +o pipefail; echo ok", want: result{stdout: "ok\n"}},
		{name: "unknown option", command: "set -k", want: result{stderr: "set: the stand-in supports only", status: 2}},
		{name: "unknown long option", command: "set -o vi", want: result{stderr: "set: the stand-in supports only", status: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := run(t, c, tc.command, ""); !got.matches(tc.want) {
				t.Errorf("%s:\n got %+v\nwant %+v", tc.command, got, tc.want)
			}
		})
	}
}

func TestSleep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		command string
		want    result
		took    time.Duration
	}{
		{"sleep 2; echo done", result{stdout: "done\n"}, 2 * time.Second},
		{"sleep 0.5", result{}, 500 * time.Millisecond},
		{"sleep 1s", result{}, time.Second},
		{"timeout 1 sleep 5", result{status: 124}, time.Second},
		{"sleep", result{stderr: "sleep: missing operand\n", status: 1}, 0},
		{"sleep x", result{stderr: "sleep: invalid time interval 'x'\n", status: 1}, 0},
		{"sleep -1", result{stderr: "sleep: invalid time interval '-1'\n", status: 1}, 0},
		{"sleep 1 -1", result{stderr: "sleep: invalid time interval '-1'\n", status: 1}, 0},
		{"timeout 1 sleep infinity", result{status: 124}, time.Second},
		{"timeout 1 sleep inf", result{status: 124}, time.Second},
		{"timeout 1 sleep 9223372036 9223372036", result{status: 124}, time.Second},
		{"timeout 1 sleep 1e300d", result{status: 124}, time.Second},
	} {
		synctest.Test(t, func(t *testing.T) {
			c := guest(t)
			began := time.Now()
			if got := run(t, c, tc.command, ""); !got.matches(tc.want) {
				t.Errorf("%s:\n got %+v\nwant %+v", tc.command, got, tc.want)
			}
			if took := time.Since(began); took != tc.took {
				t.Errorf("%s took %v, want %v", tc.command, took, tc.took)
			}
		})
	}
}

func TestSleepEndsWithTheSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := guest(t)
		s, err := c.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.Start("bash -lc 'sleep 3600'"); err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(time.Minute)
		if err := s.Signal(ssh.SIGTERM); err != nil {
			t.Fatal(err)
		}
		var exitErr *ssh.ExitError
		if err := s.Wait(); !errors.As(err, &exitErr) || exitErr.Signal() != "TERM" {
			t.Errorf("Wait = %v, want exit-signal TERM", err)
		}

		// A closed session ends its sleeping command; Stop would wait for it
		// otherwise.
		s, err = c.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Start("sleep 3600"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		s.Close()
	})
}

// hookCommand builds a command as the agent runs a guest hook (hooks.md
// §5): environment assignments in front of a login shell that execs a
// non-login bash to run SCRIPT, every value quoted.
func hookCommand(env [][2]string, script string) string {
	var command string
	for _, kv := range env {
		command += kv[0] + "=" + vm.ShellQuote([]string{kv[1]}) + " "
	}
	return command + `bash -lc 'exec bash -c "$1"' bash ` + vm.ShellQuote([]string{script})
}

func TestPositionalParameters(t *testing.T) {
	t.Parallel()
	c := guest(t)
	for _, tc := range []struct {
		name    string
		command string
		want    result
	}{
		{name: "name and arguments", command: `bash -c 'echo "$0|$1|$2|$#"' zero one 'two words'`, want: result{stdout: "zero|one|two words|2\n"}},
		{name: "defaults", command: `bash -c 'echo "[$0]" $#'; sh -c 'echo $0'`, want: result{stdout: "[bash] 0\nsh\n"}},
		{name: "exec request", command: `echo $0 $# "[$1]"`, want: result{stdout: "bash 0 []\n"}},
		{name: "unset is empty", command: `bash -c 'echo "[$3]" x$9y' a b`, want: result{stdout: "[] xy\n"}},
		{name: "braces and two digits", command: `bash -c 'echo ${1}${10} $10 ${#}' zero a 2 3 4 5 6 7 8 9 ten`, want: result{stdout: "aten a0 10\n"}},
		{name: "split unless quoted", command: `bash -c 'echo $1 "$1"' x 'a  b'`, want: result{stdout: "a b a  b\n"}},
		{name: "nounset", command: `bash -c 'set -u; echo $1; echo after'`, want: result{stderr: "bash: line 1: $1: unbound variable\n", status: 127}},
		{name: "nounset allows $0 and $#", command: `bash -c 'set -u; echo $0 $#'`, want: result{stdout: "bash 0\n"}},
		{name: "exec replaces the login shell", command: `bash -lc 'exec bash -c "$1"; echo no' bash 'echo "$0"; exit 4'`, want: result{stdout: "bash\n", status: 4}},
		{name: "environment reaches the exec'd shell", command: `A='x y' bash -lc 'exec bash -c "$1"' bash 'echo "$A"'`, want: result{stdout: "x y\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := run(t, c, tc.command, ""); !got.matches(tc.want) {
				t.Errorf("%s:\n got %+v\nwant %+v", tc.command, got, tc.want)
			}
		})
	}
}

func TestHookCommands(t *testing.T) {
	t.Parallel()
	c := guest(t)
	const message = "/tmp/cago-hook-message-3f2a9c"
	readMessage := "cat " + vm.ShellQuote([]string{message}) + " 2>/dev/null; rm -f " + vm.ShellQuote([]string{message})
	env := [][2]string{{"CAGO_HOOK", "boot"}, {"CAGO_HOOK_NAME", "it's docker"}, {"CAGO_HOOK_MESSAGE", message}}
	script := "set -eu\necho \"$CAGO_HOOK $CAGO_HOOK_NAME\"\necho \"VPN down\" > \"$CAGO_HOOK_MESSAGE\"\nexit 3\n"
	for _, step := range []struct {
		command string
		want    result
	}{
		{hookCommand(env, script), result{stdout: "boot it's docker\n", status: 3}},
		{readMessage, result{stdout: "VPN down\n"}},
		{readMessage, result{}},
		{hookCommand(env, "set -e\nfalse\necho unreachable"), result{status: 1}},
		{hookCommand(env, "set -e\ntrue\nexit 0"), result{}},
		{hookCommand(nil, `echo "[$CAGO_HOOK]"`), result{stdout: "[]\n"}},
	} {
		if got := run(t, c, step.command, ""); !got.matches(step.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", step.command, got, step.want)
		}
	}
}
