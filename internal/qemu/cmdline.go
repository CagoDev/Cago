package qemu

import (
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/CagoDev/cago/internal/vm"
)

// launch is everything the QEMU command line is built from.
type launch struct {
	dir       string  // QEMU installation directory
	spec      vm.Spec // CPUs and memory
	disk      string  // system disk, qcow2
	seed      string  // cloud-init NoCloud seed image, ISO 9660
	serialLog string  // file that receives the serial console
	mac       net.HardwareAddr
	netPort   uint16 // loopback port of the network connection point
}

// commandLine returns the arguments of qemu-system-x86_64 for l, without
// the program name.
func commandLine(l launch) ([]string, error) {
	if err := l.validate(); err != nil {
		return nil, fmt.Errorf("qemu: command line: %w", err)
	}
	return []string{
		"-nodefaults",
		"-no-user-config",
		"-machine", "q35",
		// QEMU tries the accelerators in order and uses the first one that
		// initializes. Only a failed initialization falls back to TCG: if
		// WHPX initializes but fails later, while the guest runs, QEMU stops
		// with an error instead.
		"-accel", "whpx",
		"-accel", "tcg",
		"-cpu", "max",
		"-smp", strconv.Itoa(l.spec.CPUs),
		"-m", strconv.FormatUint(uint64(l.spec.Memory/vm.MiB), 10) + "M",
		"-display", "none",
		"-L", filepath.Join(l.dir, "share"),
		"-chardev", "file,id=serial0,path=" + optionValue(l.serialLog),
		"-serial", "chardev:serial0",
		"-blockdev", "driver=qcow2,node-name=disk0,file.driver=file,file.filename=" + optionValue(l.disk),
		"-device", "virtio-blk-pci,drive=disk0,bootindex=0",
		"-blockdev", "driver=raw,node-name=seed0,read-only=on,file.driver=file,file.filename=" + optionValue(l.seed),
		"-device", "virtio-blk-pci,drive=seed0",
		"-netdev", "stream,id=net0,server=off,addr.type=inet,addr.host=127.0.0.1,addr.port=" + strconv.Itoa(int(l.netPort)),
		"-device", "virtio-net-pci,netdev=net0,mac=" + l.mac.String(),
		// QMP over standard input and output: unlike a socket, no other
		// process can reach it. signal=off only affects a console, where it
		// keeps Ctrl-C from stopping QEMU; on the agent's pipe it changes
		// nothing and is set for the case that QEMU is run by hand.
		"-chardev", "stdio,id=qmp0,signal=off",
		"-mon", "chardev=qmp0,mode=control",
	}, nil
}

// validate reports the first field of l that cannot be put on the command
// line.
func (l launch) validate() error {
	switch {
	case l.spec.CPUs < 1:
		return fmt.Errorf("invalid number of CPUs %d", l.spec.CPUs)
	case l.spec.Memory == 0 || l.spec.Memory%vm.MiB != 0:
		return fmt.Errorf("memory %v is not a positive whole number of MiB", l.spec.Memory)
	case l.dir == "":
		return errors.New("no QEMU directory")
	case l.disk == "":
		return errors.New("no disk")
	case l.seed == "":
		return errors.New("no seed image")
	case l.serialLog == "":
		return errors.New("no serial log")
	case l.netPort == 0:
		return errors.New("no network port")
	case len(l.mac) != 6:
		return fmt.Errorf("invalid MAC address %q", l.mac)
	}
	return nil
}

// optionValue escapes s for use as a value in a QEMU option list such as
// "key=value,key=value": a comma ends a value, so a literal comma is
// written as two.
func optionValue(s string) string {
	return strings.ReplaceAll(s, ",", ",,")
}
