package l10n_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"testing/fstest"

	"github.com/CagoDev/cago/internal/l10n"
)

// encodeLocales has the English source file next to the translation, as
// the embedded files do: a decoded error finds its message by ID.
var encodeLocales = fstest.MapFS{
	"active.en.toml": {Data: []byte(`["test.start"]
other = "Could not start {{.Name}}"

["test.nodisk"]
other = "the disk {{.Path}} is missing"

["l10n.cause"]
other = "{{.Message}}: {{.Cause}}"
`)},
	"active.zh-CN.toml": errorLocales["active.zh-CN.toml"],
}

// roundTrip encodes err, passes it through JSON and decodes it.
func roundTrip(t *testing.T, err error) error {
	t.Helper()
	data, jerr := json.Marshal(l10n.Encode(err))
	if jerr != nil {
		t.Fatal(jerr)
	}
	var e *l10n.Encoded
	if jerr := json.Unmarshal(data, &e); jerr != nil {
		t.Fatal(jerr)
	}
	return l10n.Decode(e)
}

func TestEncodeRoundTrip(t *testing.T) {
	t.Parallel()
	inner := l10n.NewError(msgNoDisk, l10n.Data{"Path": `C:\d.qcow2`})
	plain := errors.New("boom")
	for _, tc := range []struct {
		name string
		err  error
		zh   string
	}{
		{"plain", plain, "boom"},
		{"message", inner, `磁盘 C:\d.qcow2 不存在`},
		{"wrap", l10n.Wrap(plain, msgStart, l10n.Data{"Name": "dev"}), "无法启动 dev：boom"},
		{"prefix", l10n.Wrap(fmt.Errorf("boot: %w", inner), msgStart, l10n.Data{"Name": "dev"}), `无法启动 dev：boot: 磁盘 C:\d.qcow2 不存在`},
		{"wrapper not a prefix", fmt.Errorf("%w (retried)", inner), `the disk C:\d.qcow2 is missing (retried)`},
		{"join", errors.Join(inner, plain), "磁盘 C:\\d.qcow2 不存在\nboom"},
		{"mark", l10n.Mark(plain, msgNoDisk, l10n.Data{"Path": "x"}), "磁盘 x 不存在"},
	} {
		got := roundTrip(t, tc.err)
		if got.Error() != tc.err.Error() {
			t.Errorf("%s: decoded Error() = %q, want %q", tc.name, got.Error(), tc.err.Error())
		}
		if s := l10n.NewFromFS(t, encodeLocales, "zh-CN").Error(got); s != tc.zh {
			t.Errorf("%s: Localizer.Error(decoded) = %q, want %q", tc.name, s, tc.zh)
		}
	}
}

func TestEncodeNil(t *testing.T) {
	t.Parallel()
	if e := l10n.Encode(nil); e != nil {
		t.Errorf("Encode(nil) = %+v, want nil", e)
	}
	if err := l10n.Decode(nil); err != nil {
		t.Errorf("Decode(nil) = %v, want nil", err)
	}
}

func TestDecodeUnknownMessage(t *testing.T) {
	t.Parallel()
	// A message that this program does not know, written by another
	// version of Cago, is shown in the English recorded with it.
	e := &l10n.Encoded{ID: "test.fromTheFuture", Text: "Could not frobnicate dev", Cause: &l10n.Encoded{Text: "boom"}}
	err := l10n.Decode(e)
	if got, want := l10n.NewFromFS(t, encodeLocales, "zh-CN").Error(err), "Could not frobnicate dev：boom"; got != want {
		t.Errorf("Localizer.Error = %q, want %q", got, want)
	}
	if got, want := err.Error(), "Could not frobnicate dev: boom"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

func TestRestore(t *testing.T) {
	t.Parallel()
	inner := l10n.NewError(msgNoDisk, l10n.Data{"Path": "x"})
	loc := l10n.NewFromFS(t, encodeLocales, "zh-CN")
	for _, tc := range []struct {
		name string
		enc  *l10n.Encoded
		text string
		want string // "" means a nil error
	}{
		{"encoded form", l10n.Encode(inner), "the disk x is missing", "磁盘 x 不存在"},
		{"text only, as from an older Cago", nil, "boom", "boom"},
		{"nothing", nil, "", ""},
		{"empty encoded form", &l10n.Encoded{}, "", ""},
		{"empty encoded form and text", &l10n.Encoded{}, "boom", "boom"},
		{"empty message", l10n.Encode(errors.New("")), "", ""},
	} {
		err := l10n.Restore(tc.enc, tc.text)
		if tc.want == "" {
			if err != nil {
				t.Errorf("%s: Restore = %q, want nil", tc.name, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: Restore = nil, want %q", tc.name, tc.want)
		} else if got := loc.Error(err); got != tc.want {
			t.Errorf("%s: Restore renders %q, want %q", tc.name, got, tc.want)
		}
	}
}
