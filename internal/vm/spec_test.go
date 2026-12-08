package vm_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

func TestDefaultSpec(t *testing.T) {
	t.Parallel()
	want := vm.Spec{CPUs: 2, Memory: 4 * vm.GiB, Disk: 20 * vm.GiB}
	got := vm.DefaultSpec()
	if got != want {
		t.Errorf("DefaultSpec() = %+v, want %+v", got, want)
	}
	if err := got.Validate(); err != nil {
		t.Errorf("DefaultSpec().Validate() = %v, want nil", err)
	}
}

func TestSpecValidate(t *testing.T) {
	t.Parallel()
	valid := vm.DefaultSpec()
	with := func(f func(*vm.Spec)) vm.Spec {
		s := valid
		f(&s)
		return s
	}
	tests := []struct {
		name    string
		spec    vm.Spec
		wantErr bool
	}{
		{"minimum", vm.Spec{CPUs: 1, Memory: 512 * vm.MiB, Disk: 10 * vm.GiB}, false},
		{"maximum", vm.Spec{CPUs: 128, Memory: vm.TiB, Disk: 16 * vm.TiB}, false},
		{"zero CPUs", with(func(s *vm.Spec) { s.CPUs = 0 }), true},
		{"negative CPUs", with(func(s *vm.Spec) { s.CPUs = -1 }), true},
		{"too many CPUs", with(func(s *vm.Spec) { s.CPUs = 129 }), true},
		{"memory below minimum", with(func(s *vm.Spec) { s.Memory = 512*vm.MiB - 1 }), true},
		{"memory above maximum", with(func(s *vm.Spec) { s.Memory = vm.TiB + 1 }), true},
		{"disk below minimum", with(func(s *vm.Spec) { s.Disk = 10*vm.GiB - 1 }), true},
		{"disk above maximum", with(func(s *vm.Spec) { s.Disk = 16*vm.TiB + 1 }), true},
		{"zero value", vm.Spec{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.spec.Validate()
			if tt.wantErr && !errors.Is(err, vm.ErrInvalidSpec) {
				t.Errorf("Validate(%+v) = %v, want ErrInvalidSpec", tt.spec, err)
			}
			if !tt.wantErr && err != nil {
				t.Errorf("Validate(%+v) = %v, want nil", tt.spec, err)
			}
		})
	}
}

func TestSpecValidateUpdate(t *testing.T) {
	t.Parallel()
	old := vm.Spec{CPUs: 2, Memory: 4 * vm.GiB, Disk: 20 * vm.GiB}
	tests := []struct {
		name    string
		next    vm.Spec
		wantErr error
	}{
		{"unchanged", old, nil},
		{"grow disk", vm.Spec{CPUs: 2, Memory: 4 * vm.GiB, Disk: 30 * vm.GiB}, nil},
		{"fewer CPUs and less memory", vm.Spec{CPUs: 1, Memory: 1 * vm.GiB, Disk: 20 * vm.GiB}, nil},
		{"shrink disk", vm.Spec{CPUs: 2, Memory: 4 * vm.GiB, Disk: 20*vm.GiB - vm.MiB}, vm.ErrDiskShrink},
		{"invalid new spec", vm.Spec{CPUs: 0, Memory: 4 * vm.GiB, Disk: 20 * vm.GiB}, vm.ErrInvalidSpec},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := old.ValidateUpdate(tt.next)
			if tt.wantErr == nil && err != nil {
				t.Errorf("ValidateUpdate(%+v) = %v, want nil", tt.next, err)
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("ValidateUpdate(%+v) = %v, want %v", tt.next, err, tt.wantErr)
			}
		})
	}
}

func TestSpecJSON(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(vm.DefaultSpec())
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"cpus":2,"memory":"4GiB","disk":"20GiB"}`; string(b) != want {
		t.Errorf("Marshal(DefaultSpec()) = %s, want %s", b, want)
	}
}

func TestSpecYAMLTags(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeFor[vm.Spec]()
	for field, want := range map[string]string{"CPUs": "cpus", "Memory": "memory", "Disk": "disk"} {
		f, ok := typ.FieldByName(field)
		if !ok {
			t.Fatalf("Spec has no field %s", field)
		}
		if got := f.Tag.Get("yaml"); got != want {
			t.Errorf("Spec.%s yaml tag = %q, want %q", field, got, want)
		}
	}
}

func TestSpecValidateZeroReportsEveryField(t *testing.T) {
	t.Parallel()
	err := vm.Spec{}.Validate()
	if !errors.Is(err, vm.ErrInvalidSpec) {
		t.Fatalf("Validate(zero) = %v, want ErrInvalidSpec", err)
	}
	for _, field := range []string{"CPUs", "memory", "disk"} {
		if !strings.Contains(err.Error(), field) {
			t.Errorf("Validate(zero) = %q, want it to mention %s", err, field)
		}
	}
}

func TestSpecValidateReportsEachProblemOnItsOwnLine(t *testing.T) {
	t.Parallel()
	err := vm.Spec{}.Validate()
	want := "CPUs must be between 1 and 128, got 0\n" +
		"memory must be between 512MiB and 1TiB, got 0B\n" +
		"disk must be between 10GiB and 16TiB, got 0B"
	if got := err.Error(); got != want {
		t.Errorf("Validate(zero).Error() = %q, want %q", got, want)
	}
	if got := l10n.New().Error(err); got != want {
		t.Errorf("Localizer.Error(Validate(zero)) = %q, want %q", got, want)
	}
}

func TestSpecValidateOneProblem(t *testing.T) {
	t.Parallel()
	s := vm.DefaultSpec()
	s.Memory = 2 * vm.TiB
	err := s.Validate()
	if !errors.Is(err, vm.ErrInvalidSpec) {
		t.Fatalf("Validate = %v, want ErrInvalidSpec", err)
	}
	want := "memory must be between 512MiB and 1TiB, got 2TiB"
	if got := l10n.New().Error(err); got != want {
		t.Errorf("Localizer.Error(Validate) = %q, want %q", got, want)
	}
}

func TestSpecValidateUpdateShrinkText(t *testing.T) {
	t.Parallel()
	old := vm.Spec{CPUs: 2, Memory: 4 * vm.GiB, Disk: 64 * vm.GiB}
	next := old
	next.Disk = 32 * vm.GiB
	err := old.ValidateUpdate(next)
	if !errors.Is(err, vm.ErrDiskShrink) {
		t.Fatalf("ValidateUpdate = %v, want ErrDiskShrink", err)
	}
	want := "disk size cannot be reduced: from 64GiB to 32GiB"
	if got := err.Error(); got != want {
		t.Errorf("ValidateUpdate.Error() = %q, want %q", got, want)
	}
	if got := l10n.New().Error(err); got != want {
		t.Errorf("Localizer.Error(ValidateUpdate) = %q, want %q", got, want)
	}
}

func TestSpecSentinelTexts(t *testing.T) {
	t.Parallel()
	for err, want := range map[error]string{
		vm.ErrInvalidSpec: "invalid virtual machine specification",
		vm.ErrDiskShrink:  "disk size cannot be reduced",
	} {
		if got := l10n.New().Error(err); got != want {
			t.Errorf("Localizer.Error = %q, want %q", got, want)
		}
	}
}
