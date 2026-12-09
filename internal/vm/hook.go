package vm

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/l10n"
)

// HookPoint is a moment in the life of a virtual machine at which hooks run
// (hooks.md §2).
type HookPoint int

// Hook points, in the order in which they occur. The zero value is not a
// valid point.
const (
	// HookPreStart runs on the host before QEMU is started.
	HookPreStart HookPoint = iota + 1
	// HookFirstBoot runs after cloud-init on the first boot only (hooks.md §3).
	HookFirstBoot
	// HookBoot runs after cloud-init on every boot, after HookFirstBoot.
	HookBoot
	// HookReady runs on the host in the background once the virtual machine is
	// running.
	HookReady
	// HookPreStop runs when a stop of the running virtual machine is requested,
	// before the connection to the guest is closed.
	HookPreStop
	// HookPostStop runs on the host once QEMU has exited, for whatever reason.
	HookPostStop
)

// HookPoints returns every hook point, in the order in which they occur.
func HookPoints() []HookPoint {
	return []HookPoint{HookPreStart, HookFirstBoot, HookBoot, HookReady, HookPreStop, HookPostStop}
}

// String returns the stable name of p, as written in hooks.yaml and given
// to hooks in CAGO_HOOK, for example "first-boot".
func (p HookPoint) String() string {
	switch p {
	case HookPreStart:
		return "pre-start"
	case HookFirstBoot:
		return "first-boot"
	case HookBoot:
		return "boot"
	case HookReady:
		return "ready"
	case HookPreStop:
		return "pre-stop"
	case HookPostStop:
		return "post-stop"
	}
	return fmt.Sprintf("HookPoint(%d)", int(p))
}

// valid reports whether p is one of the hook points.
func (p HookPoint) valid() bool { return p >= HookPreStart && p <= HookPostStop }

// AllowsHost reports whether hooks at p may run on the host. Every point
// allows it.
func (p HookPoint) AllowsHost() bool { return p.valid() }

// AllowsGuest reports whether hooks at p may run in the guest, which is
// reachable only at HookFirstBoot, HookBoot and HookPreStop.
func (p HookPoint) AllowsGuest() bool { return p == HookFirstBoot || p == HookBoot || p == HookPreStop }

// BlocksStart reports whether a hook at p that fails stops the start of the
// virtual machine (hooks.md §2.1). Hooks at the other points can only be
// logged.
func (p HookPoint) BlocksStart() bool { return p == HookPreStart || p == HookFirstBoot || p == HookBoot }

// StopHookBudget is how long all hooks of HookPreStop together, and all hooks of
// HookPostStop together, may take (hooks.md §8). It is also the default and
// maximum timeout of a single hook at those points.
const StopHookBudget = 15 * time.Second

// Timeouts of the hooks at the other points (hooks.md §4).
const (
	defaultHookTimeout = 10 * time.Minute
	maxHookTimeout     = 2 * time.Hour
	minHookTimeout     = time.Second
)

// DefaultTimeout returns the timeout of a hook at p that sets none.
func (p HookPoint) DefaultTimeout() time.Duration {
	if p == HookPreStop || p == HookPostStop {
		return StopHookBudget
	}
	return defaultHookTimeout
}

// MaxTimeout returns the largest timeout a hook at p may set.
func (p HookPoint) MaxTimeout() time.Duration {
	if p == HookPreStop || p == HookPostStop {
		return StopHookBudget
	}
	return maxHookTimeout
}

// Hook is a command run at a hook point. Exactly one of Host and Guest is
// set.
type Hook struct {
	// Name identifies the hook in progress reports, logs and errors.
	Name string
	// Host is the program and arguments of a hook that runs on the host.
	Host []string
	// Guest is the script of a hook that runs in the guest, with bash.
	Guest string
	// Timeout bounds the run of the hook; zero means the point's default.
	Timeout time.Duration
}

// TimeoutAt returns how long h may run at p: its Timeout, or the default of
// p if it sets none.
func (h Hook) TimeoutAt(p HookPoint) time.Duration {
	if h.Timeout == 0 {
		return p.DefaultTimeout()
	}
	return h.Timeout
}

// Hooks are the hooks of a virtual machine by point, each list in the order
// in which its hooks run. The zero value has no hooks.
type Hooks map[HookPoint][]Hook

// At returns the hooks at p, in order.
func (h Hooks) At(p HookPoint) []Hook { return h[p] }

// MaxGuestScript is the largest script of a guest hook, in bytes.
const MaxGuestScript = 64 * 1024

// ErrInvalidHooks is matched (errors.Is) by every error of Hooks.Validate.
var ErrInvalidHooks = l10n.NewError(msgInvalidHooks, nil)

var (
	msgInvalidHooks = &i18n.Message{ID: "vm.invalidHooks", Other: "invalid hooks"}
	msgHookPoint    = &i18n.Message{
		ID:          "vm.hookUnknownPoint",
		Description: "Point is the rejected hook point.",
		Other:       "unknown hook point {{.Point}}",
	}
	msgHookNameEmpty = &i18n.Message{
		ID:          "vm.hookNameEmpty",
		Description: "Point is a hook point such as pre-start, as written in hooks.yaml; do not translate it.",
		Other:       "{{.Point}}: a hook has no name",
	}
	msgHookName = &i18n.Message{
		ID:          "vm.hookName",
		Description: "Point is a hook point such as pre-start, as written in hooks.yaml; do not translate it. Name is the rejected name in double quotes; Max is a number. The letters are the ASCII letters a to z.",
		Other:       "{{.Point}}: invalid hook name {{.Name}}: want 1 to {{.Max}} lowercase letters, digits and '-', starting with a letter",
	}
	msgHookDuplicate = &i18n.Message{
		ID:          "vm.hookDuplicate",
		Description: "Point is a hook point such as pre-start, as written in hooks.yaml; do not translate it. Name is a hook name in double quotes.",
		Other:       "{{.Point}}: another hook is already called {{.Name}}",
	}
	msgHookSide = &i18n.Message{
		ID:          "vm.hookSide",
		Description: "Point is a hook point such as pre-start, as written in hooks.yaml; do not translate it. Name is a hook name in double quotes. host and guest are keys of hooks.yaml; do not translate them.",
		Other:       "{{.Point}}: hook {{.Name}} must have exactly one of host and guest",
	}
	msgHookGuestNotAllowed = &i18n.Message{
		ID:          "vm.hookGuestNotAllowed",
		Description: "Point is a hook point such as pre-start, as written in hooks.yaml; do not translate it. Name is a hook name in double quotes. guest and host are keys of hooks.yaml; do not translate them.",
		Other:       "{{.Point}}: hook {{.Name}} cannot run in the guest: at {{.Point}}, only host hooks are allowed",
	}
	msgHookProgram = &i18n.Message{
		ID:          "vm.hookProgram",
		Description: "Point is a hook point such as pre-start, as written in hooks.yaml; do not translate it. Name is a hook name in double quotes. host is a key of hooks.yaml; do not translate it.",
		Other:       "{{.Point}}: hook {{.Name}}: host must start with the program to run",
	}
	msgHookNUL = &i18n.Message{
		ID:          "vm.hookNUL",
		Description: "Point is a hook point such as pre-start, as written in hooks.yaml; do not translate it. Name is a hook name in double quotes. NUL is the character with code 0.",
		Other:       "{{.Point}}: hook {{.Name}} contains a NUL character",
	}
	msgHookScriptEmpty = &i18n.Message{
		ID:          "vm.hookScriptEmpty",
		Description: "Point is a hook point such as pre-start, as written in hooks.yaml; do not translate it. Name is a hook name in double quotes. guest is a key of hooks.yaml; do not translate it.",
		Other:       "{{.Point}}: hook {{.Name}}: the guest script is empty",
	}
	msgHookScriptTooLarge = &i18n.Message{
		ID:          "vm.hookScriptTooLarge",
		Description: "Point is a hook point such as pre-start, as written in hooks.yaml; do not translate it. Name is a hook name in double quotes. Max is a size such as 64KiB.",
		Other:       "{{.Point}}: hook {{.Name}}: the guest script is larger than {{.Max}}",
	}
	msgHookTimeout = &i18n.Message{
		ID:          "vm.hookTimeout",
		Description: "Point is a hook point such as pre-start, as written in hooks.yaml; do not translate it. Name is a hook name in double quotes. Min, Max and Got are durations such as 1s or 2h0m0s.",
		Other:       "{{.Point}}: hook {{.Name}}: timeout must be between {{.Min}} and {{.Max}}, got {{.Got}}",
	}
)

// Validate reports whether h can be run: every hook is at a known point, has
// a valid name that no other hook has, runs on a side its point allows,
// has a program or a non-empty script within MaxGuestScript, contains no
// NUL character and has a timeout of zero or between one second and the
// point's MaxTimeout.
//
// A hook name has the characters of a virtual machine name: 1 to 32
// lowercase ASCII letters, digits and '-', starting with a letter. Unlike a
// virtual machine name, it is never used as a file name, so the Windows
// reserved device names are allowed.
//
// The returned error joins one error for every problem, each matching
// ErrInvalidHooks.
func (h Hooks) Validate() error {
	var errs []error
	seen := map[string]bool{}
	for _, p := range h.points() {
		for _, hk := range h[p] {
			errs = append(errs, hk.validate(p, seen)...)
		}
	}
	return errors.Join(errs...)
}

// points returns the points of h in the order in which they occur; unknown
// points come last, in numeric order.
func (h Hooks) points() []HookPoint {
	points := HookPoints()
	var unknown []HookPoint
	for p := range h {
		if !p.valid() {
			unknown = append(unknown, p)
		}
	}
	slices.Sort(unknown)
	return append(points, unknown...)
}

// validate returns the problems of h at p. seen holds the names of the
// hooks before it; validate adds its own.
func (h Hook) validate(p HookPoint, seen map[string]bool) []error {
	data := l10n.Data{"Point": p.String(), "Name": strconv.Quote(h.Name)}
	invalid := func(m *i18n.Message) error { return l10n.Mark(ErrInvalidHooks, m, data) }
	if !p.valid() {
		return []error{l10n.Mark(ErrInvalidHooks, msgHookPoint, l10n.Data{"Point": strconv.Itoa(int(p))})}
	}
	var errs []error
	switch {
	case h.Name == "":
		errs = append(errs, invalid(msgHookNameEmpty))
	case !validHookName(h.Name):
		errs = append(errs, l10n.Mark(ErrInvalidHooks, msgHookName,
			l10n.Data{"Point": p.String(), "Name": strconv.Quote(h.Name), "Max": strconv.Itoa(maxNameLen)}))
	case seen[h.Name]:
		errs = append(errs, invalid(msgHookDuplicate))
	}
	seen[h.Name] = true

	switch {
	case (h.Host == nil) == (h.Guest == ""):
		errs = append(errs, invalid(msgHookSide))
	case h.Host != nil:
		if len(h.Host) == 0 || h.Host[0] == "" {
			errs = append(errs, invalid(msgHookProgram))
		}
		if slices.ContainsFunc(h.Host, func(arg string) bool { return strings.ContainsRune(arg, 0) }) {
			errs = append(errs, invalid(msgHookNUL))
		}
	default:
		if !p.AllowsGuest() {
			errs = append(errs, invalid(msgHookGuestNotAllowed))
		}
		switch {
		case strings.TrimSpace(h.Guest) == "":
			errs = append(errs, invalid(msgHookScriptEmpty))
		case len(h.Guest) > MaxGuestScript:
			errs = append(errs, l10n.Mark(ErrInvalidHooks, msgHookScriptTooLarge,
				l10n.Data{"Point": p.String(), "Name": strconv.Quote(h.Name), "Max": Size(MaxGuestScript).String()}))
		case strings.ContainsRune(h.Guest, 0):
			errs = append(errs, invalid(msgHookNUL))
		}
	}

	if h.Timeout != 0 && (h.Timeout < minHookTimeout || h.Timeout > p.MaxTimeout()) {
		errs = append(errs, l10n.Mark(ErrInvalidHooks, msgHookTimeout, l10n.Data{
			"Point": p.String(), "Name": strconv.Quote(h.Name),
			"Min": minHookTimeout.String(), "Max": p.MaxTimeout().String(), "Got": h.Timeout.String(),
		}))
	}
	return errs
}

// validHookName reports whether s has the characters of a virtual machine
// name (see ParseName), without the check for reserved device names.
func validHookName(s string) bool {
	if s == "" || len(s) > maxNameLen || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}
