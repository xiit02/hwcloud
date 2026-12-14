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
	"sync"
	"time"

	"github.com/playwright-community/playwright-go"

	"cloudgrow/internal/browser"
	"cloudgrow/internal/config"
	"cloudgrow/internal/fsutil"
	"cloudgrow/internal/huawei"
)

const (
	authIsLoginURL      = "https://auth.huaweicloud.com/authui/isLogin"
	authCASGrowURL      = "https://auth.huaweicloud.com/authui/login?service=https%3A%2F%2Fgrow.developer.huaweicloud.com&locale=zh-cn"
	authCASConsoleURL   = "https://auth.huaweicloud.com/authui/login?service=https%3A%2F%2Fconsole.huaweicloud.com%2Fconsole%2F&locale=zh-cn"
	authCASDeveloperURL = "https://auth.huaweicloud.com/authui/login?service=https%3A%2F%2Fdeveloper.huaweicloud.com%2F&locale=zh-cn"
	devIsLoginURL       = "https://devdata.huaweicloud.com/index/islogin?callback=checklogin"
)

func huaweiSession() (*huawei.Session, error) {
	return huawei.New("")
}

func SessionAlive() (bool, error) {
	if gs, err := huawei.NewGrowSession(); err == nil {
		if _, uerr := gs.UserInfo(); uerr == nil {
			return true, nil
		}
	}
	sess, err := huaweiSession()
	if err != nil {
		return false, err
	}
	info, err := sess.CheckLogin()
	if err != nil {
		return false, err
	}
	return info != nil, nil
}

func EnsureSession() error {
	if alive, _ := SessionAlive(); alive {
		return nil
	}
	if _, err := refreshByToken(); err == nil {
		if alive, _ := SessionAlive(); alive {
			return nil
		}
	}
	if _, err := KeepAlive(true, 0); err == nil {
		if alive, _ := SessionAlive(); alive {
			return nil
		}
	}
	return fmt.Errorf("会话已失效且无法自动恢复，需要在面板点一次「手动登录」")
}

type KeepAliveResult struct {
	Before    string `json:"before"`
	After     string `json:"after"`
	Refreshed bool   `json:"refreshed"`
	SSOAlive  bool   `json:"sso_alive,omitempty"`
	SSOCode   int    `json:"sso_code,omitempty"`
	Username  string `json:"username,omitempty"`
	Message   string `json:"message,omitempty"`
}

func KeepAlive(headless bool, minRemain float64) (*KeepAliveResult, error) {
	return KeepAliveActive(headless, false, minRemain)
}

// KeepAliveActive 支持强制主动续期（即使当前 koocdp_sid 仍有效，也主动触活 auth.huaweicloud.com 防止 SSO 空闲超时）。
func KeepAliveActive(headless bool, forceRefresh bool, minRemain float64) (*KeepAliveResult, error) {
	res := &KeepAliveResult{}

	alive, _ := SessionAlive()
	remain := remainingHours()
	res.Before = "expired"
	if alive {
		res.Before = "alive"
		if !forceRefresh && (minRemain <= 0 || remain > minRemain) {
			res.After = "alive"
			res.Message = "会话有效，无需刷新"
			res.Username = readGrowOrLegacyUsername()
			return res, nil
		}
	}

	// 1. 主动纯协议触活 & 续期：走真实 CAS /authui/login（成长中心 + 控制台）并无损捕获服务端 Set-Cookie
	ssoCode, err := refreshByToken()
	res.SSOCode = ssoCode
	res.SSOAlive = ssoCode == 201
	if err == nil {
		if nowAlive, _ := SessionAlive(); nowAlive {
			res.After = "alive"
			res.Refreshed = true
			res.Username = readGrowOrLegacyUsername()
			if res.SSOAlive {
				res.Message = fmt.Sprintf("已主动触活 SSO（auth=%d）与控制台/成长中心会话", ssoCode)
				return res, nil
			}
			// /user/info 仍活着但 authui/isLogin 不是 201，继续拉无头浏览器同步/检查一次
		}
	}

	// 2. 浏览器持久化 profile 续期 / 恢复（使用真实 Chrome Profile）
	return keepAliveByBrowser(res, headless)
}

// KeepAliveBrowser 直接使用持久化 Chrome Profile 执行一次真实浏览器 SSO + 控制台续期。
// 供后台保活周期性（如每 30~40 分钟）主动调用，抢在华为云 60 分钟默认空闲超时前真正重置服务端倒计时。
func KeepAliveBrowser(headless bool) (*KeepAliveResult, error) {
	res := &KeepAliveResult{Before: "alive"}
	if alive, _ := SessionAlive(); !alive {
		res.Before = "expired"
	}
	return keepAliveByBrowser(res, headless)
}

func readGrowOrLegacyUsername() string {
	if gs, err := huawei.NewGrowSession(); err == nil {
		if u, uerr := gs.UserInfo(); uerr == nil && u != nil {
			if s := strings.TrimSpace(u.DomainName); s != "" {
				return s
			}
			if s := strings.TrimSpace(u.IAMName); s != "" {
				return s
			}
		}
	}
	if sess, err := huaweiSession(); err == nil && sess.Username != "" {
		return sess.Username
	}
	return ""
}

func keepAliveByBrowser(res *KeepAliveResult, headless bool) (*KeepAliveResult, error) {
	profileDir := config.HuaweiProfileDir()
	hadProfile := profileDirExists()
	if err := os.MkdirAll(profileDir, 0o755); err != nil {
		return nil, err
	}
	if err := browser.EnsureDriver(); err != nil {
		return nil, err
	}
	pw, err := playwright.Run()
	if err != nil {
		return nil, err
	}
	defer pw.Stop()

	ctx, err := browser.LaunchPersistent(pw, profileDir, headless)
	if err != nil {
		return nil, err
	}
	defer ctx.Close()

	// 仅在首次创建空白 Profile 时才预注入 cookies.json，避免用可能过期的 cookies.json 覆盖 Chrome 持久化 Profile 里更新鲜的真实会话。
	seeded := false
	if !hadProfile {
		_ = browser.SeedCookies(ctx, config.CookieFile())
		seeded = true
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

	// 走真实 CAS /authui/login?service=grow（服务端校验 SSOTGC 并签发 ST 票据 302 回 grow）
	if _, err := page.Goto(authCASGrowURL, playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateDomcontentloaded,
		Timeout:   playwright.Float(60000),
	}); err != nil {
		return nil, err
	}

	ua := config.UserAgent()
	if v, err := page.Evaluate("navigator.userAgent"); err == nil {
		if s, ok := v.(string); ok && s != "" {
			ua = s
		}
	}

	waitLoggedIn := func(rounds int) map[string]any {
		for i := 0; i < rounds; i++ {
			u := page.URL()
			if strings.Contains(u, "grow.developer.huaweicloud.com") {
				if m := probeLoginPage(page); m != nil {
					return m
				}
			}
			if m := probeGrowUserFromContext(ctx, ua); m != nil && !strings.Contains(u, "auth.huaweicloud.com") {
				return m
			}
			time.Sleep(2 * time.Second)
		}
		return nil
	}

	personal := waitLoggedIn(8)

	// 若原生 Profile 落在了登录页且还没尝试注入 cookies.json，补注入一次再试
	if personal == nil && !seeded && strings.Contains(page.URL(), "auth.huaweicloud.com") {
		if _, statErr := os.Stat(config.CookieFile()); statErr == nil {
			_ = browser.SeedCookies(ctx, config.CookieFile())
			seeded = true
			if _, gerr := page.Goto(authCASGrowURL, playwright.PageGotoOptions{
				WaitUntil: playwright.WaitUntilStateDomcontentloaded,
				Timeout:   playwright.Float(45000),
			}); gerr == nil {
				personal = waitLoggedIn(6)
			}
		}
	}

	// 顺便看一眼当前页是否在 auth.huaweicloud.com（诊断 code）
	if personal == nil && strings.Contains(page.URL(), "auth.huaweicloud.com") {
		code := 0
		if v, err := page.Evaluate(`async () => { try { const r = await fetch('/authui/isLogin', {credentials:'include'}); const j = await r.json(); return j.code || 0; } catch(e) { return -1; } }`); err == nil {
			if f, ok := v.(float64); ok {
				code = int(f)
			}
		}
		// 万一刚刚保活前成长中心会话还活着，再复检一遍 context cookies
		if m := probeGrowUserFromContext(ctx, ua); m != nil {
			res.After = "alive"
			res.Refreshed = false
			res.SSOAlive = false
			res.SSOCode = code
			res.Message = fmt.Sprintf("成长中心会话仍有效，但 SSO(authui) 已过期(code=%d)，建议在华为云 IAM 安全设置将会话超时调至 24 小时", code)
			return res, nil
		}
		res.After = "expired"
		res.SSOCode = code
		res.Message = fmt.Sprintf("SSO 会话已失效(auth code=%d)，需要人工登录一次", code)
		return res, nil
	}

	if personal == nil {
		if !strings.Contains(page.URL(), "grow.developer.huaweicloud.com") {
			_, _ = page.Goto(huawei.GrowBase, playwright.PageGotoOptions{
				WaitUntil: playwright.WaitUntilStateDomcontentloaded,
				Timeout:   playwright.Float(60000),
			})
			time.Sleep(4 * time.Second)
		}
		for i := 0; i < 5; i++ {
			if m := probeLoginPage(page); m != nil {
				personal = m
				break
			}
			if m := probeGrowUserFromContext(ctx, ua); m != nil {
				personal = m
				break
			}
			time.Sleep(2 * time.Second)
		}
	}

	if personal == nil {
		res.After = "expired"
		res.Message = "profile 也无法恢复登录态，需要人工登录一次"
		return res, nil
	}

	// 顺带在真实浏览器里访问一次华为云控制台 CAS 入口，触发 IAM 控制台官方活跃心跳，重置 60 分钟空闲倒计时。
	if cPage, perr := ctx.NewPage(); perr == nil {
		if _, gerr := cPage.Goto(authCASConsoleURL, playwright.PageGotoOptions{
			WaitUntil: playwright.WaitUntilStateDomcontentloaded,
			Timeout:   playwright.Float(20000),
		}); gerr == nil {
			time.Sleep(5 * time.Second)
		}
		_ = cPage.Close()
	}

	// Grow/console sessions are not the developer EUI identity used by practice sites.
	// Refresh its CAS ticket as well before exporting browser cookies.
	if dPage, perr := ctx.NewPage(); perr == nil {
		_, _ = dPage.Goto(authCASDeveloperURL, playwright.PageGotoOptions{
			WaitUntil: playwright.WaitUntilStateDomcontentloaded,
			Timeout:   playwright.Float(20000),
		})
		_ = dPage.Close()
	}

	for _, k := range []string{"domain_name", "iam_name", "memAlias", "memName", "username", "id"} {
		if s, ok := personal[k].(string); ok && strings.TrimSpace(s) != "" {
			res.Username = strings.TrimSpace(s)
			break
		}
	}

	if err := browser.SaveContextCookies(ctx, config.CookieFile()); err != nil {
		return nil, err
	}
	meta := map[string]any{}
	if data, err := os.ReadFile(config.MetaFile()); err == nil {
		_ = json.Unmarshal(data, &meta)
	}
	meta["user_agent"] = ua
	meta["login_at"] = time.Now().Format("2006-01-02 15:04:05")
	meta["refreshed_by"] = "keepalive-browser"
	if data, err := json.MarshalIndent(meta, "", "  "); err == nil {
		_ = fsutil.WriteFileAtomic(config.MetaFile(), data, 0o600)
	}

	res.After = "alive"
	res.Refreshed = true
	res.SSOAlive = true
	res.SSOCode = 201
	res.Message = "已通过浏览器 profile 刷新 SSO、控制台与成长中心会话"
	return res, nil
}

var keepaliveCookies = map[string]bool{
	"_fr_ssid": true, "SessionID": true, "HWWAFSESID": true, "HWWAFSESTIME": true,
	"cbc-sid": true, "cf": true, "csrf-eco": true, "_frid": true, "vk": true, "ua": true,
	"HW_viewts_id1_cloud_huawei_com_auth_huaweicloud_com": true,
}

func authExpiry() (time.Time, string, bool) {
	return authExpiryIn(config.CookieFile())
}

func authExpiryIn(cookieFile string) (time.Time, string, bool) {
	data, err := os.ReadFile(cookieFile)
	if err != nil {
		return time.Time{}, "", false
	}
	var list []struct {
		Name    string  `json:"name"`
		Expires float64 `json:"expires"`
	}
	if json.Unmarshal(data, &list) != nil {
		return time.Time{}, "", false
	}
	for _, c := range list {
		if strings.HasPrefix(c.Name, "HW_refts_") && c.Expires > 0 {
			return time.Unix(int64(c.Expires), 0), c.Name, true
		}
	}
	var latest float64
	var latestName string
	for _, c := range list {
		if c.Expires <= 0 || keepaliveCookies[c.Name] {
			continue
		}
		if c.Expires > latest {
			latest = c.Expires
			latestName = c.Name
		}
	}
	if latest > 0 {
		return time.Unix(int64(latest), 0), latestName, true
	}
	return time.Time{}, "", false
}

func remainingHours() float64 {
	t, _, ok := authExpiry()
	if !ok {
		return 0
	}
	return time.Until(t).Hours()
}

type storedCookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Expires  float64 `json:"expires"`
	HttpOnly bool    `json:"httpOnly,omitempty"`
	Secure   bool    `json:"secure,omitempty"`
	SameSite string  `json:"sameSite,omitempty"`
}

// checkAuthIsLogin 调用 auth.huaweicloud.com/authui/isLogin 续活 authui SSO 并返回响应码（201=已登录）。
func checkAuthIsLogin(client *http.Client, ua string) (bool, int) {
	req, err := http.NewRequest(http.MethodGet, authIsLoginURL, nil)
	if err != nil {
		return false, 0
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept", "application/json, text/javascript, */*; q=0.01")
	req.Header.Set("Referer", "https://auth.huaweicloud.com/authui/login.html")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	resp, err := client.Do(req)
	if err != nil {
		return false, 0
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
	var r struct {
		Result string `json:"result"`
		Code   int    `json:"code"`
		Status string `json:"status"`
	}
	if json.Unmarshal(raw, &r) == nil {
		return r.Result == "islogin" && r.Code == 201, r.Code
	}
	return false, resp.StatusCode
}

type capturedCookie struct {
	reqHost string
	reqPath string
	cookie  *http.Cookie
	at      time.Time
}

// cookieCaptureTransport 拦截所有响应（含 302 重定向中间跳）中的 Set-Cookie，
// 完整保留服务端下发的真实 Domain / Path / Expires / MaxAge / HttpOnly / Secure / SameSite。
type cookieCaptureTransport struct {
	base     http.RoundTripper
	mu       sync.Mutex
	captured []capturedCookie
}

func (t *cookieCaptureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp == nil {
		return resp, err
	}
	if cs := resp.Cookies(); len(cs) > 0 {
		now := time.Now()
		host := strings.ToLower(req.URL.Hostname())
		pth := req.URL.Path
		t.mu.Lock()
		for _, c := range cs {
			t.captured = append(t.captured, capturedCookie{
				reqHost: host,
				reqPath: pth,
				cookie:  c,
				at:      now,
			})
		}
		t.mu.Unlock()
	}
	return resp, nil
}

func (t *cookieCaptureTransport) Cookies() []capturedCookie {
	t.mu.Lock()
	defer t.mu.Unlock()
	cp := make([]capturedCookie, len(t.captured))
	copy(cp, t.captured)
	return cp
}

func defaultCookiePath(reqPath string) string {
	if reqPath == "" || !strings.HasPrefix(reqPath, "/") {
		return "/"
	}
	idx := strings.LastIndex(reqPath, "/")
	if idx <= 0 {
		return "/"
	}
	return reqPath[:idx]
}

func sameSiteString(ss http.SameSite, fallback string) string {
	switch ss {
	case http.SameSiteStrictMode:
		return "Strict"
	case http.SameSiteLaxMode:
		return "Lax"
	case http.SameSiteNoneMode:
		return "None"
	default:
		return fallback
	}
}

func storedCookieKey(name, domain, path string) string {
	if path == "" {
		path = "/"
	}
	return name + "|" + strings.ToLower(domain) + "|" + path
}

// mergeCapturedCookies 将响应里真实捕获到的 Set-Cookie 按精确 (Name, Domain, Path) 合并回原列表。
// 绝不将 .huaweicloud.com 通用 Cookie 错误复制为子域副本，也不会用旧过期时间覆盖服务端新延期的 Expires。
func mergeCapturedCookies(original []storedCookie, captured []capturedCookie) []storedCookie {
	nowUnix := float64(time.Now().Unix())
	byKey := make(map[string]storedCookie, len(original)+len(captured))
	order := make([]string, 0, len(original)+len(captured))

	for _, c := range original {
		if c.Name == "" || c.Domain == "" {
			continue
		}
		if c.Expires > 0 && c.Expires <= nowUnix {
			continue
		}
		if c.Path == "" {
			c.Path = "/"
		}
		k := storedCookieKey(c.Name, c.Domain, c.Path)
		if _, exists := byKey[k]; !exists {
			order = append(order, k)
		}
		byKey[k] = c
	}

	for _, cc := range captured {
		c := cc.cookie
		if c == nil || c.Name == "" {
			continue
		}
		dom := strings.ToLower(strings.TrimSpace(c.Domain))
		if dom != "" {
			if !strings.HasPrefix(dom, ".") {
				dom = "." + dom
			}
		} else {
			dom = cc.reqHost
		}
		if dom == "" {
			continue
		}
		pth := c.Path
		if pth == "" {
			pth = defaultCookiePath(cc.reqPath)
		}
		k := storedCookieKey(c.Name, dom, pth)

		// 服务端明确删除该 Cookie
		if c.MaxAge < 0 || (!c.Expires.IsZero() && c.Expires.Before(cc.at)) {
			delete(byKey, k)
			continue
		}

		prev, hadPrev := byKey[k]
		exp := float64(-1)
		if c.MaxAge > 0 {
			exp = float64(cc.at.Add(time.Duration(c.MaxAge) * time.Second).Unix())
		} else if !c.Expires.IsZero() {
			exp = float64(c.Expires.Unix())
		}

		updated := storedCookie{
			Name:     c.Name,
			Value:    c.Value,
			Domain:   dom,
			Path:     pth,
			Expires:  exp,
			HttpOnly: c.HttpOnly,
			Secure:   c.Secure,
			SameSite: sameSiteString(c.SameSite, prev.SameSite),
		}
		if !hadPrev {
			order = append(order, k)
		}
		byKey[k] = updated
	}

	out := make([]storedCookie, 0, len(byKey))
	for _, k := range order {
		if c, ok := byKey[k]; ok {
			out = append(out, c)
		}
	}
	return out
}

// refreshByToken 主动纯协议触活 auth.huaweicloud.com（SSOTGC）+ 控制台 CAS + 新版成长中心（koocdp_sid），返回 auth isLogin code。
func refreshByToken() (int, error) {
	data, err := os.ReadFile(config.CookieFile())
	if err != nil {
		return 0, err
	}
	var list []storedCookie
	if err := json.Unmarshal(data, &list); err != nil {
		return 0, err
	}
	if len(list) == 0 {
		return 0, fmt.Errorf("cookie 文件为空")
	}

	jar, err := cookiejar.New(nil)
	if err != nil {
		return 0, err
	}
	byDomain := map[string][]*http.Cookie{}
	for _, c := range list {
		if c.Name == "" || c.Domain == "" {
			continue
		}
		host := strings.TrimPrefix(c.Domain, ".")
		p := c.Path
		if p == "" {
			p = "/"
		}
		hc := &http.Cookie{
			Name: c.Name, Value: c.Value, Path: p, Domain: c.Domain,
			Secure: c.Secure, HttpOnly: c.HttpOnly,
		}
		if c.Expires > 0 {
			hc.Expires = time.Unix(int64(c.Expires), 0)
		}
		byDomain[host] = append(byDomain[host], hc)
	}
	for host, cs := range byDomain {
		byPath := map[string][]*http.Cookie{}
		for _, c := range cs {
			byPath[c.Path] = append(byPath[c.Path], c)
		}
		for p, group := range byPath {
			jar.SetCookies(&url.URL{Scheme: "https", Host: host, Path: p}, group)
		}
	}

	ua := config.UserAgent()
	capTransport := &cookieCaptureTransport{
		base: &http.Transport{
			Proxy:           http.ProxyFromEnvironment,
			TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		},
	}
	client := &http.Client{
		Jar:       jar,
		Timeout:   25 * time.Second,
		Transport: capTransport,
	}

	// 1. 先探测 authui SSO 当前状态
	ssoOK, ssoCode := checkAuthIsLogin(client, ua)

	// 2. 如 SSO 有效，走真正的 CAS 换票入口（/authui/login?service=...）同时续活成长中心与华为云控制台！
	targets := []string{}
	if ssoOK {
		targets = append(targets, authCASConsoleURL, authCASGrowURL, authCASDeveloperURL, devIsLoginURL)
	}
	targets = append(targets, huawei.GrowBase)
	for _, targetURL := range targets {
		req, rerr := http.NewRequest(http.MethodGet, targetURL, nil)
		if rerr != nil {
			continue
		}
		req.Header.Set("User-Agent", ua)
		req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
		req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
		if resp, derr := client.Do(req); derr == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<18))
			resp.Body.Close()
		}
	}

	// 3. 复检一次 isLogin 确认换票后 SSO 状态
	if postOK, postCode := checkAuthIsLogin(client, ua); postOK || postCode != 0 {
		ssoCode = postCode
	}

	// 4. 验证新版成长中心 /user/info 是否有效
	req2, err := http.NewRequest(http.MethodGet, huawei.GrowAPIBase+"/user/info", nil)
	if err != nil {
		return ssoCode, err
	}
	req2.Header.Set("User-Agent", ua)
	req2.Header.Set("Accept", "application/json, text/plain, */*")
	req2.Header.Set("Origin", huawei.GrowBase)
	req2.Header.Set("Referer", huawei.GrowBase+"/")
	resp2, err := client.Do(req2)
	if err != nil {
		return ssoCode, err
	}
	raw2, _ := io.ReadAll(io.LimitReader(resp2.Body, 1<<18))
	resp2.Body.Close()
	var env struct {
		Code int `json:"code"`
	}
	if resp2.StatusCode != 200 || json.Unmarshal(raw2, &env) != nil || env.Code != 0 {
		return ssoCode, fmt.Errorf("成长中心会话无效（http=%d, sso=%d）", resp2.StatusCode, ssoCode)
	}

	// 5. 使用捕获到的真实 Set-Cookie 精准合并落盘（绝不污染子域、绝不冻结新过期时间）
	merged := mergeCapturedCookies(list, capTransport.Cookies())
	blob, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		return ssoCode, err
	}
	return ssoCode, fsutil.WriteFileAtomic(config.CookieFile(), blob, 0o600)
}

var cookiePaths = []string{"/", "/authui/", "/UnifiedIDMPortal"}

// saveJarCookies 仅按原 Cookie 各自的 Domain 与 Path 同步最新值，不再跨子域/跨路径污染复制。
func saveJarCookies(jar http.CookieJar, original []storedCookie) error {
	nowUnix := float64(time.Now().Unix())
	out := make([]storedCookie, 0, len(original))
	seen := map[string]bool{}

	for _, oc := range original {
		if oc.Name == "" || oc.Domain == "" {
			continue
		}
		if oc.Expires > 0 && oc.Expires <= nowUnix {
			continue
		}
		p := oc.Path
		if p == "" {
			p = "/"
		}
		k := storedCookieKey(oc.Name, oc.Domain, p)
		if seen[k] {
			continue
		}
		seen[k] = true
		oc.Path = p

		host := strings.TrimPrefix(oc.Domain, ".")
		for _, c := range jar.Cookies(&url.URL{Scheme: "https", Host: host, Path: p}) {
			if c.Name == oc.Name {
				oc.Value = c.Value
				break
			}
		}
		out = append(out, oc)
	}
	blob, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(config.CookieFile(), blob, 0o600)
}

var cookieHosts = []string{
	"grow.developer.huaweicloud.com",
	"grow-dataset.developer.huaweicloud.com",
	"devdata.huaweicloud.com",
	"developer.huaweicloud.com",
	"bbs.huaweicloud.com",
	"id1.cloud.huawei.com",
	"id5.cloud.huawei.com",
	"id7.cloud.huawei.com",
	"auth.huaweicloud.com",
	"console.huaweicloud.com",
	"portal.huaweicloud.com",
	"harmonybp.developer.huaweicloud.com",
	"hands-on-agent.developer.huaweicloud.com",
	"aidevbp.developer.huaweicloud.com",
	"huaweicloud.com",
}

func SessionInfo() (map[string]any, error) {
	if gs, gerr := huawei.NewGrowSession(); gerr == nil {
		if u, uerr := gs.UserInfo(); uerr == nil {
			out := map[string]any{
				"alive":    true,
				"username": u.DomainName,
				"points":   u.TotalPoints,
				"backend":  "grow-new",
			}
			if signed, serr := gs.SignedToday(); serr == nil {
				out["signed"] = signed
			}
			if t, name, ok := authExpiry(); ok {
				out["auth_expiry"] = t.Format("2006-01-02 15:04:05")
				out["auth_cookie"] = name
				out["auth_remaining_hours"] = time.Until(t).Hours()
				out["auth_remaining_days"] = time.Until(t).Hours() / 24
			}
			return out, nil
		}
	}
	sess, err := huaweiSession()
	if err != nil {
		return nil, err
	}
	info, err := sess.CheckLogin()
	if err != nil {
		return nil, err
	}
	out := map[string]any{"alive": info != nil}
	if info == nil {
		return out, nil
	}
	out["username"] = sess.Username
	if t, name, ok := authExpiry(); ok {
		out["auth_expiry"] = t.Format("2006-01-02 15:04:05")
		out["auth_cookie"] = name
		out["auth_remaining_hours"] = time.Until(t).Hours()
		out["auth_remaining_days"] = time.Until(t).Hours() / 24
	}
	return out, nil
}

func SessionInfoFor(dir string) (map[string]any, error) {
	if gs, gerr := huawei.NewGrowSessionForAccount(dir); gerr == nil {
		if u, uerr := gs.UserInfo(); uerr == nil {
			out := map[string]any{
				"alive":    true,
				"username": u.DomainName,
				"points":   u.TotalPoints,
				"backend":  "grow-new",
			}
			if signed, serr := gs.SignedToday(); serr == nil {
				out["signed"] = signed
			}
			if t, name, ok := authExpiryIn(filepath.Join(dir, "cookies.json")); ok {
				out["auth_expiry"] = t.Format("2006-01-02 15:04:05")
				out["auth_cookie"] = name
				out["auth_remaining_hours"] = time.Until(t).Hours()
				out["auth_remaining_days"] = time.Until(t).Hours() / 24
			}
			return out, nil
		}
	}
	sess, err := huawei.NewForAccount(dir)
	if err != nil {
		return nil, err
	}
	info, err := sess.CheckLogin()
	if err != nil {
		return nil, err
	}
	out := map[string]any{"alive": info != nil}
	if info == nil {
		return out, nil
	}
	out["username"] = sess.Username
	cookieFile := filepath.Join(dir, "cookies.json")
	if t, name, ok := authExpiryIn(cookieFile); ok {
		out["auth_expiry"] = t.Format("2006-01-02 15:04:05")
		out["auth_cookie"] = name
		out["auth_remaining_hours"] = time.Until(t).Hours()
		out["auth_remaining_days"] = time.Until(t).Hours() / 24
	}
	return out, nil
}

func profileDirExists() bool {
	st, err := os.Stat(filepath.Join(config.HuaweiProfileDir(), "Default"))
	return err == nil && st.IsDir()
}
