package main

import (
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type processMeter struct {
	created, exited, kernel, user windows.Filetime
}

func (m *processMeter) cpuTime() time.Duration {
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &m.created, &m.exited, &m.kernel, &m.user); err != nil {
		return -1
	}
	ticks := func(t windows.Filetime) uint64 { return uint64(t.HighDateTime)<<32 | uint64(t.LowDateTime) }
	return time.Duration(ticks(m.kernel)+ticks(m.user)) * 100 * time.Nanosecond
}

var getProcessMemoryInfo = windows.NewLazySystemDLL("kernel32.dll").NewProc("K32GetProcessMemoryInfo")

func residentBytes() uint64 {
	// PROCESS_MEMORY_COUNTERS has two DWORDs followed by eight SIZE_T values.
	var counters struct {
		cb, pageFaultCount         uint32
		peakWorkingSet, workingSet uintptr
		other                      [6]uintptr
	}
	counters.cb = uint32(unsafe.Sizeof(counters))
	if getProcessMemoryInfo.Find() != nil {
		return 0
	}
	ok, _, _ := getProcessMemoryInfo.Call(uintptr(windows.CurrentProcess()), uintptr(unsafe.Pointer(&counters)), uintptr(counters.cb))
	if ok == 0 {
		return 0
	}
	return uint64(counters.workingSet)
}
