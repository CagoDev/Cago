package tui

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/vm"
)

var updateGolden = flag.Bool("update", false, "rewrite the golden files in testdata")

// ansiSeq matches the escape sequences that styles add: CSI sequences and
// OSC sequences (hyperlinks).
var ansiSeq = regexp.MustCompile(`\x1b\[[0-9;:?<=>]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)`)

// screen returns the content of m's view without styles.
func screen(m model) string {
	return ansiSeq.ReplaceAllString(m.View().Content, "")
}

// checkGolden compares the view of m with testdata/<name>.golden.
func checkGolden(t *testing.T, m model, name string) {
	t.Helper()
	got := screen(m)
	path := filepath.Join("testdata", name+".golden")
	if *updateGolden {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != strings.ReplaceAll(string(want), "\r\n", "\n") {
		t.Errorf("view differs from %s:\n--- got ---\n%s\n--- want ---\n%s", path, got, want)
	}
}

// sized returns m after an 80x24 window size message.
func sized(t *testing.T, m model) model {
	t.Helper()
	m, _ = update(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})
	return m
}

// mustName parses s as a virtual machine name.
func mustName(t *testing.T, s string) vm.Name {
	t.Helper()
	n, err := vm.ParseName(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// twoVMs returns a running and a stopped virtual machine that failed.
func twoVMs(t *testing.T) []app.Info {
	return []app.Info{
		{Name: mustName(t, "dev"), Spec: vm.DefaultSpec(), State: vm.Running},
		{Name: mustName(t, "work"), Spec: vm.Spec{CPUs: 4, Memory: 8 * vm.GiB, Disk: 64 * vm.GiB}, State: vm.Stopped, Err: errors.New("boot timed out")},
	}
}

// listed returns m after it received the list infos for its last request.
func listed(t *testing.T, m model, infos []app.Info) model {
	t.Helper()
	m, _ = update(t, m, listedMsg{seq: m.listSeq, infos: infos})
	return m
}

func TestViewList(t *testing.T) {
	t.Parallel()
	m := listed(t, sized(t, newTestModel()), twoVMs(t))
	checkGolden(t, m, "list")
}

func TestViewEmptyList(t *testing.T) {
	t.Parallel()
	m := listed(t, sized(t, newTestModel()), nil)
	checkGolden(t, m, "empty")
}

func TestViewLoading(t *testing.T) {
	t.Parallel()
	checkGolden(t, sized(t, newTestModel()), "loading")
}

func TestViewListProblems(t *testing.T) {
	t.Parallel()
	m := sized(t, newTestModel())
	m, _ = update(t, m, listedMsg{seq: 1, infos: twoVMs(t), problems: []error{
		errors.New(`skipped "Bad": invalid virtual machine name`),
		errors.New("work: state file is corrupt"),
	}})
	checkGolden(t, m, "problems")
}

func TestViewListError(t *testing.T) {
	t.Parallel()
	m := sized(t, newTestModel())
	m, _ = update(t, m, listedMsg{seq: 1, err: errors.New("access denied")})
	if got, want := screen(m), "Cannot read the virtual machines: access denied\n"; !strings.Contains(got, want) {
		t.Errorf("view does not contain %q:\n%s", want, got)
	}
}

func TestViewBusyRowAndStatus(t *testing.T) {
	t.Parallel()
	m := listed(t, sized(t, newTestModel()), twoVMs(t))
	m, _ = keys(t, m, "s", "j", "s") // stop dev, start work
	m, _ = update(t, m, opDoneMsg{name: mustName(t, "dev"), op: opStop})
	checkGolden(t, m, "busy")
}

func TestViewStartingHook(t *testing.T) {
	t.Parallel()
	work := mustName(t, "work")
	m := listed(t, sized(t, newTestModel()), twoVMs(t))
	m, _ = keys(t, m, "j")
	m, j, _ := starting(t, m, work, "s")
	m, _ = next(t, m, j, startProgressMsg{name: work, stage: vm.StageRunningHooks, hook: "install-node"})
	checkGolden(t, m, "starting-hook")
}

func TestViewConfirmDelete(t *testing.T) {
	t.Parallel()
	m := listed(t, sized(t, newTestModel()), twoVMs(t))
	m, _ = keys(t, m, "d") // dev is running
	checkGolden(t, m, "confirm-delete")
}

func TestViewNewForm(t *testing.T) {
	t.Parallel()
	m := listed(t, sized(t, newTestModel()), twoVMs(t))
	m, _ = keys(t, m, "n")
	checkGolden(t, m, "new-form")
}

func TestViewNewFormErrors(t *testing.T) {
	t.Parallel()
	m := listed(t, sized(t, newTestModel()), twoVMs(t))
	m, _ = keys(t, m, "n")
	m = fillForm(t, m, "Work", "0", "4G", "5GiB")
	m, cmd := keys(t, m, "tab", "enter") // the focus moves to the first invalid field
	if reqs := requestsOf(cmd); len(reqs) != 0 {
		t.Errorf("an invalid form requests %v", reqs)
	}
	checkGolden(t, m, "new-form-errors")
}

func TestViewEditForm(t *testing.T) {
	t.Parallel()
	m := listed(t, sized(t, newTestModel()), twoVMs(t))
	m, _ = keys(t, m, "e") // dev is running
	checkGolden(t, m, "edit-form")
}

func TestViewNarrowTruncatesError(t *testing.T) {
	t.Parallel()
	m := listed(t, newTestModel(), []app.Info{{
		Name: mustName(t, "work"), Spec: vm.DefaultSpec(),
		Err: errors.New("the guest did not answer on SSH within 5m0s\nsee the log"),
	}})
	m, _ = update(t, m, tea.WindowSizeMsg{Width: 60, Height: 24})
	checkGolden(t, m, "narrow")
}

func TestViewLastErrorIsOneLine(t *testing.T) {
	t.Parallel()
	// Several failures, each rendered on its own line, and a translatable
	// one: the cell joins the lines with the separator of the warnings.
	failure := errors.Join(
		fmt.Errorf("mount: %w", vm.ErrUnsupportedPath),
		errors.New("stop the virtual machine: context deadline exceeded"),
	)
	m := listed(t, newTestModel(), []app.Info{
		{Name: mustName(t, "work"), Spec: vm.DefaultSpec(), Err: failure},
		{Name: mustName(t, "dev"), Spec: vm.DefaultSpec()},
	})
	m, _ = update(t, m, tea.WindowSizeMsg{Width: 200, Height: 24})
	got := screen(m)
	want := "> work  stopped  2     4GiB    20GiB  mount: unsupported host path; stop the virtual machine: context deadline exceeded\n" +
		"  dev   stopped  2     4GiB    20GiB\n"
	if !strings.Contains(got, want) {
		t.Errorf("view does not contain the rows\n%s\ngot:\n%s", want, got)
	}
}

func TestViewScrollsToSelection(t *testing.T) {
	t.Parallel()
	var infos []app.Info
	for _, n := range []string{"a0", "a1", "a2", "a3", "a4", "a5", "a6", "a7", "a8", "a9"} {
		infos = append(infos, app.Info{Name: mustName(t, n), Spec: vm.DefaultSpec()})
	}
	m := listed(t, newTestModel(), infos)
	m, _ = update(t, m, tea.WindowSizeMsg{Width: 80, Height: 10})
	m, _ = keys(t, m, "j", "j", "j", "j", "j", "j", "j", "j", "j") // a9
	got := screen(m)
	if lines := strings.Count(got, "\n") + 1; lines > 10 {
		t.Errorf("the view has %d lines in a window of 10:\n%s", lines, got)
	}
	if !strings.Contains(got, "> a9") || strings.Contains(got, "a0 ") {
		t.Errorf("the view does not scroll to the selection:\n%s", got)
	}
}

func TestViewErrorDialog(t *testing.T) {
	t.Parallel()
	work := mustName(t, "work")
	m := listed(t, newTestModel(), twoVMs(t))
	m, _ = update(t, m, tea.WindowSizeMsg{Width: 60, Height: 24})
	m, _ = keys(t, m, "j", "s")
	m, _ = update(t, m, opDoneMsg{name: work, op: opStart, err: errors.New(
		`the guest did not answer on SSH within 5m0s; the console log is in C:\Users\me\.cago\vms\work\console.log`)})
	checkGolden(t, m, "error-dialog")
}
