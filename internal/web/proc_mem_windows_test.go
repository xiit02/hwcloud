//go:build windows

package web

import (
	"syscall"
	"testing"
)

func TestWindowsPrivateWorkingSetTiersAgree(t *testing.T) {
	h, err := syscall.GetCurrentProcess()
	if err != nil {
		t.Fatalf("GetCurrentProcess: %v", err)
	}
	ntB, okNT := queryPrivateWorkingSetNT(h)
	ex2B, okEX2 := queryPrivateWorkingSetEX2(h)
	scanB, okScan := queryPrivateWorkingSetScan(h)
	t.Logf("NT=(%v, %.2fMB) EX2=(%v, %.2fMB) Scan=(%v, %.2fMB) processMemoryMB=%dMB",
		okNT, float64(ntB)/1048576, okEX2, float64(ex2B)/1048576, okScan, float64(scanB)/1048576, processMemoryMB())

	if !okNT {
		t.Fatalf("expected NtQueryInformationProcess VM_COUNTERS_EX2 to succeed on Windows")
	}
	if !okScan {
		t.Fatalf("expected QueryWorkingSet scan fallback to succeed on Windows")
	}
	diffMB := float64(ntB)/1048576 - float64(scanB)/1048576
	if diffMB < 0 {
		diffMB = -diffMB
	}
	if diffMB > 3.0 {
		t.Fatalf("NT PrivateWorkingSet (%.2fMB) and QueryWorkingSet scan (%.2fMB) diverged too far", float64(ntB)/1048576, float64(scanB)/1048576)
	}
}
