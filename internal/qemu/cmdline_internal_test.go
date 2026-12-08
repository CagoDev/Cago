package qemu

import (
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/CagoDev/cago/internal/vm"
)

// sampleLaunch returns a valid launch configuration with Windows paths as
// the agent passes them.
func sampleLaunch() launch {
	mac, _ := net.ParseMAC("5a:94:ef:e4:0c:ee")
	return launch{
		dir:       `C:\cago\runtime\qemu\11.1.93`,
		spec:      vm.Spec{CPUs: 2, Memory: 4 * vm.GiB, Disk: 20 * vm.GiB},
		disk:      `C:\cago\data\work\disk.qcow2`,
		seed:      `C:\cago\data\work\cidata.iso`,
		serialLog: `C:\cago\data\work\logs\serial.log`,
		mac:       mac,
		netPort:   50001,
	}
}

func TestCommandLine(t *testing.T) {
	t.Parallel()

	// Expected argv written from the option syntax in qemu-options.hx and
	// the requirements in architecture.md §4.2 and §4.3.
	want := []string{
		"-nodefaults",
		"-no-user-config",
		"-machine", "q35",
		"-accel", "whpx",
		"-accel", "tcg",
		"-cpu", "max",
		"-smp", "2",
		"-m", "4096M",
		"-display", "none",
		"-L", `C:\cago\runtime\qemu\11.1.93\share`,
		"-chardev", `file,id=serial0,path=C:\cago\data\work\logs\serial.log`,
		"-serial", "chardev:serial0",
		"-blockdev", `driver=qcow2,node-name=disk0,file.driver=file,file.filename=C:\cago\data\work\disk.qcow2`,
		"-device", "virtio-blk-pci,drive=disk0,bootindex=0",
		"-blockdev", `driver=raw,node-name=seed0,read-only=on,file.driver=file,file.filename=C:\cago\data\work\cidata.iso`,
		"-device", "virtio-blk-pci,drive=seed0",
		"-netdev", "stream,id=net0,server=off,addr.type=inet,addr.host=127.0.0.1,addr.port=50001",
		"-device", "virtio-net-pci,netdev=net0,mac=5a:94:ef:e4:0c:ee",
		// QMP runs over QEMU's standard input and output, so there is no
		// endpoint another process could connect to.
		"-chardev", "stdio,id=qmp0,signal=off",
		"-mon", "chardev=qmp0,mode=control",
	}
	got, err := commandLine(sampleLaunch())
	if err != nil {
		t.Fatalf("commandLine: %v", err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("commandLine =\n%q\nwant\n%q", got, want)
	}
}

// optionAfter returns the argument that follows the first occurrence of the
// option name whose value starts with prefix.
func optionAfter(t *testing.T, args []string, name, prefix string) string {
	t.Helper()
	for i := 0; i+1 < len(args); i++ {
		if args[i] == name && len(args[i+1]) >= len(prefix) && args[i+1][:len(prefix)] == prefix {
			return args[i+1]
		}
	}
	t.Fatalf("no %s %s... in %q", name, prefix, args)
	return ""
}

func TestCommandLineTakesCPUsAndMemoryFromSpec(t *testing.T) {
	t.Parallel()

	l := sampleLaunch()
	l.spec = vm.Spec{CPUs: 1, Memory: 1536 * vm.MiB, Disk: 10 * vm.GiB}
	args, err := commandLine(l)
	if err != nil {
		t.Fatalf("commandLine: %v", err)
	}
	if got := optionAfter(t, args, "-smp", ""); got != "1" {
		t.Errorf("-smp %s, want 1", got)
	}
	if got := optionAfter(t, args, "-m", ""); got != "1536M" {
		t.Errorf("-m %s, want 1536M", got)
	}
}

func TestCommandLineFirmwarePathIsNotAnOptionList(t *testing.T) {
	t.Parallel()

	// -L takes a plain path, so commas are not doubled.
	l := sampleLaunch()
	l.dir = `C:\Users\A, B\qemu`
	args, err := commandLine(l)
	if err != nil {
		t.Fatalf("commandLine: %v", err)
	}
	if got, want := optionAfter(t, args, "-L", ""), `C:\Users\A, B\qemu\share`; got != want {
		t.Errorf("-L %q, want %q", got, want)
	}
}

func TestCommandLineNeverMakesQEMUListen(t *testing.T) {
	t.Parallel()

	// Any process on the host could control or join the virtual machine
	// through a port QEMU listens on (architecture.md §7). QEMU connects to
	// the agent instead.
	args, err := commandLine(sampleLaunch())
	if err != nil {
		t.Fatalf("commandLine: %v", err)
	}
	for i, a := range args {
		for _, opt := range []string{"-qmp", "-monitor", "-vnc", "-spice", "-gdb", "-s", "-incoming"} {
			if a == opt {
				t.Errorf("argument %d is %s", i, a)
			}
		}
		if i > 0 && (args[i-1] == "-chardev" || args[i-1] == "-netdev") &&
			(strings.HasPrefix(a, "socket,") || strings.HasPrefix(a, "stream,")) &&
			!strings.Contains(a, ",server=off") {
			t.Errorf("%s %s does not set server=off", args[i-1], a)
		}
		// QMP uses standard input and output; QEMU has no socket chardev.
		if i > 0 && args[i-1] == "-chardev" && strings.HasPrefix(a, "socket,") {
			t.Errorf("-chardev %s: QMP must not use a socket", a)
		}
		if strings.Contains(a, "server=on") {
			t.Errorf("argument %d %q sets server=on", i, a)
		}
	}
}

func TestCommandLineRejectsInvalidLaunch(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		modify func(*launch)
	}{
		{"memory not whole MiB", func(l *launch) { l.spec.Memory = 4*vm.GiB + 512*vm.KiB }},
		{"zero memory", func(l *launch) { l.spec.Memory = 0 }},
		{"zero CPUs", func(l *launch) { l.spec.CPUs = 0 }},
		{"no QEMU directory", func(l *launch) { l.dir = "" }},
		{"no disk", func(l *launch) { l.disk = "" }},
		{"no seed", func(l *launch) { l.seed = "" }},
		{"no serial log", func(l *launch) { l.serialLog = "" }},
		{"no network port", func(l *launch) { l.netPort = 0 }},
		{"no MAC", func(l *launch) { l.mac = nil }},
		{"EUI-64 MAC", func(l *launch) { l.mac = net.HardwareAddr{1, 2, 3, 4, 5, 6, 7, 8} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			l := sampleLaunch()
			tt.modify(&l)
			if args, err := commandLine(l); err == nil {
				t.Errorf("commandLine = %q, want an error", args)
			}
		})
	}
}

func TestCommandLineEscapesCommasInPaths(t *testing.T) {
	t.Parallel()

	// QEMU option values end at a comma; a literal comma is written as two.
	// Spaces need no escaping: each argument is passed to the process as a
	// separate argv element.
	l := sampleLaunch()
	l.disk = `C:\Users\A, B\my disk,1.qcow2`
	l.seed = `C:\Users\A, B\seed,,x.iso`
	l.serialLog = `C:\Users\A, B\logs\serial,log.txt`
	args, err := commandLine(l)
	if err != nil {
		t.Fatalf("commandLine: %v", err)
	}
	tests := []struct{ name, prefix, want string }{
		{"-blockdev", "driver=qcow2,", `driver=qcow2,node-name=disk0,file.driver=file,file.filename=C:\Users\A,, B\my disk,,1.qcow2`},
		{"-blockdev", "driver=raw,", `driver=raw,node-name=seed0,read-only=on,file.driver=file,file.filename=C:\Users\A,, B\seed,,,,x.iso`},
		{"-chardev", "file,", `file,id=serial0,path=C:\Users\A,, B\logs\serial,,log.txt`},
	}
	for _, tt := range tests {
		if got := optionAfter(t, args, tt.name, tt.prefix); got != tt.want {
			t.Errorf("%s = %q, want %q", tt.name, got, tt.want)
		}
	}
}
