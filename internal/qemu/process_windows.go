package qemu

import (
	"syscall"

	"golang.org/x/sys/windows"
)

// Executable names in the QEMU directory.
const (
	systemExe = "qemu-system-x86_64.exe"
	imgExe    = "qemu-img.exe"
)

// sysProcAttr returns the attributes of QEMU processes: they get no console
// window. They stay in the agent's Job Object, so they end with the agent.
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
}
