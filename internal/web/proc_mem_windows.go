//go:build windows

package web

import (
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

const (
	processInfoVmCounters = 3
	wsBlockSharedBit      = uintptr(1 << 8) // PSAPI_WORKING_SET_BLOCK.Shared
)

// vmCountersEx2 matches Windows NT VM_COUNTERS_EX2 (supported since Windows 8.1 / Server 2012 R2 / all Win10 & Win11).
type vmCountersEx2 struct {
	peakVirtualSize            uintptr
	virtualSize                uintptr
	pageFaultCount             uint32
	peakWorkingSetSize         uintptr
	workingSetSize             uintptr
	quotaPeakPagedPoolUsage    uintptr
	quotaPagedPoolUsage        uintptr
	quotaPeakNonPagedPoolUsage uintptr
	quotaNonPagedPoolUsage     uintptr
	pagefileUsage              uintptr
	peakPagefileUsage          uintptr
	privateUsage               uintptr
	privateWorkingSetSize      uintptr
	sharedCommitUsage          uintptr
}

type processMemoryCountersEx struct {
	cb                         uint32
	pageFaultCount             uint32
	peakWorkingSetSize         uintptr
	workingSetSize             uintptr
	quotaPeakPagedPoolUsage    uintptr
	quotaPagedPoolUsage        uintptr
	quotaPeakNonPagedPoolUsage uintptr
	quotaNonPagedPoolUsage     uintptr
	pagefileUsage              uintptr
	peakPagefileUsage          uintptr
	privateUsage               uintptr
}

type processMemoryCountersEx2 struct {
	cb                         uint32
	pageFaultCount             uint32
	peakWorkingSetSize         uintptr
	workingSetSize             uintptr
	quotaPeakPagedPoolUsage    uintptr
	quotaPagedPoolUsage        uintptr
	quotaPeakNonPagedPoolUsage uintptr
	quotaNonPagedPoolUsage     uintptr
	pagefileUsage              uintptr
	peakPagefileUsage          uintptr
	privateUsage               uintptr
	privateWorkingSetSize      uintptr
	sharedCommitUsage          uint64
}

var (
	modNtdllMem              = syscall.NewLazyDLL("ntdll.dll")
	procNtQueryInfoProcess   = modNtdllMem.NewProc("NtQueryInformationProcess")
	modPsapiMem              = syscall.NewLazyDLL("psapi.dll")
	procGetProcessMemInfo    = modPsapiMem.NewProc("GetProcessMemoryInfo")
	procQueryWorkingSet      = modPsapiMem.NewProc("QueryWorkingSet")
)

func bytesToRoundedMB(b uint64) int {
	mb := int(float64(b)/(1024*1024) + 0.5)
	if mb < 1 {
		return 1
	}
	return mb
}

// queryPrivateWorkingSetNT reads VM_COUNTERS_EX2.PrivateWorkingSetSize via ntdll.
// Works on Windows 8.1 / Server 2012 R2 / all Windows 10 / Server 2016-2022 / Windows 11.
func queryPrivateWorkingSetNT(h syscall.Handle) (uint64, bool) {
	var vm vmCountersEx2
	var retLen uint32
	st, _, _ := procNtQueryInfoProcess.Call(
		uintptr(h),
		uintptr(processInfoVmCounters),
		uintptr(unsafe.Pointer(&vm)),
		unsafe.Sizeof(vm),
		uintptr(unsafe.Pointer(&retLen)),
	)
	if st == 0 && vm.privateWorkingSetSize > 0 {
		return uint64(vm.privateWorkingSetSize), true
	}
	return 0, false
}

// queryPrivateWorkingSetEX2 reads PROCESS_MEMORY_COUNTERS_EX2.PrivateWorkingSetSize (Win10 22H2+ / Win11).
func queryPrivateWorkingSetEX2(h syscall.Handle) (uint64, bool) {
	var pmc2 processMemoryCountersEx2
	pmc2.cb = uint32(unsafe.Sizeof(pmc2))
	if r, _, _ := procGetProcessMemInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&pmc2)), uintptr(pmc2.cb)); r != 0 {
		if pmc2.privateWorkingSetSize > 0 {
			return uint64(pmc2.privateWorkingSetSize), true
		}
	}
	return 0, false
}

// queryPrivateWorkingSetScan counts non-shared resident pages via QueryWorkingSet.
// Universal fallback that matches Task Manager's Private Working Set on all Windows versions.
func queryPrivateWorkingSetScan(h syscall.Handle) (uint64, bool) {
	pageSize := uint64(os.Getpagesize())
	if pageSize == 0 {
		pageSize = 4096
	}
	entries := 16384
	for attempt := 0; attempt < 3; attempt++ {
		buf := make([]uintptr, entries+1)
		bufBytes := uintptr(len(buf)) * unsafe.Sizeof(buf[0])
		r, _, _ := procQueryWorkingSet.Call(uintptr(h), uintptr(unsafe.Pointer(&buf[0])), bufBytes)
		if r != 0 {
			n := int(buf[0])
			if n > len(buf)-1 {
				n = len(buf) - 1
			}
			var priv uint64
			for i := 1; i <= n; i++ {
				if (buf[i] & wsBlockSharedBit) == 0 {
					priv++
				}
			}
			if priv > 0 {
				return priv * pageSize, true
			}
			return 0, false
		}
		need := int(buf[0])
		if need <= entries || need > 1<<20 {
			break
		}
		entries = need + 2048
	}
	return 0, false
}

// processMemoryMB returns the current process Private Working Set in MB,
// matching Windows Task Manager's Memory column across Win10 / Server / Win11.
func processMemoryMB() int {
	h, err := syscall.GetCurrentProcess()
	if err == nil {
		if b, ok := queryPrivateWorkingSetNT(h); ok {
			return bytesToRoundedMB(b)
		}
		if b, ok := queryPrivateWorkingSetEX2(h); ok {
			return bytesToRoundedMB(b)
		}
		if b, ok := queryPrivateWorkingSetScan(h); ok {
			return bytesToRoundedMB(b)
		}
		var pmc processMemoryCountersEx
		pmc.cb = uint32(unsafe.Sizeof(pmc))
		if r, _, _ := procGetProcessMemInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.cb)); r != 0 {
			if pmc.workingSetSize > 0 {
				return bytesToRoundedMB(uint64(pmc.workingSetSize))
			}
		}
	}

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	bytes := ms.Sys
	if ms.HeapReleased < bytes {
		bytes -= ms.HeapReleased
	}
	return bytesToRoundedMB(bytes)
}
