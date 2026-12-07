//go:build !windows

package tray

import "errors"

type Config struct {
	Tooltip     string
	URL         string
	DataDir     string
	OnKeepAlive func() string
	OnRunDaily  func() string
	OnQuit      func()
}

func IsAutoStartEnabled() bool { return false }
func SetAutoStart(bool) error  { return errors.New("仅支持 Windows") }
func OpenURL(string)           {}
func OpenDir(string)           {}
func AttachParentConsole()     {}
func PreventSystemSleep()      {}
func ClearSystemSleep()        {}
func Run(Config) error         { return errors.New("仅支持 Windows 托盘") }
