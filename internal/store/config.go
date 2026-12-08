package store

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
)

// Config is the global configuration stored in config.yaml. It has no
// settings yet; the zero value is the default.
type Config struct{}

// configFileV1 is the layout of config.yaml in format version 1.
type configFileV1 struct {
	Version int `yaml:"version"`
}

// LoadConfig reads config.yaml. A missing file yields the default Config.
func (s *Store) LoadConfig() (Config, error) {
	path := filepath.Join(s.home, configFile)
	data, err := readFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Config{}, nil
	}
	if err != nil {
		return Config{}, fmt.Errorf("read global configuration: %w", err)
	}
	cfg, err := decodeConfig(data)
	if err != nil {
		return Config{}, fmt.Errorf("global configuration %s: %w", path, err)
	}
	return cfg, nil
}

// decodeConfig decodes the contents of config.yaml.
func decodeConfig(data []byte) (Config, error) {
	if _, err := readVersion(data); err != nil {
		return Config{}, err
	}
	// Version 1 is the only format so far.
	var f configFileV1
	if err := decodeStrict(data, &f); err != nil {
		return Config{}, err
	}
	return Config{}, nil
}
