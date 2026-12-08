package store_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/CagoDev/cago/internal/store"
)

// writeFile writes content to path, creating parent directories.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadConfigRejectsInvalidFiles(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		content string
	}{
		{"unknown key", "version: 1\ncpu: 2\n"},
		{"missing version", "{}\n"},
		{"empty file", ""},
		{"version zero", "version: 0\n"},
		{"version not a number", "version: one\n"},
		{"malformed YAML", "version: [1\n"},
		{"not a mapping", "- version: 1\n"},
		{"fractional version", "version: 1.5\n"},
		{"float version", "version: 1.0\n"},
		{"quoted version", "version: \"1\"\n"},
		{"hexadecimal version", "version: 0x1\n"},
		{"second document", "version: 1\n---\nversion: 1\n"},
		{"alias version", "a: &v 1\nversion: *v\n"},
		{"merge key", "<<: {version: 1}\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, home := newStore(t)
			writeFile(t, filepath.Join(home, "config.yaml"), tt.content)
			_, err := s.LoadConfig()
			if err == nil {
				t.Fatalf("LoadConfig(%q) succeeded, want error", tt.content)
			}
			t.Logf("LoadConfig error: %v", err)
		})
	}
}

func TestLoadConfigNewerVersionIsUnsupported(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	writeFile(t, filepath.Join(home, "config.yaml"), "version: 2\n")
	_, err := s.LoadConfig()
	if !errors.Is(err, store.ErrUnsupportedVersion) {
		t.Errorf("LoadConfig error = %v, want ErrUnsupportedVersion", err)
	}
}

func TestLoadConfigAcceptsVersion1(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	writeFile(t, filepath.Join(home, "config.yaml"), "version: 1\n")
	if _, err := s.LoadConfig(); err != nil {
		t.Errorf("LoadConfig: %v", err)
	}
}

func TestLoadConfigMissingFileReturnsDefaults(t *testing.T) {
	t.Parallel()
	home := filepath.Join(t.TempDir(), "not-yet-created")
	s, err := store.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got != (store.Config{}) {
		t.Errorf("LoadConfig = %+v, want defaults", got)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Errorf("LoadConfig created the data directory (stat error %v)", err)
	}
}
