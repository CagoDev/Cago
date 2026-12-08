package cli

import (
	"errors"
	"slices"
	"testing"

	"github.com/CagoDev/cago/internal/vm"
)

func TestParseNoArgumentsOpensTheTUI(t *testing.T) {
	t.Parallel()
	cmd, err := parse(nil)
	if err != nil {
		t.Fatalf("parse(nil) error = %v", err)
	}
	if cmd.kind != openTUI {
		t.Errorf("parse(nil).kind = %v, want openTUI", cmd.kind)
	}
}

func TestParseHelp(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"-h"}, {"--help"}} {
		cmd, err := parse(args)
		if err != nil {
			t.Fatalf("parse(%q) error = %v", args, err)
		}
		if cmd.kind != showHelp {
			t.Errorf("parse(%q).kind = %v, want showHelp", args, cmd.kind)
		}
	}
}

func TestParseEnter(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"-d", "work"}, {"-d=work"}} {
		cmd, err := parse(args)
		if err != nil {
			t.Fatalf("parse(%q) error = %v", args, err)
		}
		if cmd.kind != enterVM || cmd.name.String() != "work" {
			t.Errorf("parse(%q) = {kind %v, name %q}, want {enterVM, work}", args, cmd.kind, cmd.name)
		}
	}
}

func TestParseExecWithTheEqualsForm(t *testing.T) {
	t.Parallel()
	args := []string{"-d=a", "--", "cmd"}
	cmd, err := parse(args)
	if err != nil {
		t.Fatalf("parse(%q) error = %v", args, err)
	}
	if cmd.kind != execInVM || cmd.name.String() != "a" || !slices.Equal(cmd.argv, []string{"cmd"}) {
		t.Errorf("parse(%q) = {kind %v, name %q, argv %q}, want {execInVM, a, [cmd]}", args, cmd.kind, cmd.name, cmd.argv)
	}
}

func TestParseExecPassesEverythingAfterTheSeparator(t *testing.T) {
	t.Parallel()
	args := []string{"-d", "work", "--", "ls", "-la", "-d", "x", "--", "-h", "--help", "a b", ""}
	cmd, err := parse(args)
	if err != nil {
		t.Fatalf("parse(%q) error = %v", args, err)
	}
	want := []string{"ls", "-la", "-d", "x", "--", "-h", "--help", "a b", ""}
	if cmd.kind != execInVM || cmd.name.String() != "work" || !slices.Equal(cmd.argv, want) {
		t.Errorf("parse(%q) = {kind %v, name %q, argv %q}, want {execInVM, work, %q}", args, cmd.kind, cmd.name, cmd.argv, want)
	}
}

func TestParseUsageErrors(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"-d"},                    // no name
		{"-d="},                   // empty name
		{"-d", "--", "ls"},        // the separator is not a name
		{"-d", "-x"},              // an option is not a name
		{"-x"},                    // unknown option
		{"--verbose"},             // unknown long option
		{"work"},                  // name without -d
		{"-d", "work", "extra"},   // extra argument without --
		{"-d", "work", "-d", "w"}, // -d twice
		{"-d=a", "-d=b"},          // -d twice, = form
		{"--", "ls"},              // command without -d
		{"-d", "work", "--"},      // separator without a command
	} {
		_, err := parse(args)
		var uerr *usageError
		if !errors.As(err, &uerr) {
			t.Errorf("parse(%q) error = %v, want a usage error", args, err)
		}
	}
}

func TestParseInvalidName(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"-d", "Work"}, {"-d=con"}, {"-d", "1a", "--", "ls"}, {"-d=-x"}} {
		_, err := parse(args)
		var uerr *usageError
		if !errors.Is(err, vm.ErrInvalidName) || errors.As(err, &uerr) {
			t.Errorf("parse(%q) error = %v, want vm.ErrInvalidName", args, err)
		}
	}
}
