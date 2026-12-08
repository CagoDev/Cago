package platform

import (
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// performanceCounter holds the address of QueryPerformanceCounter and the
// counter frequency, both fixed at boot. It is looked up on first use.
var performanceCounter = sync.OnceValues(func() (counter uintptr, freq int64) {
	kernel32 := windows.NewLazySystemDLL("kernel32.dll")
	// QueryPerformanceFrequency cannot fail on Windows XP or later, and the
	// frequency is then positive.
	_, _, _ = kernel32.NewProc("QueryPerformanceFrequency").Call(uintptr(unsafe.Pointer(&freq)))
	return kernel32.NewProc("QueryPerformanceCounter").Addr(), freq
})

// MonotonicNanos returns a monotonic clock reading in nanoseconds. Only
// differences between readings are meaningful.
//
// On Windows it reads QueryPerformanceCounter, which typically has a
// resolution of 100 ns. Go's own monotonic clock there reads the interrupt
// time, which may only advance with the system timer, every 15.6 ms by
// default; that is too coarse for TCP round-trip times to a local virtual
// machine.
func MonotonicNanos() int64 {
	counter, freq := performanceCounter()
	var ticks int64
	// syscall.SyscallN, unlike LazyProc.Call, does not move ticks to the
	// heap. QueryPerformanceCounter cannot fail on Windows XP or later.
	_, _, _ = syscall.SyscallN(counter, uintptr(unsafe.Pointer(&ticks)))
	return ticksToNanos(ticks, freq)
}
