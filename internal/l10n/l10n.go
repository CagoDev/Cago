// Package l10n translates the messages that Cago shows to the user.
//
// Messages are declared where they arise, as go-i18n messages whose Other
// (and, for plurals, One and so on) field holds the English text:
//
//	var msgCreated = &i18n.Message{ID: "tui.created", Other: "Created {{.Name}}"}
//
// The English source file locales/active.en.toml is generated from these
// declarations with goi18n extract; the translations live next to it in
// locales/active.<language>.toml. A Localizer renders a message in the
// language chosen when it was created, falling back to English for messages
// that have no translation.
package l10n

import (
	"embed"
	"errors"
	"io/fs"
	"path"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
)

// Data holds the values of a message's template fields, such as "Name" for
// "Created {{.Name}}".
type Data = map[string]any

//go:embed locales/active.*.toml
var locales embed.FS

// embedded is the bundle of the translations built into the program. It is
// loaded once and never modified afterwards.
var embedded = sync.OnceValue(func() *i18n.Bundle {
	b, err := loadBundle(locales, "locales")
	if err != nil {
		// The files are part of the program and checked by its tests.
		panic("l10n: " + err.Error())
	}
	return b
})

// loadBundle returns a bundle with English as its default language and the
// message files active.*.toml found in dir of fsys.
func loadBundle(fsys fs.FS, dir string) (*i18n.Bundle, error) {
	b := i18n.NewBundle(language.English)
	b.RegisterUnmarshalFunc("toml", toml.Unmarshal)
	paths, err := fs.Glob(fsys, path.Join(dir, "active.*.toml"))
	if err != nil {
		return nil, err
	}
	for _, p := range paths {
		if _, err := b.LoadMessageFileFS(fsys, p); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// Localizer renders messages in one language. It is safe for concurrent use.
type Localizer struct {
	loc *i18n.Localizer
	// english renders a message whose translation cannot be rendered.
	english *i18n.Localizer
}

// New returns a Localizer for the first of the preferred languages that has
// translations, or for English if none has. Each preference is a BCP 47
// language tag such as "zh-CN" or a POSIX locale name such as "zh_CN.UTF-8".
func New(preferred ...string) *Localizer {
	return newLocalizer(embedded(), preferred)
}

func newLocalizer(b *i18n.Bundle, preferred []string) *Localizer {
	tags := make([]string, 0, len(preferred))
	for _, p := range preferred {
		if t := languageTag(p); t != "" {
			tags = append(tags, t)
		}
	}
	return &Localizer{
		loc:     i18n.NewLocalizer(b, tags...),
		english: i18n.NewLocalizer(b, language.English.String()),
	}
}

// languageTag converts a POSIX locale name such as "zh_CN.UTF-8" to a BCP
// 47 language tag ("zh-CN") and returns other values unchanged. The POSIX
// locales "C" and "POSIX" name no language and yield "".
func languageTag(s string) string {
	if i := strings.IndexAny(s, ".@"); i >= 0 {
		s = s[:i]
	}
	if s == "C" || s == "POSIX" {
		return ""
	}
	return strings.ReplaceAll(s, "_", "-")
}

// Text renders m with the template fields in data, which may be nil.
func (l *Localizer) Text(m *i18n.Message, data Data) string {
	return l.localize(&i18n.LocalizeConfig{DefaultMessage: m, TemplateData: data})
}

// Plural renders the plural form of m that fits count, such as One or
// Other in English. The template field "Count" holds count; the other
// fields are those in data, which may be nil.
func (l *Localizer) Plural(m *i18n.Message, count int, data Data) string {
	fields := Data{"Count": count}
	for k, v := range data {
		fields[k] = v
	}
	return l.localize(&i18n.LocalizeConfig{DefaultMessage: m, TemplateData: fields, PluralCount: count})
}

// localize renders lc in the language of l. A message without a translation
// is rendered in English; so is a message whose translation fails to
// render. If even the English text fails, the message ID is returned.
func (l *Localizer) localize(lc *i18n.LocalizeConfig) string {
	s, err := l.loc.Localize(lc)
	if err == nil || errors.As(err, new(*i18n.MessageNotFoundErr)) {
		return s
	}
	if s, err := l.english.Localize(lc); err == nil {
		return s
	}
	return lc.DefaultMessage.ID
}
