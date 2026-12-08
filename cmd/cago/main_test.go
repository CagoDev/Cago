package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/cli"
	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

// env returns a lookup function over the given variables.
func env(vars map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		v, ok := vars[key]
		return v, ok
	}
}

func homeOf(dir string) func() (string, error) {
	return func() (string, error) { return dir, nil }
}

func TestDataDirUsesCagoHome(t *testing.T) {
	got, err := dataDir(env(map[string]string{"CAGO_HOME": `D:\cago-data`}), homeOf(`C:\Users\alice`))
	if err != nil {
		t.Fatal(err)
	}
	if got != `D:\cago-data` {
		t.Errorf("dataDir = %q, want %q", got, `D:\cago-data`)
	}
}

func TestDataDirDefaultsToDotCagoInTheHomeDirectory(t *testing.T) {
	for _, vars := range []map[string]string{{}, {"CAGO_HOME": ""}} {
		got, err := dataDir(env(vars), homeOf(`C:\Users\alice`))
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(`C:\Users\alice`, ".cago"); got != want {
			t.Errorf("dataDir with %v = %q, want %q", vars, got, want)
		}
	}
}

func TestDataDirReportsAMissingHomeDirectory(t *testing.T) {
	noHome := errors.New("no home")
	_, err := dataDir(env(nil), func() (string, error) { return "", noHome })
	if !errors.Is(err, noHome) {
		t.Errorf("dataDir error = %v, want it to wrap %v", err, noHome)
	}
	// The way out is part of the message; the reason follows it.
	if want := "the data directory cannot be determined (set CAGO_HOME to choose one): no home"; err == nil || err.Error() != want {
		t.Errorf("dataDir error = %v, want %q", err, want)
	}
}

func TestOpenDataDirCreatesAndRestrictsANewDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	var restricted []string
	home, err := openDataDir(dir, func(path string) error {
		restricted = append(restricted, path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(home); err != nil || !fi.IsDir() {
		t.Fatalf("data directory %s not created: %v", home, err)
	}
	if !filepath.IsAbs(home) || !strings.EqualFold(filepath.Base(home), "b") {
		t.Errorf("openDataDir = %q, want an absolute path ending in b", home)
	}
	if len(restricted) != 1 || restricted[0] != dir {
		t.Errorf("restricted %q, want only %s", restricted, dir)
	}
}

func TestOpenDataDirLeavesAnExistingDirectoryAlone(t *testing.T) {
	dir := t.TempDir()
	_, err := openDataDir(dir, func(path string) error {
		t.Errorf("restricted the existing directory %s", path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestOpenDataDirReportsAFailedRestriction(t *testing.T) {
	denied := errors.New("denied")
	_, err := openDataDir(filepath.Join(t.TempDir(), "new"), func(string) error { return denied })
	if !errors.Is(err, denied) {
		t.Errorf("openDataDir error = %v, want it to wrap %v", err, denied)
	}
}

func TestBundledQEMUDirIsTheVersionDirectoryUnderRuntime(t *testing.T) {
	got := bundledQEMUDir(`C:\data\runtime`)
	if want := `C:\data\runtime\qemu\11.1.93`; got != want {
		t.Errorf("bundledQEMUDir = %q, want %q", got, want)
	}
}

func TestCheckQEMUNamesTheMissingDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "qemu", "11.1.93")
	err := checkQEMU(dir)
	if err == nil || !strings.Contains(err.Error(), dir) {
		t.Errorf("checkQEMU of a missing directory = %v, want an error naming %s", err, dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := checkQEMU(dir); err != nil {
		t.Errorf("checkQEMU of an existing directory = %v", err)
	}
}

func TestAgentArgvCarriesTheDataDirectory(t *testing.T) {
	name, err := vm.ParseName("work")
	if err != nil {
		t.Fatal(err)
	}
	got := agentArgv(`C:\Users\alice\.cago`, name)
	if want := []string{"cago", "agent", "--home", `C:\Users\alice\.cago`, "work"}; !slices.Equal(got, want) {
		t.Errorf("agentArgv = %q, want %q", got, want)
	}
}

func TestParseAgentArgsTakesTheDataDirectoryAsGiven(t *testing.T) {
	home, name, err := parseAgentArgs([]string{"--home", `C:\data\cago`, "work"})
	if err != nil {
		t.Fatal(err)
	}
	if home != `C:\data\cago` || name.String() != "work" {
		t.Errorf(`parseAgentArgs = %q, %v, want C:\data\cago, work`, home, name)
	}
}

func TestParseAgentArgsRoundTripsAgentArgv(t *testing.T) {
	name, err := vm.ParseName("work")
	if err != nil {
		t.Fatal(err)
	}
	home := `D:\Cago Data\home`
	gotHome, gotName, err := parseAgentArgs(agentArgv(home, name)[2:])
	if err != nil || gotHome != home || gotName != name {
		t.Errorf("parseAgentArgs(agentArgv) = %q, %v, %v, want %q, %v", gotHome, gotName, err, home, name)
	}
}

func TestParseAgentArgsRejectsBadArguments(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"work"},
		{"--home", `C:\data`},
		{"--home", `C:\data`, "a", "b"},
		{"--home", `C:\data`, "Work"},
		{"--home", `relative\dir`, "work"},
		{"--home", `C:relative`, "work"},
		{"--home", "", "work"},
		{"--other", `C:\data`, "work"},
	} {
		if _, _, err := parseAgentArgs(args); err == nil {
			t.Errorf("parseAgentArgs(%q) succeeded, want an error", args)
		}
	}
}

func TestDiskGrowth(t *testing.T) {
	for _, tc := range []struct {
		current, want vm.Size
		grow          bool
	}{
		{20 * vm.GiB, 20 * vm.GiB, false},
		{20 * vm.GiB, 30 * vm.GiB, true},
	} {
		grow, err := diskGrowth(tc.current, tc.want)
		if err != nil || grow != tc.grow {
			t.Errorf("diskGrowth(%v, %v) = %v, %v, want %v", tc.current, tc.want, grow, err, tc.grow)
		}
	}
	_, err := diskGrowth(30*vm.GiB, 20*vm.GiB)
	want := "the disk cannot shrink: it has 30GiB, the configuration asks for 20GiB"
	if err == nil || err.Error() != want || l10n.New().Error(err) != want {
		t.Errorf("diskGrowth of a smaller size = %v, want %q", err, want)
	}
	if enc := l10n.Encode(err); enc == nil || enc.ID != "main.diskShrink" {
		t.Errorf("diskGrowth error encodes as %+v, want the message main.diskShrink", enc)
	}
}

func TestCancelOnSignalCancelsOnceAndKeepsSwallowingSignals(t *testing.T) {
	signals := make(chan os.Signal) // unbuffered: a send returns once received
	ctx, stop := cancelOnSignal(context.Background(), signals)
	defer stop()
	if ctx.Err() != nil {
		t.Fatal("cancelled before any signal")
	}
	signals <- os.Interrupt
	<-ctx.Done()
	if cause := context.Cause(ctx); !errors.Is(cause, cli.ErrInterrupted) {
		t.Errorf("cause = %v, want %v", cause, cli.ErrInterrupted)
	}
	// Later signals are still received, so they cannot end the process.
	signals <- os.Interrupt
	signals <- os.Interrupt
}

func TestCancelOnSignalStopCancelsWithoutInterrupt(t *testing.T) {
	ctx, stop := cancelOnSignal(context.Background(), make(chan os.Signal))
	stop()
	<-ctx.Done()
	if cause := context.Cause(ctx); errors.Is(cause, cli.ErrInterrupted) {
		t.Errorf("cause = %v after stop, want no interrupt", cause)
	}
}

func TestIsAgentCommand(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"agent", "work"}, true},
		{[]string{"agent"}, true},
		{nil, false},
		{[]string{"-d", "agent"}, false},
		{[]string{"-d", "work", "--", "agent"}, false},
	} {
		if got := isAgentCommand(tc.args); got != tc.want {
			t.Errorf("isAgentCommand(%q) = %v, want %v", tc.args, got, tc.want)
		}
	}
}

// recorder records the calls of a fake terminal and VT switch.
type recorder struct {
	calls []string
}

func (r *recorder) step(name string, err error) func() error {
	return func() error {
		r.calls = append(r.calls, name)
		return err
	}
}

func (r *recorder) terminal(rawErr, restoreErr error) *app.Terminal {
	return &app.Terminal{
		Type: "xterm-256color",
		MakeRaw: func() (func() error, error) {
			r.calls = append(r.calls, "raw")
			if rawErr != nil {
				return nil, rawErr
			}
			return r.step("restore raw", restoreErr), nil
		},
		Size: func() (int, int, error) { return 80, 24, nil },
	}
}

func (r *recorder) enableVT(vtErr, restoreErr error) func() (func() error, error) {
	return func() (func() error, error) {
		r.calls = append(r.calls, "vt")
		if vtErr != nil {
			return nil, vtErr
		}
		return r.step("restore vt", restoreErr), nil
	}
}

func TestWithVTEnablesVTWithRawModeAndRestoresBothInOrder(t *testing.T) {
	var r recorder
	term := withVT(r.terminal(nil, nil), r.enableVT(nil, nil))
	if term.Type != "xterm-256color" {
		t.Errorf("Type = %q, want it kept", term.Type)
	}
	if cols, rows, err := term.Size(); cols != 80 || rows != 24 || err != nil {
		t.Errorf("Size = %d, %d, %v, want it kept", cols, rows, err)
	}
	restore, err := term.MakeRaw()
	if err != nil {
		t.Fatal(err)
	}
	if err := restore(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"raw", "vt", "restore raw", "restore vt"}; !slices.Equal(r.calls, want) {
		t.Errorf("calls = %q, want %q", r.calls, want)
	}
}

func TestWithVTDoesNotEnableVTWhenRawModeFails(t *testing.T) {
	var r recorder
	rawErr := errors.New("not a console")
	_, err := withVT(r.terminal(rawErr, nil), r.enableVT(nil, nil)).MakeRaw()
	if !errors.Is(err, rawErr) {
		t.Errorf("MakeRaw error = %v, want %v", err, rawErr)
	}
	if want := []string{"raw"}; !slices.Equal(r.calls, want) {
		t.Errorf("calls = %q, want %q", r.calls, want)
	}
}

func TestWithVTRestoresRawModeWhenVTFails(t *testing.T) {
	var r recorder
	vtErr := errors.New("no VT")
	_, err := withVT(r.terminal(nil, nil), r.enableVT(vtErr, nil)).MakeRaw()
	if !errors.Is(err, vtErr) {
		t.Errorf("MakeRaw error = %v, want %v", err, vtErr)
	}
	if want := []string{"raw", "vt", "restore raw"}; !slices.Equal(r.calls, want) {
		t.Errorf("calls = %q, want %q", r.calls, want)
	}
}

func TestWithVTRestoresVTEvenWhenRestoringRawModeFails(t *testing.T) {
	var r recorder
	rawErr, vtErr := errors.New("raw restore failed"), errors.New("vt restore failed")
	restore, err := withVT(r.terminal(nil, rawErr), r.enableVT(nil, vtErr)).MakeRaw()
	if err != nil {
		t.Fatal(err)
	}
	err = restore()
	if !errors.Is(err, rawErr) || !errors.Is(err, vtErr) {
		t.Errorf("restore error = %v, want both %v and %v", err, rawErr, vtErr)
	}
	if want := []string{"raw", "vt", "restore raw", "restore vt"}; !slices.Equal(r.calls, want) {
		t.Errorf("calls = %q, want %q", r.calls, want)
	}
}
