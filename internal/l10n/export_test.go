package l10n

import (
	"io/fs"
	"testing"
)

// NewFromFS returns a Localizer that reads the message files active.*.toml
// in the root of fsys instead of the embedded ones.
func NewFromFS(t *testing.T, fsys fs.FS, preferred ...string) *Localizer {
	t.Helper()
	b, err := loadBundle(fsys, ".")
	if err != nil {
		t.Fatal(err)
	}
	return newLocalizer(b, preferred)
}
