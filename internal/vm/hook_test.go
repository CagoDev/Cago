package vm_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CagoDev/cago/internal/vm"
)

// The hook points as hooks.md §2 lists them, in the order they occur.
var allPoints = []vm.HookPoint{vm.HookPreStart, vm.HookFirstBoot, vm.HookBoot, vm.HookReady, vm.HookPreStop, vm.HookPostStop}

func TestHookPointsAreListedInOrder(t *testing.T) {
	t.Parallel()
	if got := vm.HookPoints(); !slices.Equal(got, allPoints) {
		t.Errorf("HookPoints() = %v, want %v", got, allPoints)
	}
}

func TestHookPointNames(t *testing.T) {
	t.Parallel()
	want := []string{"pre-start", "first-boot", "boot", "ready", "pre-stop", "post-stop"}
	for i, p := range allPoints {
		if got := p.String(); got != want[i] {
			t.Errorf("%d.String() = %q, want %q", int(p), got, want[i])
		}
	}
}

// TestHookPointSides checks the sides of hooks.md §2: pre-start, ready and
// post-stop run on the host only; the others on either side.
func TestHookPointSides(t *testing.T) {
	t.Parallel()
	guest := map[vm.HookPoint]bool{vm.HookFirstBoot: true, vm.HookBoot: true, vm.HookPreStop: true}
	for _, p := range allPoints {
		if !p.AllowsHost() {
			t.Errorf("%v.AllowsHost() = false, want true", p)
		}
		if got := p.AllowsGuest(); got != guest[p] {
			t.Errorf("%v.AllowsGuest() = %v, want %v", p, got, guest[p])
		}
	}
}

// TestHookPointBlocks checks which points can stop a start (hooks.md §2.1).
func TestHookPointBlocks(t *testing.T) {
	t.Parallel()
	blocks := map[vm.HookPoint]bool{vm.HookPreStart: true, vm.HookFirstBoot: true, vm.HookBoot: true}
	for _, p := range allPoints {
		if got := p.BlocksStart(); got != blocks[p] {
			t.Errorf("%v.BlocksStart() = %v, want %v", p, got, blocks[p])
		}
	}
}

// TestHookTimeouts checks the defaults and limits of hooks.md §4.
func TestHookTimeouts(t *testing.T) {
	t.Parallel()
	for _, p := range allPoints {
		wantDefault, wantMax := 10*time.Minute, 2*time.Hour
		if p == vm.HookPreStop || p == vm.HookPostStop {
			wantDefault, wantMax = 15*time.Second, 15*time.Second
		}
		if got := p.DefaultTimeout(); got != wantDefault {
			t.Errorf("%v.DefaultTimeout() = %v, want %v", p, got, wantDefault)
		}
		if got := p.MaxTimeout(); got != wantMax {
			t.Errorf("%v.MaxTimeout() = %v, want %v", p, got, wantMax)
		}
		if got := (vm.Hook{Name: "a", Host: []string{"x"}}).TimeoutAt(p); got != wantDefault {
			t.Errorf("TimeoutAt(%v) without a timeout = %v, want %v", p, got, wantDefault)
		}
		if got := (vm.Hook{Name: "a", Host: []string{"x"}, Timeout: 3 * time.Second}).TimeoutAt(p); got != 3*time.Second {
			t.Errorf("TimeoutAt(%v) with 3s = %v, want 3s", p, got)
		}
	}
	if got := vm.StopHookBudget; got != 15*time.Second {
		t.Errorf("StopHookBudget = %v, want 15s", got)
	}
}

func TestHooksValidate(t *testing.T) {
	t.Parallel()
	host := func(name string, argv ...string) vm.Hook { return vm.Hook{Name: name, Host: argv} }
	guest := func(name, script string) vm.Hook { return vm.Hook{Name: name, Guest: script} }
	tests := []struct {
		name  string
		hooks vm.Hooks
		// want is a part of the message of the error for the problem; ""
		// means valid.
		want string
	}{
		{"none", nil, ""},
		{"empty lists", vm.Hooks{vm.HookBoot: {}}, ""},
		{"every point", vm.Hooks{
			vm.HookPreStart:  {host("check-vpn", "pwsh", "-File", "hooks/check.ps1")},
			vm.HookFirstBoot: {guest("install", "apt-get install -y nodejs"), host("note", `C:\tools\note.exe`)},
			vm.HookBoot:      {guest("docker", "sudo systemctl start docker")},
			vm.HookReady:     {host("notify", "notify")},
			vm.HookPreStop:   {guest("sync", "sync"), host("flush", "flush")},
			vm.HookPostStop:  {host("cleanup", "cleanup")},
		}, ""},
		{"longest name", vm.Hooks{vm.HookBoot: {host("a"+strings.Repeat("b", 31), "x")}}, ""},
		{"reserved device name is fine", vm.Hooks{vm.HookBoot: {host("con", "x")}}, ""},
		{"timeouts at the limits", vm.Hooks{
			vm.HookBoot:     {{Name: "a", Host: []string{"x"}, Timeout: time.Second}, {Name: "b", Host: []string{"x"}, Timeout: 2 * time.Hour}},
			vm.HookPostStop: {{Name: "c", Host: []string{"x"}, Timeout: 15 * time.Second}},
		}, ""},
		{"largest script", vm.Hooks{vm.HookBoot: {guest("a", strings.Repeat("x", 64*1024))}}, ""},

		{"empty name", vm.Hooks{vm.HookBoot: {host("", "x")}}, "name"},
		{"name too long", vm.Hooks{vm.HookBoot: {host("a"+strings.Repeat("b", 32), "x")}}, `"a`},
		{"name starts with a digit", vm.Hooks{vm.HookBoot: {host("1a", "x")}}, `"1a"`},
		{"name with upper case", vm.Hooks{vm.HookBoot: {host("Check", "x")}}, `"Check"`},
		{"name with underscore", vm.Hooks{vm.HookBoot: {host("a_b", "x")}}, `"a_b"`},
		{"duplicate name in one point", vm.Hooks{vm.HookBoot: {host("a", "x"), host("a", "y")}}, `"a"`},
		{"duplicate name across points", vm.Hooks{vm.HookBoot: {host("a", "x")}, vm.HookReady: {host("a", "y")}}, `"a"`},
		{"neither host nor guest", vm.Hooks{vm.HookBoot: {{Name: "a"}}}, `"a"`},
		{"both host and guest", vm.Hooks{vm.HookBoot: {{Name: "a", Host: []string{"x"}, Guest: "y"}}}, `"a"`},
		{"guest at pre-start", vm.Hooks{vm.HookPreStart: {guest("a", "x")}}, "pre-start"},
		{"guest at ready", vm.Hooks{vm.HookReady: {guest("a", "x")}}, "ready"},
		{"guest at post-stop", vm.Hooks{vm.HookPostStop: {guest("a", "x")}}, "post-stop"},
		{"empty program", vm.Hooks{vm.HookBoot: {host("a", "", "arg")}}, `"a"`},
		{"NUL in an argument", vm.Hooks{vm.HookBoot: {host("a", "x", "b\x00c")}}, `"a"`},
		{"empty script", vm.Hooks{vm.HookBoot: {guest("a", "")}}, `"a"`},
		{"blank script", vm.Hooks{vm.HookBoot: {guest("a", " \n\t")}}, `"a"`},
		{"script too large", vm.Hooks{vm.HookBoot: {guest("a", strings.Repeat("x", 64*1024+1))}}, `"a"`},
		{"NUL in a script", vm.Hooks{vm.HookBoot: {guest("a", "echo \x00")}}, `"a"`},
		{"timeout below a second", vm.Hooks{vm.HookBoot: {{Name: "a", Host: []string{"x"}, Timeout: 999 * time.Millisecond}}}, `"a"`},
		{"negative timeout", vm.Hooks{vm.HookBoot: {{Name: "a", Host: []string{"x"}, Timeout: -time.Second}}}, `"a"`},
		{"timeout above the maximum", vm.Hooks{vm.HookBoot: {{Name: "a", Host: []string{"x"}, Timeout: 2*time.Hour + time.Second}}}, "2h0m0s"},
		{"stop timeout above the budget", vm.Hooks{vm.HookPreStop: {{Name: "a", Host: []string{"x"}, Timeout: 16 * time.Second}}}, "15s"},
		{"unknown point", vm.Hooks{vm.HookPoint(99): {host("a", "x")}}, "99"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.hooks.Validate()
			if tt.want == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, vm.ErrInvalidHooks) {
				t.Fatalf("Validate() = %v, want an error matching ErrInvalidHooks", err)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Validate() = %q, want it to contain %q", err, tt.want)
			}
		})
	}
}

// TestHooksValidateReportsEveryProblem checks that several invalid hooks are
// all reported, as Spec.Validate reports every field.
func TestHooksValidateReportsEveryProblem(t *testing.T) {
	t.Parallel()
	err := vm.Hooks{
		vm.HookPreStart: {{Name: "first", Guest: "x"}},
		vm.HookBoot:     {{Name: "second"}},
	}.Validate()
	for _, name := range []string{`"first"`, `"second"`} {
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("Validate() = %v, want it to name %s", err, name)
		}
	}
}

func TestHooksAt(t *testing.T) {
	t.Parallel()
	boot := []vm.Hook{{Name: "a", Guest: "x"}, {Name: "b", Guest: "y"}}
	h := vm.Hooks{vm.HookBoot: boot}
	if got := h.At(vm.HookBoot); !slices.EqualFunc(got, boot, func(a, b vm.Hook) bool { return a.Name == b.Name }) {
		t.Errorf("At(HookBoot) = %v, want %v", got, boot)
	}
	if got := h.At(vm.HookReady); len(got) != 0 {
		t.Errorf("At(HookReady) = %v, want none", got)
	}
	if got := vm.Hooks(nil).At(vm.HookBoot); len(got) != 0 {
		t.Errorf("nil Hooks: At(HookBoot) = %v, want none", got)
	}
}
