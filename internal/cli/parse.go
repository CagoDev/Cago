package cli

import (
	"fmt"
	"strings"

	"github.com/CagoDev/cago/internal/vm"
)

// commandKind is what a command line asks Cago to do.
type commandKind int

const (
	openTUI commandKind = iota + 1
	showHelp
	enterVM
	execInVM
)

// command is a parsed command line.
type command struct {
	kind commandKind
	// name is the virtual machine of enterVM and execInVM.
	name vm.Name
	// argv is the command of execInVM, as given after "--".
	argv []string
}

// usageError reports a command line that does not follow the usage.
type usageError struct {
	msg string
}

func (e *usageError) Error() string { return e.msg }

// usagef returns a usageError with a formatted message.
func usagef(format string, args ...any) error {
	return &usageError{msg: fmt.Sprintf(format, args...)}
}

// parse parses the command-line arguments after the program name
// (architecture §2.2):
//
//	(none)                       open the TUI
//	-h | --help                  show the usage
//	-d <name>                    enter the virtual machine
//	-d <name> -- <cmd> [args...] run a command in the virtual machine
//
// The name may also be written -d=<name>. Everything after the first "--"
// is the command, passed on untouched. An invalid name yields an error
// wrapping vm.ErrInvalidName; every other mistake yields a *usageError.
func parse(args []string) (command, error) {
	var (
		nameArg string
		hasName bool
		argv    []string
		hasArgv bool
	)
	for i := 0; i < len(args) && !hasArgv; i++ {
		arg := args[i]
		var value string
		switch {
		case arg == "--":
			argv, hasArgv = args[i+1:], true
			continue
		case arg == "-h" || arg == "--help":
			return command{kind: showHelp}, nil
		case arg == "-d":
			if i+1 == len(args) || strings.HasPrefix(args[i+1], "-") {
				return command{}, usagef("option -d needs a virtual machine name")
			}
			i++
			value = args[i]
		case strings.HasPrefix(arg, "-d="):
			value = strings.TrimPrefix(arg, "-d=")
			if value == "" {
				return command{}, usagef("option -d needs a virtual machine name")
			}
		case strings.HasPrefix(arg, "-"):
			return command{}, usagef("unknown option %s", arg)
		default:
			return command{}, usagef("unexpected argument %q (a command goes after --)", arg)
		}
		if hasName {
			return command{}, usagef("option -d given more than once")
		}
		nameArg, hasName = value, true
	}
	if !hasName {
		if hasArgv {
			return command{}, usagef("a command needs -d <name>")
		}
		return command{kind: openTUI}, nil
	}
	if hasArgv && len(argv) == 0 {
		return command{}, usagef("no command after --")
	}
	name, err := vm.ParseName(nameArg)
	if err != nil {
		return command{}, err
	}
	if hasArgv {
		return command{kind: execInVM, name: name, argv: argv}, nil
	}
	return command{kind: enterVM, name: name}, nil
}
