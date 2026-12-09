package agenttest

import (
	"maps"
	"strconv"
	"strings"
)

// This file holds the shell's variables and options and the expansion of
// words. The guest hooks of the agent depend on it: they run as
// NAME=VALUE... bash -lc SCRIPT, so the values must reach the nested shell
// as environment variables and the script must see them as $NAME.

// variables are the variables of a shell; exported ones are passed to the
// shells it starts.
type variables struct {
	values   map[string]string
	exported map[string]bool
}

// loginVariables returns the environment that sshd gives a session of User
// on Debian, reduced to what scripts commonly read. Other variables, PATH
// among them, are unset in the stand-in.
func loginVariables() variables {
	v := variables{values: map[string]string{
		"HOME":    homeDir,
		"USER":    User,
		"LOGNAME": User,
		"SHELL":   "/bin/bash",
	}, exported: make(map[string]bool)}
	for name := range v.values {
		v.exported[name] = true
	}
	return v
}

// environment returns the exported variables, all exported, as a child
// process receives them.
func (v variables) environment() variables {
	env := variables{values: make(map[string]string), exported: make(map[string]bool)}
	for name := range v.exported {
		if value, ok := v.values[name]; ok {
			env.values[name], env.exported[name] = value, true
		}
	}
	return env
}

// clone returns a copy of v.
func (v variables) clone() variables {
	return variables{values: maps.Clone(v.values), exported: maps.Clone(v.exported)}
}

// unboundError is the error of expanding an unset variable under set -u.
type unboundError string

func (e unboundError) Error() string { return string(e) + ": unbound variable" }

// value returns the value of parameter name: $?, $#, a positional
// parameter ($0 is the shell's name) or a variable. An unset one is
// empty, or an error under set -u.
func (p *process) value(name string) (string, error) {
	switch {
	case name == "?":
		return strconv.Itoa(p.status), nil
	case name == "#":
		return strconv.Itoa(len(p.args) - 1), nil
	case isDigits(name):
		n, err := strconv.Atoi(name)
		if err == nil && n < len(p.args) {
			return p.args[n], nil
		}
		if p.nounset {
			return "", unboundError("$" + name)
		}
		return "", nil
	}
	v, ok := p.vars.values[name]
	if !ok && p.nounset {
		return "", unboundError(name)
	}
	return v, nil
}

// isBlank reports whether c separates fields: bash's default IFS.
func isBlank(c rune) bool { return c == ' ' || c == '\t' || c == '\n' }

// fields expands w into the arguments it stands for: parameters are
// replaced by their values and, outside double quotes, the values are split
// at blanks. A word whose expansion is empty and that has no quoted part
// makes no field. There is no pathname expansion: * and ? stay literal.
func (p *process) fields(w word) ([]string, error) {
	var (
		fields  []string
		cur     strings.Builder
		started bool // cur is a field, even if empty
	)
	end := func() {
		if started {
			fields = append(fields, cur.String())
		}
		cur.Reset()
		started = false
	}
	for _, part := range w.parts {
		text := part.text
		if part.param {
			v, err := p.value(part.text)
			if err != nil {
				return nil, err
			}
			text = v
		}
		if !part.param || part.quoted {
			cur.WriteString(text)
			started = started || part.quoted || text != ""
			continue
		}
		words := strings.FieldsFunc(text, isBlank)
		if text != "" && isBlank(rune(text[0])) {
			end()
		}
		for i, f := range words {
			if i > 0 {
				end()
			}
			cur.WriteString(f)
			started = true
		}
		if len(words) > 0 && isBlank(rune(text[len(text)-1])) {
			end()
		}
	}
	end()
	return fields, nil
}

// text expands w without splitting it, as the value of an assignment is.
func (p *process) text(w word) (string, error) {
	var b strings.Builder
	for _, part := range w.parts {
		if !part.param {
			b.WriteString(part.text)
			continue
		}
		v, err := p.value(part.text)
		if err != nil {
			return "", err
		}
		b.WriteString(v)
	}
	return b.String(), nil
}

// set runs the set builtin for the options the stand-in supports: -e
// (errexit: a failing command ends the shell, unless it is followed by &&
// or || or is not the last of such a list), -u (nounset: expanding an unset
// variable is an error that ends a non-interactive shell with status 127)
// and their long
// names with -o, as well as -o pipefail, which changes nothing in a shell
// without pipes. +e, +u and +o turn them off.
func (p *process) set(args []string) int {
	unsupported := func() int {
		p.errorf("set: the stand-in supports only set [-+]e, [-+]u and [-+]o errexit|nounset|pipefail")
		return 2
	}
	if len(args) == 0 {
		return unsupported()
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if len(a) < 2 || (a[0] != '-' && a[0] != '+') || a == "--" {
			return unsupported()
		}
		on := a[0] == '-'
		for _, opt := range a[1:] {
			switch opt {
			case 'e':
				p.errexit = on
			case 'u':
				p.nounset = on
			case 'o':
				i++
				if i == len(args) {
					return unsupported()
				}
				switch args[i] {
				case "errexit":
					p.errexit = on
				case "nounset":
					p.nounset = on
				case "pipefail":
				default:
					return unsupported()
				}
			default:
				return unsupported()
			}
		}
	}
	return 0
}
