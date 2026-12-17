package browser

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/playwright-community/playwright-go"

	"cloudgrow/internal/config"
	"cloudgrow/internal/fsutil"
)

func EnsureDriver() error {
	if os.Getenv("PLAYWRIGHT_DRIVER_PATH") != "" {
		return nil
	}
	// 优先使用项目内置的 driver（兼容 exe 同级、Docker /app、hwcloud-go/、go/ 与根目录布局）
	candidates := []string{
		filepath.Join(config.Root(), "third_party", "playwright-driver"),
		filepath.Join(config.Root(), "hwcloud-go", "third_party", "playwright-driver"),
		filepath.Join(config.Root(), "go", "third_party", "playwright-driver"),
	}
	if exe, err := os.Executable(); err == nil {
		candidates = append([]string{filepath.Join(filepath.Dir(exe), "third_party", "playwright-driver")}, candidates...)
	}
	if runtime.GOOS == "linux" {
		candidates = append(candidates, "/app/third_party/playwright-driver", "/opt/cloudgrow/third_party/playwright-driver")
	}
	for _, local := range candidates {
		if _, err := os.Stat(filepath.Join(local, "package", "cli.js")); err == nil {
			_ = os.Setenv("PLAYWRIGHT_DRIVER_PATH", local)
			return nil
		}
	}
	return playwright.Install(&playwright.RunOptions{SkipInstallBrowsers: true, Verbose: false})
}

// InstallDriverTo 将当前版本匹配的 playwright-driver（含对应平台 Node 运行时）安装到指定目录。
// 支持通过环境变量 PLAYWRIGHT_GO_NPM_REGISTRY 与 NODE_MIRROR 走国内镜像加速。
func InstallDriverTo(dir string) error {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		dir = filepath.Join(config.Root(), "third_party", "playwright-driver")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return playwright.Install(&playwright.RunOptions{
		DriverDirectory:     dir,
		SkipInstallBrowsers: true,
		Verbose:             true,
	})
}

func defaultBrowserArgs() []string {
	args := []string{"--disable-blink-features=AutomationControlled"}
	if runtime.GOOS == "linux" {
		// Linux / Docker 容器常以 root、小 /dev/shm 且无硬件 GPU 的 Xvfb 运行：
		// 关闭沙箱、禁用 /dev/shm 与 GPU 合成，避免虚拟桌面出现大块白屏或启动卡顿。
		// 注：已传 --no-sandbox，无需再传已废弃且会弹警告条的 --disable-gpu-sandbox。
		args = append(args,
			"--no-sandbox",
			"--disable-setuid-sandbox",
			"--disable-dev-shm-usage",
			"--disable-gpu",
			"--lang=zh-CN",
			"--window-size=1280,820",
			"--window-position=40,20",
		)
	}
	return args
}

func defaultIgnoreBrowserArgs() []string {
	return []string{"--enable-automation"}
}

func extractChromeMajor(version string) string {
	v := strings.TrimSpace(version)
	if v == "" {
		return "141"
	}
	if i := strings.IndexByte(v, '.'); i > 0 {
		v = v[:i]
	}
	if len(v) < 2 || len(v) > 4 {
		return "141"
	}
	for _, r := range v {
		if r < '0' || r > '9' {
			return "141"
		}
	}
	return v
}

// buildPlatformChromeUA 生成与当前操作系统及真实 Chromium 主版本号一致的非无头 Chrome UA，
// 避免在 Linux Docker 中伪造 Windows/固定旧版 UA 导致华为云 WAF 418 拦截。
func buildPlatformChromeUA(goos, browserVersion string) string {
	major := extractChromeMajor(browserVersion)
	platform := "Windows NT 10.0; Win64; x64"
	switch goos {
	case "linux":
		// Chromium UA Reduction 规范下 Linux（含 arm64）统一上报 X11; Linux x86_64
		platform = "X11; Linux x86_64"
	case "darwin":
		platform = "Macintosh; Intel Mac OS X 10_15_7"
	}
	return "Mozilla/5.0 (" + platform + ") AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + major + ".0.0.0 Safari/537.36"
}

// resolveContextUA 决定浏览器上下文的 User-Agent：
//   - 显式传入 ua（如华为云必须复用的登录 UA）：原样保留；
//   - 未指定 ua 且有头运行：返回 ""（不覆盖 UA），让 Chromium 输出 100% 真实的原生 UA 与 Client Hints；
//   - 未指定 ua 且无头运行：按当前 OS 和真实 Chromium 主版本号拼出非 HeadlessChrome UA。
func resolveContextUA(requestedUA string, headless bool, browserVersion string) string {
	if trimmed := strings.TrimSpace(requestedUA); trimmed != "" {
		return trimmed
	}
	if !headless {
		return ""
	}
	return buildPlatformChromeUA(runtime.GOOS, browserVersion)
}

func fileExistsNonDir(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func envBrowserOverride() string {
	for _, envKey := range []string{"CHROME_PATH", "CHROMIUM_PATH", "PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH"} {
		if p := strings.TrimSpace(os.Getenv(envKey)); fileExistsNonDir(p) {
			return p
		}
	}
	return ""
}

// findPlaywrightChromiumIn scans ms-playwright cache roots for any installed Chromium binary
// (newest revision first), so an existing chromium-* download is reused even if revision differs.
func findPlaywrightChromiumIn(cacheRoots []string, goos string) string {
	type revCand struct {
		rev  int
		path string
	}
	var found []revCand
	relPaths := []string{
		filepath.Join("chrome-linux64", "chrome"),
		filepath.Join("chrome-linux", "chrome"),
	}
	switch goos {
	case "windows":
		relPaths = []string{
			filepath.Join("chrome-win64", "chrome.exe"),
			filepath.Join("chrome-win", "chrome.exe"),
		}
	case "darwin":
		relPaths = []string{
			filepath.Join("chrome-mac", "Chromium.app", "Contents", "MacOS", "Chromium"),
			filepath.Join("chrome-mac-arm64", "Chromium.app", "Contents", "MacOS", "Chromium"),
		}
	}
	for _, root := range cacheRoots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || !strings.HasPrefix(e.Name(), "chromium-") {
				continue
			}
			revNum, _ := strconv.Atoi(strings.TrimPrefix(e.Name(), "chromium-"))
			for _, rel := range relPaths {
				cand := filepath.Join(root, e.Name(), rel)
				if fileExistsNonDir(cand) {
					found = append(found, revCand{rev: revNum, path: cand})
					break
				}
			}
		}
	}
	if len(found) == 0 {
		return ""
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].rev != found[j].rev {
			return found[i].rev > found[j].rev
		}
		return found[i].path > found[j].path
	})
	return found[0].path
}

// findWindowsBrowserIn locates Chrome -> Chromium (standalone / PATH / ms-playwright) -> Edge
// using explicit base directories and the platform PATH lookup function.
func findWindowsBrowserIn(bases []string, pwCacheRoots []string, lookPath func(string) (string, error)) string {
	// 1. Google Chrome
	for _, base := range bases {
		if strings.TrimSpace(base) == "" {
			continue
		}
		if p := filepath.Join(base, "Google", "Chrome", "Application", "chrome.exe"); fileExistsNonDir(p) {
			return p
		}
	}
	if lookPath != nil {
		if p, err := lookPath("chrome.exe"); err == nil && fileExistsNonDir(p) {
			return p
		}
	}

	// 2. Standalone / Portable Chromium (installer, Scoop, Winget, Ungoogled, PATH, or ms-playwright cache)
	for _, base := range bases {
		if strings.TrimSpace(base) == "" {
			continue
		}
		for _, rel := range []string{
			filepath.Join("Chromium", "Application", "chrome.exe"),
			filepath.Join("Chromium", "chrome.exe"),
			filepath.Join("ungoogled-chromium", "chrome.exe"),
		} {
			if p := filepath.Join(base, rel); fileExistsNonDir(p) {
				return p
			}
		}
	}
	if lookPath != nil {
		for _, bin := range []string{"chromium.exe", "chromium"} {
			if p, err := lookPath(bin); err == nil && fileExistsNonDir(p) {
				return p
			}
		}
	}
	if p := findPlaywrightChromiumIn(pwCacheRoots, "windows"); p != "" {
		return p
	}

	// 3. Microsoft Edge (pre-installed on almost all Windows 10/11 & Cloud PCs)
	for _, base := range bases {
		if strings.TrimSpace(base) == "" {
			continue
		}
		if p := filepath.Join(base, "Microsoft", "Edge", "Application", "msedge.exe"); fileExistsNonDir(p) {
			return p
		}
	}
	if lookPath != nil {
		if p, err := lookPath("msedge.exe"); err == nil && fileExistsNonDir(p) {
			return p
		}
	}
	return ""
}

// FindSystemExecutable 探测本机可用的 Chromium 内核浏览器可执行文件路径。
// Windows 按优先级依次查找：环境变量 → Chrome → Chromium（独立安装 / PATH / ms-playwright）→ Microsoft Edge。
func FindSystemExecutable() string {
	if p := envBrowserOverride(); p != "" {
		return p
	}
	if runtime.GOOS == "windows" {
		bases := []string{
			os.Getenv("ProgramFiles"),
			os.Getenv("ProgramFiles(x86)"),
			os.Getenv("LOCALAPPDATA"),
		}
		var pwRoots []string
		if v := strings.TrimSpace(os.Getenv("PLAYWRIGHT_BROWSERS_PATH")); v != "" && v != "0" {
			pwRoots = append(pwRoots, v)
		}
		if lad := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); lad != "" {
			pwRoots = append(pwRoots, filepath.Join(lad, "ms-playwright"))
		}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			pwRoots = append(pwRoots, filepath.Join(home, ".cache", "ms-playwright"))
		}
		return findWindowsBrowserIn(bases, pwRoots, exec.LookPath)
	}
	candidates := []string{
		"/usr/bin/google-chrome",
		"/usr/bin/google-chrome-stable",
		"/opt/google/chrome/chrome",
		"/usr/bin/chromium",
		"/usr/bin/chromium-browser",
		"/snap/bin/chromium",
		"/usr/bin/microsoft-edge",
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"/Applications/Chromium.app/Contents/MacOS/Chromium",
		"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
	}
	for _, p := range candidates {
		if fileExistsNonDir(p) {
			return p
		}
	}
	for _, bin := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "microsoft-edge"} {
		if p, err := exec.LookPath(bin); err == nil && fileExistsNonDir(p) {
			return p
		}
	}
	var unixPWRoots []string
	if v := strings.TrimSpace(os.Getenv("PLAYWRIGHT_BROWSERS_PATH")); v != "" && v != "0" {
		unixPWRoots = append(unixPWRoots, v)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		unixPWRoots = append(unixPWRoots, filepath.Join(home, ".cache", "ms-playwright"))
	}
	return findPlaywrightChromiumIn(unixPWRoots, runtime.GOOS)
}

// findSystemBrowser 探测本机 Chrome / Chromium / Edge（支持环境变量、Windows、Linux Docker 与 macOS）。
// 返回 (executablePath, channel)：若返回 executablePath 非空，直接指定可执行文件；否则按 channel 启动。
func findSystemBrowser() (string, string) {
	if execPath := FindSystemExecutable(); execPath != "" {
		return execPath, ""
	}
	if runtime.GOOS == "windows" {
		if chromeExists() {
			return "", "chrome"
		}
		return "", ""
	}
	return "", ""
}

func Launch(pw *playwright.Playwright, headless bool) (playwright.Browser, error) {
	ReapOrphanBrowsers() // 见 reap.go
	opts := playwright.BrowserTypeLaunchOptions{
		Headless:          playwright.Bool(headless),
		Args:              defaultBrowserArgs(),
		IgnoreDefaultArgs: defaultIgnoreBrowserArgs(),
	}
	if execPath, channel := findSystemBrowser(); execPath != "" {
		opts.ExecutablePath = playwright.String(execPath)
		opts.Channel = nil
		if br, err := pw.Chromium.Launch(opts); err == nil {
			return br, nil
		}
		opts.ExecutablePath = nil
	} else if channel != "" {
		opts.Channel = playwright.String(channel)
		if br, err := pw.Chromium.Launch(opts); err == nil {
			return br, nil
		}
	}
	if headless {
		opts.Channel = playwright.String("chromium")
	} else {
		opts.Channel = nil
	}
	return pw.Chromium.Launch(opts)
}

func chromeExists() bool {
	for _, base := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("LOCALAPPDATA")} {
		if base == "" {
			continue
		}
		if fileExistsNonDir(filepath.Join(base, "Google", "Chrome", "Application", "chrome.exe")) {
			return true
		}
	}
	return false
}

// LaunchPersistent 优先使用系统 Chrome/Chromium（可复用旧 profile），失败时回退到内置 Chromium。
func LaunchPersistent(pw *playwright.Playwright, dir string, headless bool) (playwright.BrowserContext, error) {
	return LaunchPersistentUA(pw, dir, headless, config.UserAgent())
}

// LaunchPersistentUA 同 LaunchPersistent，但由调用方指定 UA。
//
// 传空字符串 "" 时：
//   - 有头模式不覆盖 UA，让 Chromium 使用自身原生 UA / Client Hints / TLS 指纹，
//     避免 Linux Docker 下伪造 Windows Chrome 固定版本 UA 触发 GitCode WAF 418；
//   - 无头模式自动生成与当前 OS 匹配的 Chrome UA（去除 HeadlessChrome）。
func LaunchPersistentUA(pw *playwright.Playwright, dir string, headless bool, ua string) (playwright.BrowserContext, error) {
	// 启动前先收一遍超龄的孤儿浏览器。
	// 详见 reap.go：defer 防不住 kill -9 / OOM，残留的 Chromium
	// 每个占 200-400 MB，攒几个就把小机器拖垮。
	ReapOrphanBrowsers()

	opts := playwright.BrowserTypeLaunchPersistentContextOptions{
		Headless:          playwright.Bool(headless),
		Viewport:          &playwright.Size{Width: 1280, Height: 900},
		Args:              defaultBrowserArgs(),
		IgnoreDefaultArgs: defaultIgnoreBrowserArgs(),
		Locale:            playwright.String("zh-CN"),
		TimezoneId:        playwright.String("Asia/Shanghai"),
	}
	if resolvedUA := resolveContextUA(ua, headless, ""); resolvedUA != "" {
		opts.UserAgent = playwright.String(resolvedUA)
	}
	if execPath, channel := findSystemBrowser(); execPath != "" {
		opts.ExecutablePath = playwright.String(execPath)
		opts.Channel = nil
		if ctx, err := pw.Chromium.LaunchPersistentContext(dir, opts); err == nil {
			return ctx, nil
		}
		opts.ExecutablePath = nil
	} else if channel != "" {
		opts.Channel = playwright.String(channel)
		if ctx, err := pw.Chromium.LaunchPersistentContext(dir, opts); err == nil {
			return ctx, nil
		}
	}
	// 回退到内置 Chromium。注意 headless 时必须保留 Channel="chromium"：
	// 置空会退到 chrome-headless-shell，而它默认不随 chromium 一起安装。
	if headless {
		opts.Channel = playwright.String("chromium")
	} else {
		opts.Channel = nil
	}
	return pw.Chromium.LaunchPersistentContext(dir, opts)
}

func NewHuaweiContext(pw *playwright.Playwright, headless bool) (playwright.Browser, playwright.BrowserContext, error) {
	br, err := Launch(pw, headless)
	if err != nil {
		return nil, nil, err
	}
	ctx, err := br.NewContext(playwright.BrowserNewContextOptions{
		Viewport:  &playwright.Size{Width: 1600, Height: 1000},
		UserAgent: playwright.String(config.UserAgent()),
	})
	if err != nil {
		br.Close()
		return nil, nil, err
	}
	cookies, err := loadCookies(config.CookieFile())
	if err != nil {
		br.Close()
		return nil, nil, err
	}
	if err := ctx.AddCookies(cookies); err != nil {
		br.Close()
		return nil, nil, err
	}
	return br, ctx, nil
}

func SeedCookies(ctx playwright.BrowserContext, path string) error {
	cookies, err := loadCookies(path)
	if err != nil || len(cookies) == 0 {
		return err
	}
	if err := ctx.AddCookies(cookies); err == nil {
		return nil
	}
	// 回退：逐条注入，避免个别特殊属性 Cookie 导致整批被拒
	var lastErr error
	for _, c := range cookies {
		if err := ctx.AddCookies([]playwright.OptionalCookie{c}); err != nil {
			lastErr = err
		}
	}
	return lastErr
}

func NewStorageContext(pw *playwright.Playwright, stateFile string, headless bool) (playwright.Browser, playwright.BrowserContext, error) {
	return NewStorageContextUA(pw, stateFile, headless, "")
}

// NewStorageContextUA 同 NewStorageContext，但由调用方指定 UA。
// 传入 "" 时有头模式保留 Chromium 原生 UA，无头模式按当前 OS 与真实 Chromium 主版本号生成非无头 UA。
func NewStorageContextUA(pw *playwright.Playwright, stateFile string, headless bool, ua string) (playwright.Browser, playwright.BrowserContext, error) {
	br, err := Launch(pw, headless)
	if err != nil {
		return nil, nil, err
	}

	// StorageStatePath 要求 Playwright 标准格式：
	//   {"cookies":[...], "origins":[...]}
	//
	// 但项目里有两类文件都叫 "state"：
	//   gitcode_state.json  —— Playwright 导出的，本来就是标准格式
	//   cookies.json        —— 我们自己存的，是**裸数组** [{name,value,...}]
	//
	// 直接把裸数组传给 StorageStatePath 会报：
	//   could not parse storage state file:
	//   json: cannot unmarshal array into Go value of type playwright.OptionalStorageState
	//
	// 所以这里先探一下文件头：是 '[' 就转成标准格式再传给 Playwright。
	opts := playwright.BrowserNewContextOptions{
		Viewport:   &playwright.Size{Width: 1440, Height: 1100},
		Locale:     playwright.String("zh-CN"),
		TimezoneId: playwright.String("Asia/Shanghai"),
	}
	if resolvedUA := resolveContextUA(ua, headless, br.Version()); resolvedUA != "" {
		opts.UserAgent = playwright.String(resolvedUA)
	}

	if st, ok := normalizeStorageState(stateFile); ok {
		opts.StorageState = st
	} else {
		opts.StorageStatePath = playwright.String(stateFile)
	}

	ctx, err := br.NewContext(opts)
	if err != nil {
		br.Close()
		return nil, nil, err
	}
	return br, ctx, nil
}

// normalizeStorageState 把裸 cookie 数组转成 Playwright 的 storage state 结构。
//
// 返回 (state, true) 表示转换成功；
// 返回 (nil, false) 表示文件已是标准格式或读取失败，调用方应走 StorageStatePath。
func normalizeStorageState(path string) (*playwright.OptionalStorageState, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, false // 已是对象格式，交给 Playwright 自己读
	}

	var cookies []cookieFile
	if err := json.Unmarshal(trimmed, &cookies); err != nil {
		return nil, false
	}

	state := &playwright.OptionalStorageState{}
	for _, c := range cookies {
		if c.Domain == "" {
			continue // 没 domain 的 cookie 无法注入
		}
		p := c.Path
		if p == "" {
			p = "/"
		}
		oc := playwright.OptionalCookie{
			Name:   c.Name,
			Value:  c.Value,
			Domain: playwright.String(c.Domain),
			Path:   playwright.String(p),
		}
		if c.Expires > 0 {
			oc.Expires = playwright.Float(c.Expires)
		}
		if c.HttpOnly {
			oc.HttpOnly = playwright.Bool(true)
		}
		if c.Secure || (c.SameSite != nil && string(*c.SameSite) == "None") {
			oc.Secure = playwright.Bool(true)
		}
		if c.SameSite != nil {
			oc.SameSite = c.SameSite
		}
		state.Cookies = append(state.Cookies, oc)
	}
	return state, true
}

type cookieFile struct {
	Name     string                        `json:"name"`
	Value    string                        `json:"value"`
	Domain   string                        `json:"domain"`
	Path     string                        `json:"path"`
	Expires  float64                       `json:"expires"`
	HttpOnly bool                          `json:"httpOnly,omitempty"`
	Secure   bool                          `json:"secure,omitempty"`
	SameSite *playwright.SameSiteAttribute `json:"sameSite,omitempty"`
}

func loadCookies(path string) ([]playwright.OptionalCookie, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var list []cookieFile
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, err
	}
	out := make([]playwright.OptionalCookie, 0, len(list))
	for _, c := range list {
		if c.Name == "" {
			continue
		}
		item := playwright.OptionalCookie{Name: c.Name, Value: c.Value}
		if c.Domain != "" {
			item.Domain = playwright.String(c.Domain)
		}
		if c.Path != "" {
			item.Path = playwright.String(c.Path)
		} else {
			item.Path = playwright.String("/")
		}
		if c.Expires > 0 {
			item.Expires = playwright.Float(c.Expires)
		}
		if c.HttpOnly {
			item.HttpOnly = playwright.Bool(true)
		}
		if c.Secure || (c.SameSite != nil && string(*c.SameSite) == "None") {
			item.Secure = playwright.Bool(true)
		}
		if c.SameSite != nil {
			item.SameSite = c.SameSite
		}
		out = append(out, item)
	}
	return out, nil
}

type savedCookie = cookieFile

func SaveContextCookies(ctx playwright.BrowserContext, path string) error {
	cookies, err := ctx.Cookies()
	if err != nil {
		return err
	}
	out := make([]savedCookie, 0, len(cookies))
	for _, c := range cookies {
		out = append(out, savedCookie{
			Name:     c.Name,
			Value:    c.Value,
			Domain:   c.Domain,
			Path:     c.Path,
			Expires:  c.Expires,
			HttpOnly: c.HttpOnly,
			Secure:   c.Secure,
			SameSite: c.SameSite,
		})
	}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(path, data, 0o600)
}