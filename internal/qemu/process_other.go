//go:build !windows

package qemu

import "syscall"

// Executable names in the QEMU directory.
const (
	systemExe = "qemu-system-x86_64"
	imgExe    = "qemu-img"
)

// sysProcAttr returns the attributes of QEMU processes. Only Windows is
// supported for now; other systems use the defaults.
func sysProcAttr() *syscall.SysProcAttr {
	return nil
}
