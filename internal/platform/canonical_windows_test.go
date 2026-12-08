package platform_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CagoDev/cago/internal/platform"
	"golang.org/x/sys/windows"
)

func canonicalPath(t *testing.T, path string) string {
	t.Helper()
	got, err := platform.CanonicalPath(path)
	if err != nil {
		t.Fatalf("CanonicalPath(%q): %v", path, err)
	}
	return got
}

func TestCanonicalPathUnifiesSpellings(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "Cago Home")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	want := canonicalPath(t, dir)

	spellings := map[string]string{
		"trailing separator": dir + `\`,
		"long path prefix":   `\\?\` + dir,
		"other case":         strings.ToUpper(dir),
		"dot segments":       dir + `\..\Cago Home\.`,
	}
	if short, ok := shortPath(dir); ok {
		spellings["8.3 short name"] = short
	}
	if link := filepath.Join(t.TempDir(), "link"); os.Symlink(dir, link) == nil {
		spellings["symbolic link"] = link
	}
	for name, path := range spellings {
		if got := canonicalPath(t, path); got != want {
			t.Errorf("%s: CanonicalPath(%q) = %q, want %q", name, path, got, want)
		}
	}
}

// shortPath returns the 8.3 short form of path if the volume has one.
func shortPath(path string) (string, bool) {
	long, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", false
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetShortPathName(long, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 {
		return "", false
	}
	short := windows.UTF16ToString(buf[:n])
	return short, short != path
}

func TestCanonicalPathIsPlainAbsolutePath(t *testing.T) {
	t.Parallel()

	// t.TempDir is on a drive, so the result must look like X:\...\name.
	dir := t.TempDir()
	got := canonicalPath(t, dir)
	if len(got) < 4 || got[1:3] != `:\` || !strings.EqualFold(filepath.Base(got), filepath.Base(dir)) {
		t.Errorf("CanonicalPath(%q) = %q, want a drive path without long path prefix or trailing separator", dir, got)
	}
}

func TestCanonicalPathMissing(t *testing.T) {
	t.Parallel()

	_, err := platform.CanonicalPath(filepath.Join(t.TempDir(), "missing"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("CanonicalPath(missing) = %v, want fs.ErrNotExist", err)
	}
}
