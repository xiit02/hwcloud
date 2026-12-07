package main

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"cloudgrow/internal/browser"
	"cloudgrow/internal/cli"
	"cloudgrow/internal/config"
	"cloudgrow/internal/tray"
	"cloudgrow/internal/web"
)

func main() {
	// Ensure bundled driver path resolves before anything else.
	ensureBundledDriverEnv()

	args := os.Args
	if len(args) < 2 {
		// Double-clicking cloudgrow.exe launches tray + web dashboard directly.
		os.Exit(runServe([]string{"--addr", "127.0.0.1:8899"}))
	}
	if args[1] == "serve" {
		os.Exit(runServe(args[2:]))
	}
	if strings.HasPrefix(args[1], "--") {
		os.Exit(runServe(args[1:]))
	}

	// CLI subcommands (login, status, daily, weekly, all, etc.) attach to caller console if present.
	tray.AttachParentConsole()
	os.Exit(cli.Main(args))
}

func ensureBundledDriverEnv() {
	if os.Getenv("PLAYWRIGHT_DRIVER_PATH") != "" {
		return
	}
	_ = browser.EnsureDriver()
	if os.Getenv("PLAYWRIGHT_DRIVER_PATH") != "" {
		return
	}
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "third_party", "playwright-driver")
		if _, err := os.Stat(filepath.Join(cand, "package", "cli.js")); err == nil {
			_ = os.Setenv("PLAYWRIGHT_DRIVER_PATH", cand)
		}
	}
}

func browserURL(addr string) string {
	host := addr
	if strings.HasPrefix(host, ":") {
		host = "127.0.0.1" + host
	} else if strings.HasPrefix(host, "0.0.0.0:") {
		host = "127.0.0.1:" + strings.TrimPrefix(host, "0.0.0.0:")
	}
	return "http://" + host
}

func probeRunningInstance(url string) bool {
	c := &http.Client{Timeout: 400 * time.Millisecond}
	resp, err := c.Get(url + "/api/auth/state")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusInternalServerError
}

func waitServerReady(url string, maxWait time.Duration) {
	deadline := time.Now().Add(maxWait)
	c := &http.Client{Timeout: 300 * time.Millisecond}
	for time.Now().Before(deadline) {
		resp, err := c.Get(url + "/api/auth/state")
		if err == nil {
			resp.Body.Close()
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
}

func runServe(rest []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:8899", "监听地址")
	noTray := fs.Bool("no-tray", false, "禁用 Windows 系统托盘（无头/测试模式）")
	noOpen := fs.Bool("no-open", false, "启动后不自动打开浏览器")
	if err := fs.Parse(rest); err != nil {
		return 2
	}

	url := browserURL(*addr)

	// If already running on this port, bring up the dashboard instead of crashing or conflicting.
	if probeRunningInstance(url) {
		if !*noOpen {
			tray.OpenURL(url)
		}
		return 0
	}

	if *noTray || runtime.GOOS != "windows" {
		tray.AttachParentConsole()
		srv, err := web.NewServer(*addr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "启动失败: %v\n", err)
			return 1
		}
		if err := srv.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "运行异常: %v\n", err)
			return 1
		}
		return 0
	}

	srv, err := web.NewServer(*addr)
	if err != nil {
		return 1
	}
	srv.SetTrayMode(true)
	tray.PreventSystemSleep()
	defer tray.ClearSystemSleep()

	srvErr := make(chan error, 1)
	go func() {
		srvErr <- srv.Start()
	}()

	waitServerReady(url, 8*time.Second)
	if !*noOpen {
		tray.OpenURL(url)
	}

	trayErr := tray.Run(tray.Config{
		Tooltip: "CloudGrow 助手 · 运行中",
		URL:     url,
		DataDir: config.Root(),
		OnKeepAlive: func() string {
			return srv.TriggerKeepAliveFromTray()
		},
		OnRunDaily: func() string {
			return srv.TriggerDailyFromTray()
		},
		OnQuit: func() {
			srv.Shutdown()
		},
	})
	srv.Shutdown()

	select {
	case err := <-srvErr:
		if err != nil && trayErr != nil {
			return 1
		}
	case <-time.After(3 * time.Second):
	}
	return 0
}
