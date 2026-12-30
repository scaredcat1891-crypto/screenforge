package clock

import (
	"errors"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A static frame comparison can finish within one system clock tick. Use
// QueryPerformanceCounter for the elapsed time as well as each sample.
type Clock struct {
	counter   uintptr
	nsPerTick float64
}

func New() (Clock, error) {
	kernel := windows.NewLazySystemDLL("kernel32.dll")
	qpc := kernel.NewProc("QueryPerformanceCounter")
	qpf := kernel.NewProc("QueryPerformanceFrequency")
	if err := qpc.Find(); err != nil {
		return Clock{}, err
	}
	if err := qpf.Find(); err != nil {
		return Clock{}, err
	}
	var hz int64
	if ok, _, _ := syscall.SyscallN(qpf.Addr(), uintptr(unsafe.Pointer(&hz))); ok == 0 || hz <= 0 {
		return Clock{}, errors.New("invalid performance counter frequency")
	}
	return Clock{counter: qpc.Addr(), nsPerTick: float64(time.Second) / float64(hz)}, nil
}

func (c Clock) Now() int64 {
	if c.counter == 0 {
		return time.Now().UnixNano()
	}
	var ticks int64
	if ok, _, _ := syscall.SyscallN(c.counter, uintptr(unsafe.Pointer(&ticks))); ok == 0 {
		return -1
	}
	return ticks
}

func (c Clock) Since(start int64) time.Duration {
	end := c.Now()
	if c.counter == 0 {
		return time.Duration(end - start)
	}
	if start < 0 || end < start {
		return -1
	}
	// Subtract before conversion to retain precision on long-running hosts.
	return time.Duration(float64(end-start)*c.nsPerTick + 0.5)
}
