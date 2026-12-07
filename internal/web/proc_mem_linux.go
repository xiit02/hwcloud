//go:build linux

package web

import (
	"os"
	"runtime"
	"strconv"
	"strings"
)

// processMemoryMB returns the current process resident memory (VmRSS) in MB.
func processMemoryMB() int {
	if data, err := os.ReadFile("/proc/self/status"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "VmRSS:") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					if kb, err := strconv.ParseUint(fields[1], 10, 64); err == nil && kb > 0 {
						mb := int(float64(kb)/1024.0 + 0.5)
						if mb < 1 {
							mb = 1
						}
						return mb
					}
				}
			}
		}
	}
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
