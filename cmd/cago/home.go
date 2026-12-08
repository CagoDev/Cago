package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/CagoDev/cago/internal/platform"
)

// homeEnv is the environment variable that overrides the data directory
// (architecture §4.8.1).
const homeEnv = "CAGO_HOME"

// dataDir returns the path of the data directory: $CAGO_HOME if it is set
// and not empty, else .cago in the user's home directory. lookupEnv and
// userHomeDir are os.LookupEnv and os.UserHomeDir outside tests.
func dataDir(lookupEnv func(string) (string, bool), userHomeDir func() (string, error)) (string, error) {
	if dir, ok := lookupEnv(homeEnv); ok && dir != "" {
		return dir, nil
	}
	home, err := userHomeDir()
	if err != nil {
		return "", fmt.Errorf("data directory: %w (set %s to choose one)", err, homeEnv)
	}
	return filepath.Join(home, ".cago"), nil
}

// openDataDir returns the canonical path of the data directory dir, from
// which the agents' pipe names are derived. If dir does not exist,
// openDataDir creates it and makes it accessible to the current user only
// with restrict (platform.RestrictToCurrentUser outside tests); a
// directory that exists already, chosen by the user, is left as it is.
func openDataDir(dir string, restrict func(path string) error) (string, error) {
	_, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", fmt.Errorf("data directory: %w", err)
		}
		if err := restrict(dir); err != nil {
			return "", fmt.Errorf("data directory: %w", err)
		}
	case err != nil:
		return "", fmt.Errorf("data directory: %w", err)
	}
	home, err := platform.CanonicalPath(dir)
	if err != nil {
		return "", fmt.Errorf("data directory: %w", err)
	}
	return home, nil
}
