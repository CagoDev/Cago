package tui

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

// newChineseTestModel is newTestModel with the Simplified Chinese
// translations, whose characters are two columns wide.
func newChineseTestModel() model {
	return newModel(l10n.New("zh-CN"), func(r request) tea.Cmd {
		return func() tea.Msg { return r }
	})
}

func TestViewListInChinese(t *testing.T) {
	t.Parallel()
	m := listed(t, sized(t, newChineseTestModel()), twoVMs(t))
	checkGolden(t, m, "list-zh")
}

func TestViewMultiLineErrorsUseTheTranslatedSeparator(t *testing.T) {
	t.Parallel()
	// Several failures, each on its own line, are shown on one line joined
	// with the translated separator, in the table, the status line and the
	// warning line alike.
	joined := errors.Join(errors.New("first failure"), errors.New("second failure"))
	work := mustName(t, "work")
	m := sized(t, newChineseTestModel())
	m, _ = update(t, m, listedMsg{seq: 1, infos: []app.Info{{Name: work, Spec: vm.DefaultSpec(), Err: joined}},
		problems: []error{joined}})
	m, _ = keys(t, m, "s")
	m, _ = update(t, m, opDoneMsg{name: work, op: opStart, err: joined})
	m, _ = update(t, m, tea.WindowSizeMsg{Width: 200, Height: 24})
	got := screen(m)
	// The table row, the warning line and the status line; the error
	// dialog shows the failures on lines of their own.
	if n := strings.Count(got, "first failure；second failure"); n != 3 || strings.Contains(got, "first failure; second") {
		t.Errorf("%d lines join the failures with \"；\", want 3 (table, warning, status); view:\n%s", n, got)
	}
}

func TestViewNewFormErrorsInChinese(t *testing.T) {
	t.Parallel()
	m := listed(t, sized(t, newChineseTestModel()), twoVMs(t))
	m, _ = keys(t, m, "n")
	m = fillForm(t, m, "Work", "0", "4G", "5GiB")
	m, _ = keys(t, m, "tab", "enter")
	checkGolden(t, m, "new-form-errors-zh")
}
