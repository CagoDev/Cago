package l10n_test

import (
	"errors"
	"fmt"
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/l10n"
)

var (
	msgStart  = &i18n.Message{ID: "test.start", Other: "Could not start {{.Name}}"}
	msgNoDisk = &i18n.Message{ID: "test.nodisk", Other: "the disk {{.Path}} is missing"}
)

// errorLocales translates the messages above and the separator between an
// error and its cause.
var errorLocales = fstest.MapFS{
	"active.zh-CN.toml": {Data: []byte(`["test.start"]
other = "无法启动 {{.Name}}"

["test.nodisk"]
other = "磁盘 {{.Path}} 不存在"

["l10n.cause"]
other = "{{.Message}}：{{.Cause}}"
`)},
}

func TestErrorIsEnglish(t *testing.T) {
	t.Parallel()
	err := l10n.Wrap(fs.ErrNotExist, msgStart, l10n.Data{"Name": "dev"})
	if got, want := err.Error(), "Could not start dev: file does not exist"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Error("errors.Is(err, fs.ErrNotExist) = false, want true")
	}
	if got, want := l10n.NewError(msgStart, l10n.Data{"Name": "dev"}).Error(), "Could not start dev"; got != want {
		t.Errorf("Error() without cause = %q, want %q", got, want)
	}
}

func TestLocalizeError(t *testing.T) {
	t.Parallel()
	inner := l10n.NewError(msgNoDisk, l10n.Data{"Path": `C:\d.qcow2`})
	outer := l10n.Wrap(inner, msgStart, l10n.Data{"Name": "dev"})
	plain := errors.New("boom")
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"chain", outer, `无法启动 dev：磁盘 C:\d.qcow2 不存在`},
		{"untranslated cause", l10n.Wrap(plain, msgStart, l10n.Data{"Name": "dev"}), "无法启动 dev：boom"},
		{"plain", plain, "boom"},
		{"English wrapper", fmt.Errorf("create dev: %w", inner), `create dev: 磁盘 C:\d.qcow2 不存在`},
		{"wrapper not a prefix", fmt.Errorf("%w (retried)", inner), `the disk C:\d.qcow2 is missing (retried)`},
		{"joined", errors.Join(inner, plain, outer), "磁盘 C:\\d.qcow2 不存在\nboom\n无法启动 dev：磁盘 C:\\d.qcow2 不存在"},
	} {
		if got := l10n.NewFromFS(t, errorLocales, "zh-CN").Error(tc.err); got != tc.want {
			t.Errorf("%s: Error = %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := l10n.NewFromFS(t, errorLocales, "zh-CN").Error(nil); got != "" {
		t.Errorf("Error(nil) = %q, want empty", got)
	}
}
