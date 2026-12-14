package task

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/playwright-community/playwright-go"

	"cloudgrow/internal/browser"
	"cloudgrow/internal/config"
	"cloudgrow/internal/fsutil"
	"cloudgrow/internal/huawei"
	"cloudgrow/internal/textutil"
)

const probeLoginJS = `async () => {
  try {
    const r = await fetch('https://grow-dataset.developer.huaweicloud.com/api/v1/hdgrowservice/user/info', {
      credentials: 'include',
      headers: { 'Accept': 'application/json, text/plain, */*' }
    });
    if (r.ok) {
      const j = await r.json();
      if (j && j.code === 0 && j.data && (j.data.domain_name || j.data.iam_name || j.data.id)) {
        return j.data;
      }
    }
  } catch (e) {}
  try {
    const base = 'https://devdata.huaweicloud.com';
    const r = await fetch(base + '/api/get-ainfo', {credentials: 'include'});
    const csrf = r.headers.get('csrf');
    if (!csrf) return null;
    const p = await fetch(base + '/rest/developer/fwdu/rest/developer/user/hdcommunityservice/v1/member/get-personal-info',
      {credentials: 'include', headers: {csrf}});
    if (!p.ok) return null;
    const d = await p.json();
    return (d && !d.error_code) ? d : null;
  } catch (e) { return null; }
}`

func probeLoginPage(page playwright.Page) map[string]any {
	v, err := page.Evaluate(probeLoginJS)
	if err != nil {
		return nil
	}
	if m, ok := v.(map[string]any); ok && len(m) > 0 {
		return m
	}
	return nil
}

func probeGrowUserFromContext(ctx playwright.BrowserContext, ua string) map[string]any {
	cookies, err := ctx.Cookies()
	if err != nil || len(cookies) == 0 {
		return nil
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil
	}
	byHost := map[string][]*http.Cookie{}
	for _, c := range cookies {
		host := strings.TrimPrefix(strings.TrimSpace(c.Domain), ".")
		if host == "" {
			continue
		}
		p := c.Path
		if p == "" {
			p = "/"
		}
		hc := &http.Cookie{Name: c.Name, Value: c.Value, Domain: c.Domain, Path: p, Secure: c.Secure, HttpOnly: c.HttpOnly}
		if c.Expires > 0 {
			hc.Expires = time.Unix(int64(c.Expires), 0)
		}
		byHost[host] = append(byHost[host], hc)
	}
	for host, list := range byHost {
		byPath := map[string][]*http.Cookie{}
		for _, hc := range list {
			byPath[hc.Path] = append(byPath[hc.Path], hc)
		}
		for p, grp := range byPath {
			jar.SetCookies(&url.URL{Scheme: "https", Host: host, Path: p}, grp)
		}
	}
	client := &http.Client{
		Jar: jar, Timeout: 8 * time.Second,
		Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}},
	}
	req, err := http.NewRequest(http.MethodGet, huawei.GrowAPIBase+"/user/info", nil)
	if err != nil {
		return nil
	}
	if ua == "" {
		ua = config.DefaultUA
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Origin", huawei.GrowBase)
	req.Header.Set("Referer", huawei.GrowBase+"/")
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<18))
	var env struct {
		Code int            `json:"code"`
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || env.Code != 0 || len(env.Data) == 0 {
		return nil
	}
	for _, k := range []string{"domain_name", "iam_name", "id"} {
		if s, ok := env.Data[k].(string); ok && strings.TrimSpace(s) != "" {
			return env.Data
		}
	}
	return nil
}

var syncSkipDirs = map[string]bool{
	"Cache":                    true,
	"Cache_Data":               true,
	"Code Cache":               true,
	"GPUCache":                 true,
	"GrShaderCache":            true,
	"GraphiteDawnCache":        true,
	"DawnGraphiteCache":        true,
	"DawnWebGPUCache":          true,
	"ShaderCache":              true,
	"Crashpad":                 true,
	"BrowserMetrics":           true,
	"Safe Browsing":            true,
	"component_crx_cache":      true,
	"OnDeviceHeadSuggestModel": true,
	"OptimizationHints":        true,
	"Subresource Filter":       true,
}

func SyncStateDir(srcDir, dstDir string) error {
	if filepath.Clean(srcDir) == filepath.Clean(dstDir) {
		return nil
	}
	// 目标目录不存在时直接原子重命名（毫秒级）。
	if _, err := os.Stat(dstDir); os.IsNotExist(err) {
		if err := os.MkdirAll(filepath.Dir(dstDir), 0o755); err == nil {
			if err := os.Rename(srcDir, dstDir); err == nil {
				return nil
			}
		}
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	// 目标已存在（重登/同名覆盖）：对 browser_profile 整体原子切换，避免逐个写上百个 Chrome 文件。
	srcProf := filepath.Join(srcDir, "browser_profile")
	dstProf := filepath.Join(dstDir, "browser_profile")
	if info, err := os.Stat(srcProf); err == nil && info.IsDir() {
		_ = os.RemoveAll(dstProf)
		_ = os.Rename(srcProf, dstProf)
	}
	return filepath.Walk(srcDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil || rel == "." {
			return nil
		}
		base := filepath.Base(rel)
		if info.IsDir() && syncSkipDirs[base] {
			return filepath.SkipDir
		}
		if strings.HasPrefix(base, "Singleton") || base == "lockfile" || base == "LOCK" {
			return nil
		}
		target := filepath.Join(dstDir, rel)
		if info.IsDir() {
			_ = os.MkdirAll(target, 0o755)
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			if rel == "cookies.json" {
				return rerr
			}
			return nil
		}
		if werr := os.MkdirAll(filepath.Dir(target), 0o755); werr != nil {
			return nil
		}
		if werr := fsutil.WriteFileAtomic(target, data, 0o600); werr != nil && rel == "cookies.json" {
			return werr
		}
		return nil
	})
}

// extractHwidSid 从浏览器里取出 hwid_cas_sid。
func extractHwidSid(ctx playwright.BrowserContext, page playwright.Page, preCapturedSid string) string {
	// 1. 优先用登录页轮询期间顺手抓到的，或当前页面上的 hwid_cas_sid（零额外等待）
	if v := strings.TrimSpace(preCapturedSid); v != "" {
		return v
	}
	if v := readSidFromPage(page); v != "" {
		return v
	}
	// 2. 若本账号此前已保存过设备信任标识，也不再额外开标签页耗时等待
	if oldSid, err := LoadHwidSid(); err == nil && strings.TrimSpace(oldSid) != "" {
		return strings.TrimSpace(oldSid)
	}

	// 3. 首次登录且尚未拿到时，再快速开临时页读取（最多 3 秒）
	tmp, err := ctx.NewPage()
	if err != nil {
		return ""
	}
	defer tmp.Close()

	if _, err := tmp.Goto(
		"https://auth.huaweicloud.com/authui/login.html?service=https%3A%2F%2Fwww.huaweicloud.com%2F&locale=zh-cn",
		playwright.PageGotoOptions{
			WaitUntil: playwright.WaitUntilStateDomcontentloaded,
			Timeout:   playwright.Float(3000),
		},
	); err == nil {
		if v := readSidFromPage(tmp); v != "" {
			return v
		}
	}
	return ""
}

const readSidJS = `() => {
  const out = {};
  try { out.ls = localStorage.getItem('hwid_cas_sid') || ''; } catch (e) {}
  try { out.ss = sessionStorage.getItem('hwid_cas_sid') || ''; } catch (e) {}
  try {
    if (window.localStorage && localStorage.hwid_cas_sid) out.raw = localStorage.hwid_cas_sid;
  } catch (e) {}
  try {
    if (window.hwidSDK && typeof window.hwidSDK.getSid === 'function') {
      out.sdk = window.hwidSDK.getSid() || '';
    }
  } catch (e) {}
  return out;
}`

func readSidFromPage(page playwright.Page) string {
	v, err := page.Evaluate(readSidJS)
	if err != nil {
		return ""
	}
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	for _, k := range []string{"ls", "ss", "raw", "sdk"} {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// LoginHuawei 打开浏览器手动登录，成功后导出 cookie 与 UA。
func LoginHuawei(timeoutSec int) error {
	_, err := LoginHuaweiUser(timeoutSec)
	return err
}

// ChromeAutoLoginResult captures the outcome of an unattended Chrome password login attempt.
type ChromeAutoLoginResult struct {
	OK          bool     `json:"ok"`
	Stage       string   `json:"stage"`          // done | wrong_password | slider_failed | need_sms | need_manual | form_not_found | login_timeout
	Mode        string   `json:"mode,omitempty"` // sso_auto | password_submit
	Username    string   `json:"username,omitempty"`
	Message     string   `json:"message,omitempty"`
	PageURL     string   `json:"page_url,omitempty"`
	MatchedRule string   `json:"matched_rule,omitempty"`
	Steps       []string `json:"steps,omitempty"`
}

func resolveHuaweiUA(page playwright.Page) string {
	if v, err := page.Evaluate("navigator.userAgent"); err == nil {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	return config.DefaultUA
}

func huaweiPersonalUsername(personal map[string]any) string {
	for _, key := range []string{"domain_name", "iam_name", "memAlias", "memName", "username", "id"} {
		if value, ok := personal[key].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return "未知用户"
}

func huaweiExpectedUsername(username string) string {
	username = strings.TrimSpace(username)
	if username == "未知用户" || textutil.LooksLikePhone(username) {
		return ""
	}
	return username
}

func validateHuaweiLoginIdentity(personal map[string]any, expectedUsername string) error {
	expectedUsername = huaweiExpectedUsername(expectedUsername)
	if expectedUsername != "" && huaweiPersonalUsername(personal) != expectedUsername {
		return fmt.Errorf("登录身份与预期华为账号不一致，未保存会话，请手动核对账号")
	}
	return nil
}

func uniqueHuaweiAccountMatch(expectedUsername string, visibleNames []string) int {
	expectedUsername = huaweiExpectedUsername(expectedUsername)
	if expectedUsername == "" {
		return -1
	}
	match := -1
	for i, name := range visibleNames {
		if strings.TrimSpace(name) == expectedUsername {
			if match >= 0 {
				return -1
			}
			match = i
		}
	}
	return match
}

func selectHuaweiLoginAccount(page playwright.Page, expectedUsername string) bool {
	expectedUsername = huaweiExpectedUsername(expectedUsername)
	if expectedUsername == "" {
		return false
	}
	var candidates []playwright.Locator
	var names []string
	seen := map[playwright.Frame]bool{}
	for _, frame := range append([]playwright.Frame{page.MainFrame()}, page.Frames()...) {
		if frame == nil || seen[frame] {
			continue
		}
		seen[frame] = true
		items, err := frame.GetByText(expectedUsername, playwright.FrameGetByTextOptions{Exact: playwright.Bool(true)}).All()
		if err != nil {
			return false
		}
		for _, item := range items {
			visible, err := item.IsVisible()
			if err != nil {
				return false
			}
			if !visible {
				continue
			}
			text, err := item.InnerText()
			if err != nil {
				return false
			}
			candidates = append(candidates, item)
			names = append(names, text)
		}
	}
	match := uniqueHuaweiAccountMatch(expectedUsername, names)
	return match >= 0 && candidates[match].Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}) == nil
}

func finalizeHuaweiBrowserLogin(ctx playwright.BrowserContext, page playwright.Page, ua, preCapturedSid string, personal map[string]any) (string, error) {
	if err := browser.SaveContextCookies(ctx, config.CookieFile()); err != nil {
		return "", err
	}

	// 抓 hwid_cas_sid：优先用登录页顺手捕获的，零额外打开页面耗时。
	if sid := extractHwidSid(ctx, page, preCapturedSid); sid != "" {
		if err := SaveHwidSid(sid); err != nil {
			fmt.Printf("[!] hwid_cas_sid 保存失败：%v\n", err)
		} else {
			fmt.Println("[+] hwid_cas_sid 已保存")
		}
	}

	meta := map[string]any{}
	if data, err := os.ReadFile(config.MetaFile()); err == nil {
		_ = json.Unmarshal(data, &meta)
	}
	meta["user_agent"] = ua
	meta["login_at"] = time.Now().Format("2006-01-02 15:04:05")
	if data, err := json.MarshalIndent(meta, "", "  "); err == nil {
		_ = fsutil.WriteFileAtomic(config.MetaFile(), data, 0o600)
	}

	return huaweiPersonalUsername(personal), nil
}

func isHuaweiLoginURL(u string) bool {
	lu := strings.ToLower(strings.TrimSpace(u))
	return strings.Contains(lu, "auth.huaweicloud.com") ||
		strings.Contains(lu, ".cloud.huawei.com") ||
		strings.Contains(lu, "uniportal") ||
		strings.Contains(lu, "/authui/")
}

func huaweiIntlLoginURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		if strings.Contains(raw, "site=") {
			return raw
		}
		sep := "?"
		if strings.Contains(raw, "?") {
			sep = "&"
		}
		return raw + sep + "site=intl"
	}
	q := u.Query()
	q.Set("site", "intl")
	u.RawQuery = q.Encode()
	return u.String()
}

func isHuaweiIDMainlandSDKURL(raw string) bool {
	lu := strings.ToLower(strings.TrimSpace(raw))
	return strings.Contains(lu, "id1.cloud.huawei.com") &&
		(strings.Contains(lu, "hwidjssdk") || strings.Contains(lu, "unifiedidmportal"))
}

func watchHuaweiMainlandSDKFailure(ctx playwright.BrowserContext) func() bool {
	var failed atomic.Bool
	ctx.OnRequestFailed(func(req playwright.Request) {
		if isHuaweiIDMainlandSDKURL(req.URL()) {
			failed.Store(true)
		}
	})
	return failed.Load
}

func isHuaweiQRInProgress(page playwright.Page) bool {
	v, err := page.Evaluate(`() => {
		const txt = (document.body && document.body.innerText) || '';
		return txt.includes('请在手机上确认') || txt.includes('扫码成功') || txt.includes('已扫描') || txt.includes('正在登录');
	}`)
	if err != nil {
		return false
	}
	ok, _ := v.(bool)
	return ok
}

func isHuaweiLoginSDKReady(page playwright.Page) bool {
	v, err := page.Evaluate(`() => {
		if (typeof window.hwidSDK === 'object' && window.hwidSDK) return true;
		for (const el of document.querySelectorAll('.hwidsdk_mudule input, input[type="password"]')) {
			const r = el.getBoundingClientRect();
			if (r.width > 40 && r.height > 16) return true;
		}
		return false;
	}`)
	if err != nil {
		return false
	}
	ok, _ := v.(bool)
	return ok
}

func humanFillInput(loc playwright.Locator, val string) error {
	_ = loc.Click()
	time.Sleep(180 * time.Millisecond)
	_ = loc.Press("Control+A")
	_ = loc.Press("Backspace")
	time.Sleep(120 * time.Millisecond)
	if err := loc.PressSequentially(val, playwright.LocatorPressSequentiallyOptions{
		Delay: playwright.Float(65),
	}); err == nil {
		if got, gerr := loc.InputValue(); gerr == nil && got == val {
			return nil
		}
	}
	return loc.Fill(val)
}

func tryClickTrustConfirm(page playwright.Page) bool {
	frames := append([]playwright.Frame{page.MainFrame()}, page.Frames()...)
	seen := map[playwright.Frame]bool{}
	for _, fr := range frames {
		if fr == nil || seen[fr] {
			continue
		}
		seen[fr] = true
		v, err := fr.Evaluate(`() => {
			const txt = (document.body?.innerText || '').trim();
			if (!/信任此浏览器|信任此设备|信任该设备/.test(txt)) return false;
			const hasSms = !!document.querySelector('input[placeholder*="验证码"], input[name*="code" i], input[id*="code" i]');
			if (hasSms) return false;
			const btns = Array.from(document.querySelectorAll('button, a, input[type="button"], input[type="submit"], .hwid-btn, [role="button"], div[class*="btn"], span[class*="btn"]'));
			for (const b of btns) {
				if (!(b.offsetParent !== null || b.getBoundingClientRect().height > 0)) continue;
				const label = (b.innerText || b.value || '').trim();
				if (/^(信任|确认信任|信任此浏览器|信任此设备|是)$/.test(label)) {
					b.click();
					return true;
				}
			}
			return false;
		}`)
		if err == nil {
			if clicked, ok := v.(bool); ok && clicked {
				return true
			}
		}
	}
	return false
}

func submitHuaweiLoginForm(formFrame playwright.Frame, userLoc, pwdLoc playwright.Locator, loginID, password string) (bool, string, error) {
	time.Sleep(400 * time.Millisecond)
	if err := humanFillInput(userLoc, loginID); err != nil {
		return false, "", fmt.Errorf("填写账号失败: %w", err)
	}
	time.Sleep(350 * time.Millisecond)
	if err := humanFillInput(pwdLoc, password); err != nil {
		return false, "", fmt.Errorf("填写密码失败: %w", err)
	}
	time.Sleep(450 * time.Millisecond)

	// 仅勾选登录表单中未勾选的协议同意复选框
	_, _ = formFrame.Evaluate(`() => {
		const boxes = document.querySelectorAll('input[type="checkbox"]');
		for (const cb of boxes) {
			if (!cb.checked && cb.offsetParent !== null) {
				const txt = (cb.closest('label, div, form')?.innerText || '').trim();
				if (/同意|协议|隐私/.test(txt)) cb.click();
			}
		}
	}`)
	time.Sleep(250 * time.Millisecond)

	for _, sel := range []string{
		`#btn_submit`,
		`#loginBtn`,
		`button[ht="btn_pwdlogin_submit"]`,
		`.hwid-login-btn`,
		`.hwid-btn-primary:not(.hwid-disabled):has-text("登录")`,
		`.hwid-btn-primary:not(.hwid-disabled):has-text("Log In")`,
		`.hwid-btn.hwid-btn-primary:not(.hwid-disabled)`,
		`.hwid-btn:has-text("登录")`,
		`.hwid-btn:has-text("Log In")`,
		`[role="button"]:has-text("登录")`,
		`button:has-text("登录")`,
		`button:has-text("Log In")`,
		`input[type="submit"]`,
		`button[type="submit"]`,
	} {
		btn := formFrame.Locator(sel).First()
		if vis, _ := btn.IsVisible(); vis {
			if err := btn.Click(); err == nil {
				return true, sel, nil
			}
		}
	}
	_ = pwdLoc.Press("Enter")
	return false, "", nil
}

func prefillHuaweiPhoneInput(page playwright.Page, phone string) bool {
	sels := []string{
		`input[placeholder*="手机号"]`,
		`input[type="tel"]`,
		`input[ht*="phone"]`,
	}
	frames := append([]playwright.Frame{page.MainFrame()}, page.Frames()...)
	seen := map[playwright.Frame]bool{}
	for _, fr := range frames {
		if fr == nil || seen[fr] {
			continue
		}
		seen[fr] = true
		for _, sel := range sels {
			loc := fr.Locator(sel).First()
			if vis, _ := loc.IsVisible(); vis {
				if err := humanFillInput(loc, phone); err == nil {
					return true
				}
			}
		}
	}
	return false
}

// ChromePasswordLogin 使用持久化 Chrome Profile 与已保存账密执行无人值守自动重登。
func ChromePasswordLogin(loginID, password string, headless bool, expectedUsername string) (*ChromeAutoLoginResult, error) {
	loginID = strings.TrimSpace(loginID)
	steps := []string{}
	addStep := func(s string) {
		steps = append(steps, fmt.Sprintf("[%s] %s", time.Now().Format("15:04:05"), s))
	}

	if loginID == "" || strings.TrimSpace(password) == "" {
		return &ChromeAutoLoginResult{OK: false, Stage: "form_not_found", Message: "缺少登录账号或密码", Steps: steps}, nil
	}
	if err := browser.EnsureDriver(); err != nil {
		return nil, err
	}
	pw, err := playwright.Run()
	if err != nil {
		return nil, err
	}
	defer pw.Stop()

	hadProfile := profileDirExists()
	if err := os.MkdirAll(config.HuaweiProfileDir(), 0o755); err != nil {
		return nil, err
	}
	modeLabel := "无头后台模式"
	if !headless {
		modeLabel = "可见 Chrome 窗口模式"
	}
	addStep("启动持久化 Chrome Profile（" + modeLabel + "）")
	ctx, err := browser.LaunchPersistent(pw, config.HuaweiProfileDir(), headless)
	if err != nil {
		return nil, err
	}
	defer ctx.Close()

	// 仅在首次创建空白 Profile 时用 cookies.json 预热，避免覆盖已信任 Chrome Profile 里更新鲜的信任 Cookie。
	if !hadProfile {
		_ = browser.SeedCookies(ctx, config.CookieFile())
		addStep("首次初始化 Profile，已导入基础 Cookie")
	}

	var page playwright.Page
	if pages := ctx.Pages(); len(pages) > 0 {
		page = pages[0]
	} else {
		page, err = ctx.NewPage()
		if err != nil {
			return nil, err
		}
	}

	failWithDiag := func(res *ChromeAutoLoginResult) (*ChromeAutoLoginResult, error) {
		if page != nil && !page.IsClosed() {
			res.PageURL = page.URL()
		}
		res.Steps = steps
		return res, nil
	}

	mainlandSDKFailed := watchHuaweiMainlandSDKFailure(ctx)
	addStep("打开华为云登录入口")
	if _, err := page.Goto(huawei.GrowLoginURL, playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateDomcontentloaded,
		Timeout:   playwright.Float(45000),
	}); err != nil {
		return nil, err
	}
	ua := resolveHuaweiUA(page)
	finalize := func(personal map[string]any, capturedSid string) (string, error) {
		if err := validateHuaweiLoginIdentity(personal, expectedUsername); err != nil {
			return "", err
		}
		return finalizeHuaweiBrowserLogin(ctx, page, ua, capturedSid, personal)
	}

	// 给持久化 Chrome Profile 一个短暂窗口看是否直接 SSO 跳转登录成功。
	for i := 0; i < 4; i++ {
		if m := probeLoginPage(page); m != nil {
			uname, ferr := finalize(m, "")
			if ferr != nil {
				return nil, ferr
			}
			addStep("持久化 Profile 免密直接续回成功（" + uname + "）")
			return &ChromeAutoLoginResult{
				OK:       true,
				Stage:    "done",
				Mode:     "sso_auto",
				Username: uname,
				Message:  "浏览器会话自动续期成功",
				PageURL:  page.URL(),
				Steps:    steps,
			}, nil
		}
		if !isHuaweiLoginURL(page.URL()) {
			if m := probeGrowUserFromContext(ctx, ua); m != nil {
				uname, ferr := finalize(m, "")
				if ferr != nil {
					return nil, ferr
				}
				addStep("持久化 Profile 免密直接续回成功（" + uname + "）")
				return &ChromeAutoLoginResult{
					OK:       true,
					Stage:    "done",
					Mode:     "sso_auto",
					Username: uname,
					Message:  "浏览器会话自动续期成功",
					PageURL:  page.URL(),
					Steps:    steps,
				}, nil
			}
		}
		time.Sleep(1500 * time.Millisecond)
	}

	addStep("查找华为云账号/密码输入框")
	userLoc, pwdLoc, formFrame := findHuaweiLoginInputs(page, 12*time.Second)
	if (userLoc == nil || pwdLoc == nil) && isHuaweiLoginURL(page.URL()) && (mainlandSDKFailed() || !isHuaweiLoginSDKReady(page)) {
		addStep("华为账号国内登录组件加载受阻，自动切换海外节点（site=intl）重试")
		if _, gerr := page.Goto(huaweiIntlLoginURL(huawei.GrowLoginURL), playwright.PageGotoOptions{
			WaitUntil: playwright.WaitUntilStateDomcontentloaded,
			Timeout:   playwright.Float(45000),
		}); gerr == nil {
			userLoc, pwdLoc, formFrame = findHuaweiLoginInputs(page, 25*time.Second)
		}
	}
	if userLoc == nil || pwdLoc == nil {
		// 等待输入框期间如果页面其实已经自动 SSO 跳回成长中心了，按成功收尾
		if m := probeLoginPage(page); m != nil {
			uname, ferr := finalize(m, "")
			if ferr != nil {
				return nil, ferr
			}
			addStep("页面已自动跳转完成登录（" + uname + "）")
			return &ChromeAutoLoginResult{
				OK:       true,
				Stage:    "done",
				Mode:     "sso_auto",
				Username: uname,
				Message:  "浏览器会话自动续期成功",
				PageURL:  page.URL(),
				Steps:    steps,
			}, nil
		}
		addStep("未找到账号/密码输入框（当前 URL: " + page.URL() + "）")
		return failWithDiag(&ChromeAutoLoginResult{
			OK:          false,
			Stage:       "form_not_found",
			MatchedRule: "inputs_not_visible",
			Message:     "未识别到华为云账密输入框",
		})
	}

	addStep("已定位账密输入框，开始拟人化输入")
	submitted, submittedSel, serr := submitHuaweiLoginForm(formFrame, userLoc, pwdLoc, loginID, password)
	if serr != nil {
		return failWithDiag(&ChromeAutoLoginResult{OK: false, Stage: "form_not_found", Message: serr.Error()})
	}
	if !submitted {
		addStep("未命中显式提交按钮，已尝试回车提交并等待跳转")
	} else {
		addStep("已提交账密（" + submittedSel + "），等待华为云跳转与校验响应")
	}

	submitAt := time.Now()
	time.Sleep(1500 * time.Millisecond)

	deadline := time.Now().Add(35 * time.Second)
	lastBlockerStage := ""
	blockerHits := 0
	accountSelected := false
	var capturedSid string
	for time.Now().Before(deadline) {
		if page.IsClosed() {
			return failWithDiag(&ChromeAutoLoginResult{OK: false, Stage: "login_timeout", Message: "浏览器提前关闭"})
		}
		if capturedSid == "" && isHuaweiLoginURL(page.URL()) {
			if sid := readSidFromPage(page); sid != "" {
				capturedSid = sid
			}
		}
		if m := probeLoginPage(page); m != nil {
			uname, ferr := finalize(m, capturedSid)
			if ferr != nil {
				return nil, ferr
			}
			addStep("账密自动重登成功并保存新会话（" + uname + "）")
			return &ChromeAutoLoginResult{
				OK:       true,
				Stage:    "done",
				Mode:     "password_submit",
				Username: uname,
				Message:  "已通过账密自动重登",
				PageURL:  page.URL(),
				Steps:    steps,
			}, nil
		}
		if !isHuaweiLoginURL(page.URL()) {
			if m := probeGrowUserFromContext(ctx, ua); m != nil {
				uname, ferr := finalize(m, capturedSid)
				if ferr != nil {
					return nil, ferr
				}
				addStep("账密自动重登成功并保存新会话（" + uname + "）")
				return &ChromeAutoLoginResult{
					OK:       true,
					Stage:    "done",
					Mode:     "password_submit",
					Username: uname,
					Message:  "已通过账密自动重登",
					PageURL:  page.URL(),
					Steps:    steps,
				}, nil
			}
		}
		if tryClickTrustConfirm(page) {
			addStep("检测到「信任此浏览器/设备」确认弹窗，已自动点击确认")
			time.Sleep(1500 * time.Millisecond)
			continue
		}
		// 提交后留足至少 2.5s 响应窗口，避免页面尚未开始跳转就误判
		if time.Since(submitAt) >= 2500*time.Millisecond {
			if blocker := inspectHuaweiLoginBlocker(page); blocker != nil {
				if blocker.Stage == "wrong_password" {
					addStep("检测到账号/密码错误（" + blocker.MatchedRule + "）")
					return failWithDiag(blocker)
				}
				if blocker.Stage == lastBlockerStage {
					blockerHits++
				} else {
					lastBlockerStage = blocker.Stage
					blockerHits = 1
				}
				// 对滑块/短信/多账号要求连续两次命中（约 1.2s），避免单帧过渡状态误杀
				if blockerHits >= 2 {
					if !accountSelected && strings.HasPrefix(blocker.MatchedRule, "multi_account:") && selectHuaweiLoginAccount(page, expectedUsername) {
						accountSelected = true
						lastBlockerStage = ""
						blockerHits = 0
						addStep("已精确选择保存的华为账号，等待登录结果")
						time.Sleep(1200 * time.Millisecond)
						continue
					}
					addStep("确认触发拦截：" + blocker.Stage + "（" + blocker.MatchedRule + "）")
					return failWithDiag(blocker)
				}
			} else {
				lastBlockerStage = ""
				blockerHits = 0
			}
		}
		time.Sleep(1200 * time.Millisecond)
	}

	addStep("等待 35 秒仍未完成登录跳转（当前 URL: " + page.URL() + "）")
	return failWithDiag(&ChromeAutoLoginResult{
		OK:          false,
		Stage:       "login_timeout",
		MatchedRule: "timeout_35s",
		Message:     "账密提交后未完成跳转，可能触发人机验证或页面加载超时",
	})
}

func findHuaweiLoginInputs(page playwright.Page, wait time.Duration) (playwright.Locator, playwright.Locator, playwright.Frame) {
	deadline := time.Now().Add(wait)
	tabSelectors := []string{
		`text=密码登录`,
		`text=账密登录`,
		`text=华为账号登录`,
		`[ht="tab_pwdlogin"]`,
		`text=Password login`,
	}
	userSelectors := []string{
		`input[ht="input_pwdlogin_account"]`,
		`#personalAccountInput`,
		`#userNameInput`,
		`input[name="userName"]`,
		`input[placeholder*="华为账号"]`,
		`input[placeholder*="账号"]`,
		`input[placeholder*="手机号"]`,
		`input[placeholder*="邮箱"]`,
		`input[placeholder*="用户名"]`,
		`input[type="text"]`,
	}
	pwdSelectors := []string{
		`input[ht="input_pwdlogin_pwd"]`,
		`#passwordInput`,
		`input[type="password"]`,
	}

	for time.Now().Before(deadline) {
		frames := append([]playwright.Frame{page.MainFrame()}, page.Frames()...)
		seen := map[playwright.Frame]bool{}
		for _, fr := range frames {
			if fr == nil || seen[fr] {
				continue
			}
			seen[fr] = true

			var pwdLoc playwright.Locator
			for _, ps := range pwdSelectors {
				loc := fr.Locator(ps).First()
				if vis, _ := loc.IsVisible(); vis {
					pwdLoc = loc
					break
				}
			}
			if pwdLoc == nil {
				for _, ts := range tabSelectors {
					tloc := fr.Locator(ts).First()
					if vis, _ := tloc.IsVisible(); vis {
						_ = tloc.Click()
						time.Sleep(500 * time.Millisecond)
						break
					}
				}
				for _, ps := range pwdSelectors {
					loc := fr.Locator(ps).First()
					if vis, _ := loc.IsVisible(); vis {
						pwdLoc = loc
						break
					}
				}
			}
			if pwdLoc == nil {
				continue
			}
			for _, us := range userSelectors {
				loc := fr.Locator(us).First()
				if vis, _ := loc.IsVisible(); vis {
					return loc, pwdLoc, fr
				}
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	return nil, nil, nil
}

type huaweiBlockerSnapshot struct {
	URL            string
	Text           string
	ErrorText      string
	DialogText     string
	HasPwdInput    bool
	HasSmsInput    bool
	HasSendCodeBtn bool
	HasSlider      bool
}

func stripLoginTabPhrases(s string) string {
	repl := strings.NewReplacer(
		"短信验证码登录", "",
		"手机验证码登录", "",
		"验证码登录", "",
		"短信登录", "",
		"切换短信登录", "",
		"使用短信验证码", "",
		"SMS verification code login", "",
		"SMS login", "",
		"Verification code login", "",
	)
	return repl.Replace(s)
}

func classifyHuaweiLoginBlocker(snap huaweiBlockerSnapshot) *ChromeAutoLoginResult {
	errLow := strings.ToLower(strings.TrimSpace(snap.ErrorText))
	dlgClean := stripLoginTabPhrases(snap.DialogText)
	dlgLow := strings.ToLower(strings.TrimSpace(dlgClean))
	txtClean := stripLoginTabPhrases(snap.Text)
	txtLow := strings.ToLower(strings.TrimSpace(txtClean))

	// 1. 账号/密码错误或锁定（优先看错误提示区，再看正文）
	pwdErrKeywords := []string{
		"账号或密码错误", "用户名或密码错误", "用户名密码错误", "密码错误", "密码不正确",
		"账号不存在", "用户不存在", "账号已被锁定", "已锁定", "密码错误次数",
		"incorrect username or password", "invalid username or password", "wrong password", "account locked",
	}
	for _, kw := range pwdErrKeywords {
		if strings.Contains(errLow, kw) || strings.Contains(txtLow, kw) {
			return &ChromeAutoLoginResult{
				OK:          false,
				Stage:       "wrong_password",
				MatchedRule: "wrong_password:" + kw,
				Message:     "账号或密码错误，请核对后重新保存",
			}
		}
	}

	// 2. 滑块/人机安全验证
	if snap.HasSlider {
		return &ChromeAutoLoginResult{
			OK:          false,
			Stage:       "slider_failed",
			MatchedRule: "visible_slider_widget",
			Message:     "触发滑块/安全验证，自动重登无法完成，请手动登录",
		}
	}
	sliderKeywords := []string{
		"拖动下方滑块", "向右滑动", "滑动完成拼图", "拖动滑块完成拼图", "按顺序点击", "请完成安全验证",
	}
	for _, kw := range sliderKeywords {
		if strings.Contains(dlgClean, kw) || strings.Contains(txtClean, kw) {
			return &ChromeAutoLoginResult{
				OK:          false,
				Stage:       "slider_failed",
				MatchedRule: "slider_text:" + kw,
				Message:     "触发滑块/安全验证，自动重登无法完成，请手动登录",
			}
		}
	}

	// 3. 多账号选择页
	multiKeywords := []string{"请选择登录账号", "请选择要登录的账号", "关联了多个账号", "选择登录账号"}
	for _, kw := range multiKeywords {
		if strings.Contains(dlgClean, kw) || strings.Contains(txtClean, kw) {
			return &ChromeAutoLoginResult{
				OK:          false,
				Stage:       "need_manual",
				MatchedRule: "multi_account:" + kw,
				Message:     "同手机号存在多个账号，请填写具体华为账号名或手动登录",
			}
		}
	}

	// 4. 真正的短信/二次验证（严格排除登录页自带的「短信验证码登录」切换 Tab 误杀）
	// 注意：华为云「需要验证您的身份」弹窗会遮罩在原密码表单之上，此时底层 input[type="password"] 依然处于可见状态（HasPwdInput == true）。
	if snap.HasSmsInput {
		return &ChromeAutoLoginResult{
			OK:          false,
			Stage:       "need_sms",
			MatchedRule: "visible_sms_input_after_pwd",
			Message:     "触发短信/二次验证，请手动登录",
		}
	}
	if dlgClean != "" {
		dlg2FA := []string{"短信验证码", "手机验证码", "获取验证码", "二次验证", "身份验证", "安全校验", "安全验证", "邮箱验证码", "verification code"}
		for _, kw := range dlg2FA {
			if strings.Contains(dlgLow, kw) {
				return &ChromeAutoLoginResult{
					OK:          false,
					Stage:       "need_sms",
					MatchedRule: "verify_dialog:" + kw,
					Message:     "触发短信/二次验证，请手动登录",
				}
			}
		}
	}
	modal2FA := []string{
		"需要验证您的身份", "为了您的账号安全，请进行身份验证", "选择其他验证方式",
		"新设备登录验证", "已向您的手机", "identity verification",
	}
	for _, kw := range modal2FA {
		if strings.Contains(txtClean, kw) || strings.Contains(txtLow, strings.ToLower(kw)) {
			return &ChromeAutoLoginResult{
				OK:          false,
				Stage:       "need_sms",
				MatchedRule: "verify_modal_text:" + kw,
				Message:     "触发短信/二次验证，请手动登录",
			}
		}
	}
	if !snap.HasPwdInput {
		if snap.HasSendCodeBtn {
			return &ChromeAutoLoginResult{
				OK:          false,
				Stage:       "need_sms",
				MatchedRule: "send_code_btn_after_pwd",
				Message:     "触发短信/二次验证，请手动登录",
			}
		}
		post2FA := []string{
			"请输入短信验证码", "请输入手机验证码", "已发送验证码", "已向您的手机",
			"二次验证", "登录保护", "身份验证", "新设备登录验证", "安全校验", "邮箱验证码",
		}
		for _, kw := range post2FA {
			if strings.Contains(txtClean, kw) {
				return &ChromeAutoLoginResult{
					OK:          false,
					Stage:       "need_sms",
					MatchedRule: "post_pwd_2fa:" + kw,
					Message:     "触发短信/二次验证，请手动登录",
				}
			}
		}
	}

	return nil
}

func inspectHuaweiLoginBlocker(page playwright.Page) *ChromeAutoLoginResult {
	frames := append([]playwright.Frame{page.MainFrame()}, page.Frames()...)
	seen := map[playwright.Frame]bool{}
	for _, fr := range frames {
		if fr == nil || seen[fr] {
			continue
		}
		seen[fr] = true
		v, err := fr.Evaluate(`() => {
			const isVis = (el) => {
				if (!el) return false;
				const st = window.getComputedStyle(el);
				if (st.display === 'none' || st.visibility === 'hidden' || parseFloat(st.opacity) === 0) return false;
				const r = el.getBoundingClientRect();
				return r.width > 1 && r.height > 1;
			};
			const visAny = (sel) => {
				for (const el of document.querySelectorAll(sel)) {
					if (isVis(el)) return true;
				}
				return false;
			};
			const collectText = (sels) => {
				const out = [];
				for (const sel of sels) {
					for (const el of document.querySelectorAll(sel)) {
						if (!isVis(el)) continue;
						const t = (el.innerText || '').trim();
						if (t) out.push(t);
					}
				}
				return out.join('\n');
			};
			const txt = (document.body?.innerText || '').trim();
			const hasPwdInput = visAny('input[type="password"]');
			let hasSmsInput = false;
			for (const inp of document.querySelectorAll('input')) {
				if (!isVis(inp) || inp.type === 'password' || inp.type === 'hidden' || inp.type === 'checkbox' || inp.type === 'radio') continue;
				const meta = [inp.placeholder, inp.name, inp.id, inp.getAttribute('aria-label'), inp.getAttribute('ht')].filter(Boolean).join(' ');
				if (/验证码|authcode|sms|verifycode|otp|dynamiccode|verification\s*code/i.test(meta)) {
					hasSmsInput = true;
					break;
				}
			}
			let hasSendCodeBtn = false;
			for (const el of document.querySelectorAll('button, a, span, input[type="button"], .hwid-btn')) {
				if (!isVis(el)) continue;
				const t = (el.innerText || el.value || '').trim();
				if (t.length > 0 && t.length <= 14 && /^(获取验证码|发送验证码|重新获取|重新发送|Get code|Send code)$/i.test(t)) {
					hasSendCodeBtn = true;
					break;
				}
			}
			const hasSlider = visAny('.geetest_panel, .geetest_popup_box, .yidun_modal, .yidun_popup, #nc_1_wrapper, .nc-container, #captcha_verify, #hwid-captcha, .hwid-captcha, iframe[src*="captcha"], iframe[src*="slider"]');
			const errorText = collectText(['[role="alert"]', '.error', '.err', '.tip-error', '.form-error', '.hwid-error', '[class*="errMsg"]', '[class*="error-tip"]', '[class*="errorTip"]']);
			const dialogText = collectText(['[role="dialog"]', '.hwid-dialog', '.hwid-modal', '.tiny-modal', '.modal', '.ant-modal', '.el-dialog', '.devui-modal', '[class*="hwid-dialog"]', '[class*="verify-modal"]', '[class*="verifyDialog"]', '[class*="Dialog"]']);
			return { url: location.href, txt, errorText, dialogText, hasPwdInput, hasSmsInput, hasSendCodeBtn, hasSlider };
		}`)
		if err != nil {
			continue
		}
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		snap := huaweiBlockerSnapshot{}
		snap.URL, _ = m["url"].(string)
		snap.Text, _ = m["txt"].(string)
		snap.ErrorText, _ = m["errorText"].(string)
		snap.DialogText, _ = m["dialogText"].(string)
		snap.HasPwdInput, _ = m["hasPwdInput"].(bool)
		snap.HasSmsInput, _ = m["hasSmsInput"].(bool)
		snap.HasSendCodeBtn, _ = m["hasSendCodeBtn"].(bool)
		snap.HasSlider, _ = m["hasSlider"].(bool)
		if res := classifyHuaweiLoginBlocker(snap); res != nil {
			return res
		}
	}
	return nil
}

// LoginHuaweiUser 与 LoginHuawei 相同，但成功时额外返回登录成功的用户名。
// 面板的手动登录用它在响应里回显用户名，便于核对登的是哪个号。
func LoginHuaweiUser(timeoutSec int) (string, error) {
	return LoginHuaweiUserWithPrefill(timeoutSec, "", "")
}

// LoginHuaweiUserWithPrefill 打开可见 Chrome 登录华为云；
// 当调用方提供了账号（及可选密码）时，登录组件就绪后会自动切到对应表单并预填（有密码时自动点击登录），
// 若遇滑块/短信/二次校验则继续保持窗口等待用户手动完成。
func LoginHuaweiUserWithPrefill(timeoutSec int, loginID, password string) (string, error) {
	loginID = strings.TrimSpace(loginID)
	password = strings.TrimSpace(password)
	if err := browser.EnsureDriver(); err != nil {
		return "", err
	}
	pw, err := playwright.Run()
	if err != nil {
		return "", err
	}
	defer pw.Stop()

	profileDir := config.HuaweiProfileDir()
	if err := os.MkdirAll(profileDir, 0o755); err != nil {
		return "", err
	}
	ctx, err := browser.LaunchPersistent(pw, profileDir, false)
	if err != nil {
		return "", err
	}
	defer ctx.Close()
	_ = browser.SeedCookies(ctx, config.CookieFile())

	var page playwright.Page
	if pages := ctx.Pages(); len(pages) > 0 {
		page = pages[0]
	} else {
		page, err = ctx.NewPage()
		if err != nil {
			return "", err
		}
	}
	mainlandSDKFailed := watchHuaweiMainlandSDKFailure(ctx)
	if _, err := page.Goto(huawei.GrowLoginURL, playwright.PageGotoOptions{WaitUntil: playwright.WaitUntilStateDomcontentloaded}); err != nil {
		return "", err
	}
	loginOpenedAt := time.Now()
	switchedIntl := false
	prefilled := false
	autoSubmitted := false
	var autoSubmittedAt time.Time
	wrongPwdHits := 0
	ua := resolveHuaweiUA(page)

	fmt.Println("[*] 浏览器已打开，请在窗口内完成华为云登录（账号密码 / 短信 / 扫码均可）。")
	fmt.Println("[*] 登录成功后会自动保存会话，无需手动关闭窗口。")

	deadline := time.Now().Add(time.Duration(timeoutSec) * time.Second)
	var personal map[string]any
	var capturedSid string
	for i := 0; time.Now().Before(deadline); i++ {
		if page.IsClosed() {
			return "", fmt.Errorf("浏览器窗口被关闭，登录流程中止")
		}
		curURL := page.URL()
		if isHuaweiLoginURL(curURL) {
			// 在登录页等待扫码期间顺手读出 hwid_cas_sid，登录成功后无需再新开标签页读取。
			if capturedSid == "" {
				if sid := readSidFromPage(page); sid != "" {
					capturedSid = sid
				}
			}
			if i%2 == 0 {
				if m := probeGrowUserFromContext(ctx, ua); m != nil {
					personal = m
					break
				}
			}
			// 海外代理/海外服务器访问 id1.cloud.huawei.com 常出现连接重置导致右侧表单空白：
			// 仅在尚未扫码且登录尚未生效时，检测到 id1 失败或 5 秒内未挂载完成才自动切换 site=intl，避免打断/闪现扫码登录。
			if !switchedIntl && !strings.Contains(strings.ToLower(curURL), "site=intl") &&
				(mainlandSDKFailed() || (time.Since(loginOpenedAt) >= 5*time.Second && !isHuaweiLoginSDKReady(page))) {
				if m := probeGrowUserFromContext(ctx, ua); m != nil {
					personal = m
					break
				}
				if !isHuaweiQRInProgress(page) && isHuaweiLoginURL(page.URL()) {
					switchedIntl = true
					fmt.Println("[*] 检测到华为账号国内登录组件（id1）加载受阻，自动切换海外节点（site=intl）…")
					_, _ = page.Goto(huaweiIntlLoginURL(huawei.GrowLoginURL), playwright.PageGotoOptions{
						WaitUntil: playwright.WaitUntilStateDomcontentloaded,
						Timeout:   playwright.Float(45000),
					})
					continue
				}
			}
			// 若用户在弹窗里填写了账号/密码，登录组件就绪后自动填表（有密码时自动点击登录），避免重复手动输入
			if !prefilled && loginID != "" && isHuaweiLoginSDKReady(page) && !isHuaweiQRInProgress(page) {
				if password != "" {
					if userLoc, pwdLoc, formFrame := findHuaweiLoginInputs(page, 2500*time.Millisecond); userLoc != nil && pwdLoc != nil && formFrame != nil {
						prefilled = true
						if _, _, serr := submitHuaweiLoginForm(formFrame, userLoc, pwdLoc, loginID, password); serr == nil {
							autoSubmitted = true
							autoSubmittedAt = time.Now()
							fmt.Println("[*] 已自动填入华为云账号密码并点击登录，如出现滑块或短信验证请在窗口内完成。")
						}
					}
				} else if textutil.LooksLikePhone(loginID) {
					if prefillHuaweiPhoneInput(page, loginID) {
						prefilled = true
						fmt.Println("[*] 已自动填入手机号，可直接获取验证码或扫码登录。")
					}
				} else {
					if userLoc, _, _ := findHuaweiLoginInputs(page, 2500*time.Millisecond); userLoc != nil {
						if err := humanFillInput(userLoc, loginID); err == nil {
							prefilled = true
							fmt.Println("[*] 已自动填入华为云账号，请输入密码或扫码登录。")
						}
					}
				}
			}
			// 自动提交账密后若华为云页面明确提示账号/密码错误或锁定，立即关闭窗口并返回明确错误给面板；
			// 滑块/短信/多账号选择则继续保持窗口等待用户在页面完成。
			if autoSubmitted && time.Since(autoSubmittedAt) >= 1200*time.Millisecond {
				if blocker := inspectHuaweiLoginBlocker(page); blocker != nil && blocker.Stage == "wrong_password" {
					wrongPwdHits++
					if wrongPwdHits >= 2 {
						return "", fmt.Errorf("华为云账号或密码错误，请核对后重试")
					}
				} else {
					wrongPwdHits = 0
				}
			}
			if prefilled && i%3 == 0 {
				_ = tryClickTrustConfirm(page)
			}
		} else {
			if m := probeGrowUserFromContext(ctx, ua); m != nil {
				personal = m
				break
			}
			if m := probeLoginPage(page); m != nil {
				personal = m
				break
			}
		}
		time.Sleep(800 * time.Millisecond)
	}
	if personal == nil {
		return "", fmt.Errorf("超时未检测到登录态")
	}

	username, err := finalizeHuaweiBrowserLogin(ctx, page, ua, capturedSid, personal)
	if err != nil {
		return "", err
	}
	fmt.Printf("[+] 登录成功：%s\n", username)
	fmt.Printf("[+] 会话已保存：%s\n", config.CookieFile())
	return username, nil
}
