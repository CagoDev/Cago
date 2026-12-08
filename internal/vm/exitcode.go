package vm

// ExitCagoError is the process exit code used when Cago itself fails, for
// example because the virtual machine does not exist, cannot be started or
// cannot be reached. The convention follows docker run.
const ExitCagoError = 125

// ExitCodeFromStatus converts the exit status of a command run in the virtual
// machine (from an SSH exit-status message, which carries a uint32) into the
// exit code of the cago process. Statuses 0-255 are returned unchanged. A
// Linux process cannot report a larger status, so such a value indicates a
// misbehaving peer and is reported as ExitCagoError.
func ExitCodeFromStatus(status uint32) int {
	if status > 255 {
		return ExitCagoError
	}
	return int(status)
}

// ExitCodeFromSignal converts the name of the signal that terminated a
// command in the virtual machine (from an SSH exit-signal message, written
// without the "SIG" prefix as in RFC 4254, for example "KILL") into the exit
// code of the cago process: 128 plus the Linux signal number.
//
// An unknown name, including one with a "SIG" prefix or in lowercase, yields
// 128: the command was still terminated by a signal, so the result stays
// outside the range used for normal exit statuses and for ExitCagoError.
func ExitCodeFromSignal(name string) int {
	return 128 + linuxSignalNumber(name)
}

// linuxSignalNumber returns the Linux (x86-64) number of the named signal, or
// 0 if the name is unknown.
func linuxSignalNumber(name string) int {
	switch name {
	case "HUP":
		return 1
	case "INT":
		return 2
	case "QUIT":
		return 3
	case "ILL":
		return 4
	case "TRAP":
		return 5
	case "ABRT":
		return 6
	case "BUS":
		return 7
	case "FPE":
		return 8
	case "KILL":
		return 9
	case "USR1":
		return 10
	case "SEGV":
		return 11
	case "USR2":
		return 12
	case "PIPE":
		return 13
	case "ALRM":
		return 14
	case "TERM":
		return 15
	case "STKFLT":
		return 16
	case "CHLD":
		return 17
	case "CONT":
		return 18
	case "STOP":
		return 19
	case "TSTP":
		return 20
	case "TTIN":
		return 21
	case "TTOU":
		return 22
	case "URG":
		return 23
	case "XCPU":
		return 24
	case "XFSZ":
		return 25
	case "VTALRM":
		return 26
	case "PROF":
		return 27
	case "WINCH":
		return 28
	case "IO":
		return 29
	case "PWR":
		return 30
	case "SYS":
		return 31
	}
	return 0
}
