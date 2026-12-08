package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/CagoDev/cago/internal/l10n"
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

func TestViewNewFormErrorsInChinese(t *testing.T) {
	t.Parallel()
	m := listed(t, sized(t, newChineseTestModel()), twoVMs(t))
	m, _ = keys(t, m, "n")
	m = fillForm(t, m, "Work", "0", "4G", "5GiB")
	m, _ = keys(t, m, "tab", "enter")
	checkGolden(t, m, "new-form-errors-zh")
}
