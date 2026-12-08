package vm

import (
	"errors"
	"fmt"
)

// ErrInvalidSpec is returned (wrapped) when a Spec is outside the supported
// limits.
var ErrInvalidSpec = errors.New("invalid virtual machine specification")

// ErrDiskShrink is returned (wrapped) by Spec.ValidateUpdate when the new disk
// size is smaller than the current one. Disks can only grow.
var ErrDiskShrink = errors.New("disk size cannot be reduced")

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
// The returned error wraps ErrInvalidSpec once for every field that is out of
// range.
func (s Spec) Validate() error {
	var errs []error
	if s.CPUs < MinCPUs || s.CPUs > MaxCPUs {
		errs = append(errs, fmt.Errorf("%w: CPUs must be between %d and %d, got %d", ErrInvalidSpec, MinCPUs, MaxCPUs, s.CPUs))
	}
	if s.Memory < MinMemory || s.Memory > MaxMemory {
		errs = append(errs, fmt.Errorf("%w: memory must be between %v and %v, got %v", ErrInvalidSpec, MinMemory, MaxMemory, s.Memory))
	}
	if s.Disk < MinDisk || s.Disk > MaxDisk {
		errs = append(errs, fmt.Errorf("%w: disk must be between %v and %v, got %v", ErrInvalidSpec, MinDisk, MaxDisk, s.Disk))
	}
	return errors.Join(errs...)
}

// ValidateUpdate reports whether s may be changed to next: next must be valid
// (see Validate) and its disk must not be smaller than the disk of s. CPUs and
// memory may be changed in either direction.
func (s Spec) ValidateUpdate(next Spec) error {
	if err := next.Validate(); err != nil {
		return err
	}
	if next.Disk < s.Disk {
		return fmt.Errorf("%w: from %v to %v", ErrDiskShrink, s.Disk, next.Disk)
	}
	return nil
}
