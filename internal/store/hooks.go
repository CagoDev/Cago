package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"time"

	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

var msgHookTimeoutSyntax = &i18n.Message{
	ID:          "store.hookTimeoutSyntax",
	Description: "Point is a hook point such as pre-start, as written in hooks.yaml; do not translate it. Name is a hook name and Value the rejected timeout, both in double quotes. 30s, 20m and 1h30m are durations in the syntax of hooks.yaml; do not translate them.",
	Other:       "{{.Point}}: hook {{.Name}}: invalid timeout {{.Value}}: want a duration such as 30s, 20m or 1h30m",
}

var msgHookTimeoutZero = &i18n.Message{
	ID:          "store.hookTimeoutZero",
	Description: "Point is a hook point such as pre-start, as written in hooks.yaml; do not translate it. Name is a hook name and Value the rejected timeout, such as 0s, both in double quotes. 1s is a duration (one second).",
	Other:       "{{.Point}}: hook {{.Name}}: timeout must be at least 1s, got {{.Value}}",
}

// hooksFileV1 is the layout of hooks.yaml in format version 1: the hooks of
// every point, under the name of the point (vm.HookPoint.String).
type hooksFileV1 struct {
	Version   int           `yaml:"version"`
	PreStart  []hookEntryV1 `yaml:"pre-start"`
	FirstBoot []hookEntryV1 `yaml:"first-boot"`
	Boot      []hookEntryV1 `yaml:"boot"`
	Ready     []hookEntryV1 `yaml:"ready"`
	PreStop   []hookEntryV1 `yaml:"pre-stop"`
	PostStop  []hookEntryV1 `yaml:"post-stop"`
}

// points returns the hooks of f by point.
func (f *hooksFileV1) points() map[vm.HookPoint][]hookEntryV1 {
	return map[vm.HookPoint][]hookEntryV1{
		vm.HookPreStart:  f.PreStart,
		vm.HookFirstBoot: f.FirstBoot,
		vm.HookBoot:      f.Boot,
		vm.HookReady:     f.Ready,
		vm.HookPreStop:   f.PreStop,
		vm.HookPostStop:  f.PostStop,
	}
}

// hookEntryV1 is one hook in hooks.yaml in format version 1.
//
// The decoder leaves Host nil if the key is absent and sets it to an empty,
// non-nil slice for host: [], which vm.Hooks.Validate then reports as a
// missing program rather than as a hook without a side (the tests check
// both). Timeout is a pointer so that an absent timeout, the point's
// default, can be told from an empty one, which is an error.
type hookEntryV1 struct {
	Name    string   `yaml:"name"`
	Host    []string `yaml:"host"`
	Guest   string   `yaml:"guest"`
	Timeout *string  `yaml:"timeout"`
}

// LoadHooks reads the hooks of the virtual machine called name from
// vms/<name>/hooks.yaml (hooks.md §4). A missing file means the virtual
// machine has no hooks: the result is nil. So does a missing virtual
// machine, which LoadHooks does not tell apart; callers Load the virtual
// machine first. The hooks returned are valid (vm.Hooks.Validate); an
// invalid file is an error that names the file, and one that matches
// vm.ErrInvalidHooks if the hooks it describes are invalid.
func (s *Store) LoadHooks(name vm.Name) (vm.Hooks, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	path := s.VMPaths(name).Hooks
	data, err := readFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load hooks of virtual machine %s: %w", name, err)
	}
	hooks, err := decodeHooks(data)
	if err != nil {
		return nil, fmt.Errorf("hook configuration %s: %w", path, err)
	}
	return hooks, nil
}

// decodeHooks decodes the contents of hooks.yaml and validates the hooks.
func decodeHooks(data []byte) (vm.Hooks, error) {
	if _, err := readVersion(data); err != nil {
		return nil, err
	}
	// Version 1 is the only format so far.
	var f hooksFileV1
	if err := decodeStrict(data, &f); err != nil {
		return nil, err
	}
	hooks := vm.Hooks{}
	var errs []error
	points := f.points()
	for _, p := range vm.HookPoints() {
		for _, e := range points[p] {
			h, err := e.hook(p)
			if err != nil {
				errs = append(errs, err)
			}
			hooks[p] = append(hooks[p], h)
		}
	}
	// The range checks of the timeouts are Validate's; only their syntax
	// is checked above. Every problem of the file is reported at once.
	errs = append(errs, hooks.Validate())
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return hooks, nil
}

// hook converts e, a hook at p, to a vm.Hook. A timeout that is not a Go
// duration, or that is zero, is an error matching vm.ErrInvalidHooks; the
// rest of the hook is converted all the same.
func (e hookEntryV1) hook(p vm.HookPoint) (vm.Hook, error) {
	h := vm.Hook{Name: e.Name, Host: e.Host, Guest: e.Guest}
	if e.Timeout != nil {
		data := l10n.Data{"Point": p.String(), "Name": strconv.Quote(e.Name), "Value": strconv.Quote(*e.Timeout)}
		d, err := time.ParseDuration(*e.Timeout)
		if err != nil {
			return h, l10n.Mark(vm.ErrInvalidHooks, msgHookTimeoutSyntax, data)
		}
		// A zero vm.Hook.Timeout means the point's default, so Validate
		// cannot tell a written zero from no timeout at all. Negative
		// timeouts are left to its range check.
		if d == 0 {
			return h, l10n.Mark(vm.ErrInvalidHooks, msgHookTimeoutZero, data)
		}
		h.Timeout = d
	}
	return h, nil
}

// MarkFirstBootPending records that the first-boot hooks of the virtual
// machine called name have yet to succeed, by creating the empty marker
// file data/<name>/first-boot-pending (hooks.md §3). Create writes it once,
// for a new virtual machine; an existing marker is kept. The data directory
// must exist: if it does not, the error wraps ErrNotFound.
func (s *Store) MarkFirstBootPending(name vm.Name) (err error) {
	defer wrapErr(&err, "mark first boot of virtual machine %s", name)
	if err := checkName(name); err != nil {
		return err
	}
	// Written and synced like every other file, so that a crash right
	// after Create cannot lose the marker and skip the first-boot hooks.
	return notFound(writeFileAtomic(s.VMPaths(name).FirstBootPending, nil), name)
}

// FirstBootPending reports whether the first-boot hooks of the virtual
// machine called name have yet to succeed, that is whether its marker file
// exists. A virtual machine created before hooks existed has no marker.
func (s *Store) FirstBootPending(name vm.Name) (bool, error) {
	if err := checkName(name); err != nil {
		return false, err
	}
	_, err := os.Stat(s.VMPaths(name).FirstBootPending)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	}
	return false, fmt.Errorf("check first boot of virtual machine %s: %w", name, err)
}

// ClearFirstBootPending removes the first-boot marker of the virtual machine
// called name, once its first-boot hooks have succeeded. A missing marker is
// not an error.
func (s *Store) ClearFirstBootPending(name vm.Name) (err error) {
	defer wrapErr(&err, "clear first boot of virtual machine %s", name)
	if err := checkName(name); err != nil {
		return err
	}
	path := s.VMPaths(name).FirstBootPending
	// Another process may have the file open for a moment, as with every
	// file the store replaces.
	return retry(func() error {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	})
}
