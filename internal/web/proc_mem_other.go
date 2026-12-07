//go:build !windows && !linux

package web

import "runtime"

// processMemoryMB falls back to Go runtime committed memory (Sys - HeapReleased).
func processMemoryMB() int {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	bytes := ms.Sys
	if ms.HeapReleased < bytes {
		bytes -= ms.HeapReleased
	}
	mb := int(float64(bytes)/(1024*1024) + 0.5)
	if mb < 1 {
		mb = 1
	}
	return mb
}
