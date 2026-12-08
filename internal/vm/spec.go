package vm

import (
	"errors"
	"strconv"

	"github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/CagoDev/cago/internal/l10n"
)

// ErrInvalidSpec is matched (errors.Is) by the errors that report a Spec
// outside the supported limits. Their messages name only the problem, such
// as "CPUs must be between 1 and 128, got 0", not this error's text.
var ErrInvalidSpec = l10n.NewError(msgInvalidSpec, nil)

// ErrDiskShrink is matched (errors.Is) by the error of Spec.ValidateUpdate
// when the new disk size is smaller than the current one. Disks can only
// grow.
var ErrDiskShrink = l10n.NewError(msgDiskShrink, nil)

var (
	msgInvalidSpec = &i18n.Message{ID: "vm.invalidSpec", Other: "invalid virtual machine specification"}
	msgDiskShrink  = &i18n.Message{ID: "vm.diskShrink", Other: "disk size cannot be reduced"}
	msgCPUsRange   = &i18n.Message{
		ID:          "vm.cpusOutOfRange",
		Description: "Shown next to the CPUs field of a virtual machine. Min, Max and Got are numbers.",
		Other:       "CPUs must be between {{.Min}} and {{.Max}}, got {{.Got}}",
	}
	msgMemoryRange = &i18n.Message{
		ID:          "vm.memoryOutOfRange",
		Description: "Shown next to the memory field of a virtual machine. Min, Max and Got are sizes such as 512MiB.",
		Other:       "memory must be between {{.Min}} and {{.Max}}, got {{.Got}}",
	}
	msgDiskRange = &i18n.Message{
		ID:          "vm.diskOutOfRange",
		Description: "Shown next to the disk field of a virtual machine. Min, Max and Got are sizes such as 10GiB.",
		Other:       "disk must be between {{.Min}} and {{.Max}}, got {{.Got}}",
	}
	msgDiskShrinkFromTo = &i18n.Message{
		ID:          "vm.diskShrinkFromTo",
		Description: "Shown next to the disk field when a smaller disk size was entered. From and To are sizes such as 64GiB.",
		Other:       "disk size cannot be reduced: from {{.From}} to {{.To}}",
	}
)

// Limits enforced by Spec.Validate. The upper bounds are sanity limits that
// catch typing mistakes rather than hard limits of the virtualization backend.
const (
	MinCPUs   = 1
	MaxCPUs   = 128
	MinMemory = 512 * MiB
	MaxMemory = TiB
	MinDisk   = 10 * GiB
	MaxDisk   = 16 * TiB
)

// Spec describes the hardware of a virtual machine.
type Spec struct {
	// CPUs is the number of virtual CPUs.
	CPUs int `json:"cpus" yaml:"cpus"`
	// Memory is the amount of guest memory.
	Memory Size `json:"memory" yaml:"memory"`
	// Disk is the size of the system disk.
	Disk Size `json:"disk" yaml:"disk"`
}

// DefaultSpec returns the specification used for new virtual machines:
// 2 CPUs, 4 GiB of memory and a 20 GiB disk.
func DefaultSpec() Spec {
	return Spec{CPUs: 2, Memory: 4 * GiB, Disk: 20 * GiB}
}

// Validate reports whether s is within the supported limits
// (MinCPUs..MaxCPUs, MinMemory..MaxMemory, MinDisk..MaxDisk, all inclusive).
// The returned error joins one error for every field that is out of range,
// each matching ErrInvalidSpec and naming only its problem.
func (s Spec) Validate() error {
	var errs []error
	if s.CPUs < MinCPUs || s.CPUs > MaxCPUs {
		errs = append(errs, l10n.Mark(ErrInvalidSpec, msgCPUsRange, l10n.Data{
			"Min": strconv.Itoa(MinCPUs), "Max": strconv.Itoa(MaxCPUs), "Got": strconv.Itoa(s.CPUs),
		}))
	}
	if s.Memory < MinMemory || s.Memory > MaxMemory {
		errs = append(errs, l10n.Mark(ErrInvalidSpec, msgMemoryRange, sizeRange(MinMemory, MaxMemory, s.Memory)))
	}
	if s.Disk < MinDisk || s.Disk > MaxDisk {
		errs = append(errs, l10n.Mark(ErrInvalidSpec, msgDiskRange, sizeRange(MinDisk, MaxDisk, s.Disk)))
	}
	return errors.Join(errs...)
}

// sizeRange returns the template fields of a size outside min..max.
func sizeRange(min, max, got Size) l10n.Data {
	return l10n.Data{"Min": min.String(), "Max": max.String(), "Got": got.String()}
}

// ValidateUpdate reports whether s may be changed to next: next must be valid
// (see Validate) and its disk must not be smaller than the disk of s. CPUs and
// memory may be changed in either direction.
func (s Spec) ValidateUpdate(next Spec) error {
	if err := next.Validate(); err != nil {
		return err
	}
	if next.Disk < s.Disk {
		return l10n.Mark(ErrDiskShrink, msgDiskShrinkFromTo, l10n.Data{"From": s.Disk.String(), "To": next.Disk.String()})
	}
	return nil
}
