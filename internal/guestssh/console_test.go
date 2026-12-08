package guestssh_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/CagoDev/cago/internal/guestssh"
)

func TestConsoleRejectsFilesThatAreNotTerminals(t *testing.T) {
	t.Parallel()
	f, err := os.Create(filepath.Join(t.TempDir(), "not-a-console"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	console := guestssh.Console(f, f, "xterm")
	if console.Type != "xterm" {
		t.Errorf("Type = %q, want %q", console.Type, "xterm")
	}
	if _, err := console.MakeRaw(); err == nil {
		t.Error("MakeRaw on a regular file succeeded, want an error")
	}
	if _, _, err := console.Size(); err == nil {
		t.Error("Size on a regular file succeeded, want an error")
	}
}
