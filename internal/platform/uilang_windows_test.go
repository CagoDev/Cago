package platform_test

import (
	"testing"

	"golang.org/x/text/language"

	"github.com/CagoDev/cago/internal/platform"
)

func TestUILanguages(t *testing.T) {
	t.Parallel()
	langs := platform.UILanguages()
	if len(langs) == 0 {
		t.Fatal("UILanguages returned no language; Windows always has a display language")
	}
	for _, l := range langs {
		if _, err := language.Parse(l); err != nil {
			t.Errorf("UILanguages returned %q, which is not a BCP 47 tag: %v", l, err)
		}
	}
}
