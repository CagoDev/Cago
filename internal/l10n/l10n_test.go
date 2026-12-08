package l10n_test

import (
	"testing"
	"testing/fstest"

	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/l10n"
)

var msgCreated = &i18n.Message{ID: "test.created", Other: "Created {{.Name}}"}

func TestEnglishByDefault(t *testing.T) {
	t.Parallel()
	got := l10n.New().Text(msgCreated, l10n.Data{"Name": "dev"})
	if want := "Created dev"; got != want {
		t.Errorf("Text = %q, want %q", got, want)
	}
}

// testLocales holds a Chinese translation of msgCreated only.
var testLocales = fstest.MapFS{
	"active.zh-CN.toml": {Data: []byte("[\"test.created\"]\nother = \"已创建 {{.Name}}\"\n")},
}

func TestTranslation(t *testing.T) {
	t.Parallel()
	got := l10n.NewFromFS(t, testLocales, "zh-CN").Text(msgCreated, l10n.Data{"Name": "dev"})
	if want := "已创建 dev"; got != want {
		t.Errorf("Text = %q, want %q", got, want)
	}
}

func TestMissingTranslationFallsBackToEnglish(t *testing.T) {
	t.Parallel()
	msg := &i18n.Message{ID: "test.untranslated", Other: "Deleted {{.Name}}"}
	got := l10n.NewFromFS(t, testLocales, "zh-CN").Text(msg, l10n.Data{"Name": "dev"})
	if want := "Deleted dev"; got != want {
		t.Errorf("Text = %q, want %q", got, want)
	}
}

func TestLanguagePreferences(t *testing.T) {
	t.Parallel()
	const en, zh = "Created dev", "已创建 dev"
	for _, tc := range []struct {
		preferred []string
		want      string
	}{
		{nil, en},
		{[]string{"en"}, en},
		{[]string{"fr"}, en},
		{[]string{"zh-CN"}, zh},
		{[]string{"zh"}, zh},
		{[]string{"zh-Hans"}, zh},
		{[]string{"fr", "zh-CN"}, zh},
		{[]string{"en-US", "zh-CN"}, en},
		{[]string{"", "zh-CN"}, zh},
		{[]string{"not a tag!", "zh-CN"}, zh},
		// POSIX locale names, as in LANG and LC_ALL.
		{[]string{"zh_CN.UTF-8"}, zh},
		{[]string{"zh_CN.UTF-8@pinyin"}, zh},
		{[]string{"C", "zh-CN"}, zh},
		{[]string{"POSIX", "zh-CN"}, zh},
		{[]string{"C.UTF-8", "zh-CN"}, zh},
	} {
		got := l10n.NewFromFS(t, testLocales, tc.preferred...).Text(msgCreated, l10n.Data{"Name": "dev"})
		if got != tc.want {
			t.Errorf("preferred %q: Text = %q, want %q", tc.preferred, got, tc.want)
		}
	}
}

func TestPlural(t *testing.T) {
	t.Parallel()
	msg := &i18n.Message{ID: "test.waiting", One: "Waiting for {{.Count}} operation of {{.Name}}", Other: "Waiting for {{.Count}} operations of {{.Name}}"}
	loc := l10n.New()
	for n, want := range map[int]string{
		0: "Waiting for 0 operations of dev",
		1: "Waiting for 1 operation of dev",
		2: "Waiting for 2 operations of dev",
	} {
		if got := loc.Plural(msg, n, l10n.Data{"Name": "dev"}); got != want {
			t.Errorf("Plural(%d) = %q, want %q", n, got, want)
		}
	}
	if got, want := loc.Plural(msg, 1, nil), "Waiting for 1 operation of <no value>"; got != want {
		t.Errorf("Plural(1, nil) = %q, want %q", got, want)
	}
}

func TestBrokenTranslationFallsBackToEnglish(t *testing.T) {
	t.Parallel()
	broken := fstest.MapFS{
		"active.zh-CN.toml": {Data: []byte("[\"test.created\"]\nother = \"已创建 {{.Name\"\n")},
	}
	got := l10n.NewFromFS(t, broken, "zh-CN").Text(msgCreated, l10n.Data{"Name": "dev"})
	if want := "Created dev"; got != want {
		t.Errorf("Text = %q, want %q", got, want)
	}
}
