package cli

import (
	"strconv"
	"strings"

	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/l10n"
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

// The mistakes on the command line that parse reports.
var (
	msgNeedsName = &i18n.Message{
		ID:          "cli.optionDNeedsName",
		Description: "Error: the option -d was given without the name of a virtual machine after it.",
		Other:       "option -d needs a virtual machine name",
	}
	msgUnknownOption = &i18n.Message{
		ID:          "cli.unknownOption",
		Description: "Error: Option is a command-line option that cago does not know, such as -x.",
		Other:       "unknown option {{.Option}}",
	}
	msgUnexpectedArgument = &i18n.Message{
		ID:          "cli.unexpectedArgument",
		Description: "Error: Argument, in double quotes, is a command-line argument that is not an option. A command to run must be written after --.",
		Other:       "unexpected argument {{.Argument}} (a command goes after --)",
	}
	msgOptionDTwice = &i18n.Message{
		ID:          "cli.optionDTwice",
		Description: "Error: the option -d appears more than once on the command line.",
		Other:       "option -d given more than once",
	}
	msgCommandNeedsName = &i18n.Message{
		ID:          "cli.commandNeedsName",
		Description: "Error: a command was given after -- without choosing a virtual machine with -d <name>.",
		Other:       "a command needs -d <name>",
	}
	msgNoCommand = &i18n.Message{
		ID:          "cli.noCommand",
		Description: "Error: the command line ends with -- and no command after it.",
		Other:       "no command after --",
	}
)

// usageError reports a command line that does not follow the usage. It
// wraps the translatable description of the mistake.
type usageError struct {
	err error
}

func (e *usageError) Error() string { return e.err.Error() }

func (e *usageError) Unwrap() error { return e.err }

// misuse returns a usageError with the message m and its template fields
// data.
func misuse(m *i18n.Message, data l10n.Data) error {
	return &usageError{err: l10n.NewError(m, data)}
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
				return command{}, misuse(msgNeedsName, nil)
			}
			i++
			value = args[i]
		case strings.HasPrefix(arg, "-d="):
			value = strings.TrimPrefix(arg, "-d=")
			if value == "" {
				return command{}, misuse(msgNeedsName, nil)
			}
		case strings.HasPrefix(arg, "-"):
			return command{}, misuse(msgUnknownOption, l10n.Data{"Option": arg})
		default:
			return command{}, misuse(msgUnexpectedArgument, l10n.Data{"Argument": strconv.Quote(arg)})
		}
		if hasName {
			return command{}, misuse(msgOptionDTwice, nil)
		}
		nameArg, hasName = value, true
	}
	if !hasName {
		if hasArgv {
			return command{}, misuse(msgCommandNeedsName, nil)
		}
		return command{kind: openTUI}, nil
	}
	if hasArgv && len(argv) == 0 {
		return command{}, misuse(msgNoCommand, nil)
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
