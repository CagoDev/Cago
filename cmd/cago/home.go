package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/platform"
)

// homeEnv is the environment variable that overrides the data directory
// (architecture §4.8.1).
const homeEnv = "CAGO_HOME"

// The errors about the data directory. The reason, an error of the system,
// follows each of them.
var (
	msgNoDataDir = &i18n.Message{
		ID:          "main.noDataDir",
		Description: "Error: the user's home directory, in which the data directory .cago is kept, is unknown. Env is the name of the environment variable that chooses the data directory instead. The reason follows after a colon.",
		Other:       "the data directory cannot be determined (set {{.Env}} to choose one)",
	}
	msgDataDir = &i18n.Message{
		ID:          "main.dataDir",
		Description: "Error: the data directory of cago cannot be created or opened. The reason follows after a colon.",
		Other:       "data directory",
	}
)

// dataDir returns the path of the data directory: $CAGO_HOME if it is set
// and not empty, else .cago in the user's home directory. lookupEnv and
// userHomeDir are os.LookupEnv and os.UserHomeDir outside tests.
func dataDir(lookupEnv func(string) (string, bool), userHomeDir func() (string, error)) (string, error) {
	if dir, ok := lookupEnv(homeEnv); ok && dir != "" {
		return dir, nil
	}
	home, err := userHomeDir()
	if err != nil {
		return "", l10n.Wrap(err, msgNoDataDir, l10n.Data{"Env": homeEnv})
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
			return "", l10n.Wrap(err, msgDataDir, nil)
		}
		if err := restrict(dir); err != nil {
			return "", l10n.Wrap(err, msgDataDir, nil)
		}
	case err != nil:
		return "", l10n.Wrap(err, msgDataDir, nil)
	}
	home, err := platform.CanonicalPath(dir)
	if err != nil {
		return "", l10n.Wrap(err, msgDataDir, nil)
	}
	return home, nil
}
