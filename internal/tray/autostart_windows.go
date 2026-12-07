//go:build windows

package tray

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows/registry"
)

const runRegKey = `Software\Microsoft\Windows\CurrentVersion\Run`
const runValueName = "CloudGrow"

// IsAutoStartEnabled checks whether HKCU Run contains CloudGrow.
func IsAutoStartEnabled() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runRegKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetStringValue(runValueName)
	return err == nil && v != ""
}

// SetAutoStart writes or removes the Windows startup registry entry cleanly.
func SetAutoStart(enable bool) error {
	if !enable {
		k, err := registry.OpenKey(registry.CURRENT_USER, runRegKey, registry.SET_VALUE)
		if err != nil {
			if err == registry.ErrNotExist {
				return nil
			}
			return err
		}
		defer k.Close()
		err = k.DeleteValue(runValueName)
		if err == registry.ErrNotExist {
			return nil
		}
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if abs, err := filepath.Abs(exe); err == nil {
		exe = abs
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runRegKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue(runValueName, `"`+exe+`" --no-open`)
}

// OpenURL opens a URL using the default Windows browser without flashing a console.
func OpenURL(url string) {
	u16Verb, _ := syscall.UTF16PtrFromString("open")
	u16File, _ := syscall.UTF16PtrFromString(url)
	_, _, _ = procShellExecuteW.Call(0, uintptr(unsafe.Pointer(u16Verb)), uintptr(unsafe.Pointer(u16File)), 0, 0, swShowNormal)
}

// OpenDir opens a directory in Windows Explorer.
func OpenDir(dir string) {
	cmd := exec.Command("explorer.exe", dir)
	_ = cmd.Start()
}

var (
	modKernel32               = syscall.NewLazyDLL("kernel32.dll")
	procAttachConsole         = modKernel32.NewProc("AttachConsole")
	procSetThreadExecState    = modKernel32.NewProc("SetThreadExecutionState")
)

const (
	esSystemRequired = 0x00000001
	esContinuous     = 0x80000000
)

// PreventSystemSleep asks Windows not to suspend background processes on idle.
func PreventSystemSleep() {
	_, _, _ = procSetThreadExecState.Call(esContinuous | esSystemRequired)
}

// ClearSystemSleep restores default Windows idle power policy on exit.
func ClearSystemSleep() {
	_, _, _ = procSetThreadExecState.Call(esContinuous)
}

// AttachParentConsole connects stdout/stderr to the caller's console if launched from cmd.exe
// when compiled with -H=windowsgui, and silently does nothing when launched via double-click.
func AttachParentConsole() {
	const attachParentProcess = ^uintptr(0) // (DWORD)-1
	ret, _, _ := procAttachConsole.Call(attachParentProcess)
	if ret == 0 {
		return
	}
	if conOut, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
		os.Stdout = conOut
		os.Stderr = conOut
	}
}
