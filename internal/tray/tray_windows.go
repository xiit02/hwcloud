//go:build windows

package tray

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

const (
	wmUser          = 0x0400
	wmTrayCallback  = wmUser + 42
	wmQuitTray      = wmUser + 43
	wmCommand       = 0x0111
	wmDestroy       = 0x0002
	wmLButtonDblClk = 0x0203
	wmRButtonUp     = 0x0205

	nimAdd        = 0x00000000
	nimModify     = 0x00000001
	nimDelete     = 0x00000002
	nifMessage    = 0x00000001
	nifIcon       = 0x00000002
	nifTip        = 0x00000004
	nifInfo       = 0x00000010
	niifInfo      = 0x00000001

	mfString    = 0x00000000
	mfGrayed    = 0x00000001
	mfDisabled  = 0x00000002
	mfChecked   = 0x00000008
	mfSeparator = 0x00000800
	tpmRightBtn = 0x0002
	tpmBottomAl = 0x0020

	imageIcon      = 1
	lrLoadFromFile = 0x00000010
	lrDefaultSize  = 0x00000040
	swShowNormal   = 1

	dpiAwarenessContextPerMonitorAwareV2 = ^uintptr(3)

	cmdTitle     = 1000
	cmdOpenUI    = 1001
	cmdKeepAlive = 1002
	cmdRunDaily  = 1003
	cmdAutoStart = 1004
	cmdOpenDir   = 1005
	cmdQuit      = 1006
)

var (
	modUser32                 = syscall.NewLazyDLL("user32.dll")
	modShell32                = syscall.NewLazyDLL("shell32.dll")
	procGetModuleHandleW      = modKernel32.NewProc("GetModuleHandleW")
	procRegisterClassExW      = modUser32.NewProc("RegisterClassExW")
	procCreateWindowExW       = modUser32.NewProc("CreateWindowExW")
	procDefWindowProcW        = modUser32.NewProc("DefWindowProcW")
	procDestroyWindow         = modUser32.NewProc("DestroyWindow")
	procPostQuitMessage       = modUser32.NewProc("PostQuitMessage")
	procPostMessageW          = modUser32.NewProc("PostMessageW")
	procGetMessageW           = modUser32.NewProc("GetMessageW")
	procTranslateMessage      = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW      = modUser32.NewProc("DispatchMessageW")
	procCreatePopupMenu       = modUser32.NewProc("CreatePopupMenu")
	procDestroyMenu           = modUser32.NewProc("DestroyMenu")
	procAppendMenuW           = modUser32.NewProc("AppendMenuW")
	procTrackPopupMenu        = modUser32.NewProc("TrackPopupMenu")
	procSetForegroundWindow   = modUser32.NewProc("SetForegroundWindow")
	procSetThreadDpiContext   = modUser32.NewProc("SetThreadDpiAwarenessContext")
	procGetCursorPos          = modUser32.NewProc("GetCursorPos")
	procLoadImageW            = modUser32.NewProc("LoadImageW")
	procDestroyIcon           = modUser32.NewProc("DestroyIcon")
	procRegisterWindowMsgW    = modUser32.NewProc("RegisterWindowMessageW")
	procShellNotifyIconW      = modShell32.NewProc("Shell_NotifyIconW")
	procShellExecuteW         = modShell32.NewProc("ShellExecuteW")
)

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type point struct {
	x, y int32
}

type msg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
}

type notifyIconDataW struct {
	cbSize           uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            uintptr
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
}

// Config configures the desktop tray callbacks.
type Config struct {
	Tooltip     string
	URL         string
	DataDir     string
	OnKeepAlive func() string
	OnRunDaily  func() string
	OnQuit      func()
}

// Controller manages the active Windows tray icon lifecycle.
type Controller struct {
	cfg               Config
	hwnd              uintptr
	hIcon             uintptr
	wmTaskbarCreated  uint32
	mu                sync.Mutex
	closed            bool
	ready             chan struct{}
}

// Run starts the blocking Windows tray message loop on an OS-locked thread.
func Run(cfg Config) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if err := procSetThreadDpiContext.Find(); err == nil {
		previous, _, _ := procSetThreadDpiContext.Call(dpiAwarenessContextPerMonitorAwareV2)
		if previous != 0 {
			defer procSetThreadDpiContext.Call(previous)
		}
	}

	c := &Controller{
		cfg:   cfg,
		ready: make(chan struct{}),
	}
	return c.loop()
}

func writeUTF16Slice(dst []uint16, s string) {
	u, _ := syscall.UTF16FromString(s)
	n := len(u)
	if n > len(dst) {
		n = len(dst)
	}
	copy(dst, u[:n])
	if len(dst) > 0 {
		dst[len(dst)-1] = 0
	}
}

func (c *Controller) loadIcon() uintptr {
	tmp := filepath.Join(os.TempDir(), "cloudgrow_tray_icon.ico")
	_ = os.WriteFile(tmp, BuildIconICO(), 0o644)
	p, _ := syscall.UTF16PtrFromString(tmp)
	h, _, _ := procLoadImageW.Call(0, uintptr(unsafe.Pointer(p)), imageIcon, 0, 0, lrLoadFromFile|lrDefaultSize)
	return h
}

func (c *Controller) addOrRestoreIcon() {
	var nid notifyIconDataW
	nid.cbSize = uint32(unsafe.Sizeof(nid))
	nid.hWnd = c.hwnd
	nid.uID = 1
	nid.uFlags = nifMessage | nifIcon | nifTip
	nid.uCallbackMessage = wmTrayCallback
	nid.hIcon = c.hIcon
	tip := c.cfg.Tooltip
	if tip == "" {
		tip = "CloudGrow 助手 · 运行中"
	}
	writeUTF16Slice(nid.szTip[:], tip)
	_, _, _ = procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
}

// ShowBalloon sends a subtle Windows tray notification balloon.
func (c *Controller) ShowBalloon(title, body string) {
	c.mu.Lock()
	hwnd := c.hwnd
	closed := c.closed
	c.mu.Unlock()
	if closed || hwnd == 0 {
		return
	}
	var nid notifyIconDataW
	nid.cbSize = uint32(unsafe.Sizeof(nid))
	nid.hWnd = hwnd
	nid.uID = 1
	nid.uFlags = nifInfo
	nid.dwInfoFlags = niifInfo
	writeUTF16Slice(nid.szInfoTitle[:], title)
	writeUTF16Slice(nid.szInfo[:], body)
	_, _, _ = procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

// Quit closes the tray window and deletes the icon cleanly.
func (c *Controller) Quit() {
	c.mu.Lock()
	hwnd := c.hwnd
	c.closed = true
	c.mu.Unlock()
	if hwnd != 0 {
		_, _, _ = procPostMessageW.Call(hwnd, wmQuitTray, 0, 0)
	}
}

func (c *Controller) loop() error {
	hInst, _, _ := procGetModuleHandleW.Call(0)
	c.hIcon = c.loadIcon()

	tbMsg, _ := syscall.UTF16PtrFromString("TaskbarCreated")
	r, _, _ := procRegisterWindowMsgW.Call(uintptr(unsafe.Pointer(tbMsg)))
	c.wmTaskbarCreated = uint32(r)

	className, _ := syscall.UTF16PtrFromString("CloudGrowTrayClass")
	wndProc := syscall.NewCallback(func(hwnd uintptr, uMsg uint32, wParam, lParam uintptr) uintptr {
		if c.wmTaskbarCreated != 0 && uMsg == c.wmTaskbarCreated {
			c.addOrRestoreIcon()
			return 0
		}
		switch uMsg {
		case wmTrayCallback:
			switch uint32(lParam) {
			case wmLButtonDblClk:
				OpenURL(c.cfg.URL)
			case wmRButtonUp:
				c.showContextMenu(hwnd)
			}
			return 0
		case wmCommand:
			c.handleCommand(uint32(wParam & 0xFFFF))
			return 0
		case wmQuitTray:
			_, _, _ = procDestroyWindow.Call(hwnd)
			return 0
		case wmDestroy:
			var nid notifyIconDataW
			nid.cbSize = uint32(unsafe.Sizeof(nid))
			nid.hWnd = hwnd
			nid.uID = 1
			_, _, _ = procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
			if c.hIcon != 0 {
				_, _, _ = procDestroyIcon.Call(c.hIcon)
			}
			_, _, _ = procPostQuitMessage.Call(0)
			return 0
		}
		res, _, _ := procDefWindowProcW.Call(hwnd, uintptr(uMsg), wParam, lParam)
		return res
	})

	wc := wndClassExW{
		cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		lpfnWndProc:   wndProc,
		hInstance:     hInst,
		lpszClassName: className,
	}
	_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	winTitle, _ := syscall.UTF16PtrFromString("CloudGrowTray")
	hwnd, _, err := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(winTitle)),
		0, 0, 0, 0, 0,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return err
	}
	c.mu.Lock()
	c.hwnd = hwnd
	c.mu.Unlock()

	c.addOrRestoreIcon()
	c.ShowBalloon("CloudGrow 助手已启动", "已常驻系统托盘，右键图标可打开控制台或触发保活。")
	close(c.ready)

	var m msg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	return nil
}

func appendMenu(menu uintptr, flags uint32, id uintptr, text string) {
	var ptr uintptr
	if text != "" {
		u, _ := syscall.UTF16PtrFromString(text)
		ptr = uintptr(unsafe.Pointer(u))
	}
	_, _, _ = procAppendMenuW.Call(menu, uintptr(flags), id, ptr)
}

func (c *Controller) showContextMenu(hwnd uintptr) {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)

	appendMenu(menu, mfString|mfDisabled|mfGrayed, cmdTitle, "CloudGrow 助手 · 运行中")
	appendMenu(menu, mfSeparator, 0, "")
	appendMenu(menu, mfString, cmdOpenUI, "打开 Web 控制台")
	appendMenu(menu, mfString, cmdKeepAlive, "立即执行 SSO + 成长中心保活")
	appendMenu(menu, mfString, cmdRunDaily, "一键执行今日日常")
	appendMenu(menu, mfSeparator, 0, "")
	autoFlags := uint32(mfString)
	if IsAutoStartEnabled() {
		autoFlags |= mfChecked
	}
	appendMenu(menu, autoFlags, cmdAutoStart, "开机自动启动")
	appendMenu(menu, mfString, cmdOpenDir, "打开数据与日志目录")
	appendMenu(menu, mfSeparator, 0, "")
	appendMenu(menu, mfString, cmdQuit, "退出程序")

	var pt point
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	_, _, _ = procSetForegroundWindow.Call(hwnd)
	_, _, _ = procTrackPopupMenu.Call(menu, tpmBottomAl|tpmRightBtn, uintptr(pt.x), uintptr(pt.y), 0, hwnd, 0)
	// Required by Windows Shell after TrackPopupMenu
	_, _, _ = procPostMessageW.Call(hwnd, 0, 0, 0)
}

func (c *Controller) handleCommand(id uint32) {
	switch id {
	case cmdOpenUI:
		OpenURL(c.cfg.URL)
	case cmdKeepAlive:
		if c.cfg.OnKeepAlive != nil {
			go func() {
				msg := c.cfg.OnKeepAlive()
				if msg != "" {
					c.ShowBalloon("CloudGrow 保活结果", msg)
				}
			}()
		}
	case cmdRunDaily:
		if c.cfg.OnRunDaily != nil {
			go func() {
				msg := c.cfg.OnRunDaily()
				if msg != "" {
					c.ShowBalloon("CloudGrow 日常任务", msg)
				}
			}()
		}
	case cmdAutoStart:
		next := !IsAutoStartEnabled()
		if err := SetAutoStart(next); err == nil {
			if next {
				c.ShowBalloon("CloudGrow", "已开启 Windows 开机自动后台启动")
			} else {
				c.ShowBalloon("CloudGrow", "已关闭开机自动启动")
			}
		}
	case cmdOpenDir:
		if c.cfg.DataDir != "" {
			OpenDir(c.cfg.DataDir)
		}
	case cmdQuit:
		if c.cfg.OnQuit != nil {
			go c.cfg.OnQuit()
		}
		c.Quit()
	}
}
