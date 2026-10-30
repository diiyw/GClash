//go:build windows

package core

import (
	"syscall"
	"unsafe"
)

// getProcessMemoryInfo binds K32GetProcessMemoryInfo, which lives in
// kernel32 on Windows 7 and later.
var getProcessMemoryInfo = func() func(syscall.Handle, *processMemoryCounters) error {
	procedure := syscall.NewLazyDLL("kernel32.dll").NewProc("K32GetProcessMemoryInfo")
	return func(handle syscall.Handle, counters *processMemoryCounters) error {
		counters.CB = uint32(unsafe.Sizeof(*counters))
		result, _, callErr := procedure.Call(uintptr(handle), uintptr(unsafe.Pointer(counters)), unsafe.Sizeof(*counters))
		if result == 0 {
			return callErr
		}
		return nil
	}
}()

// processResidentMemory reports the working set of a process in bytes, which
// is the closest Windows equivalent of the unix resident set size.
func processResidentMemory(pid int) (uint64, error) {
	const (
		processQueryLimitedInformation = 0x1000
		processVMRead                  = 0x0010
	)
	handle, err := syscall.OpenProcess(processQueryLimitedInformation|processVMRead, false, uint32(pid))
	if err != nil {
		return 0, err
	}
	defer syscall.CloseHandle(handle)
	var counters processMemoryCounters
	if err := getProcessMemoryInfo(handle, &counters); err != nil {
		return 0, err
	}
	return uint64(counters.WorkingSetSize), nil
}

// processMemoryCounters mirrors PROCESS_MEMORY_COUNTERS.
type processMemoryCounters struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}
