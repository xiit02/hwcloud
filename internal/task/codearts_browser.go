package task

import (
	"encoding/json"
	"fmt"
	"net/url"
	"time"

	"github.com/playwright-community/playwright-go"

	"cloudgrow/internal/browser"
	"cloudgrow/internal/huawei"
)

func newCodeArtsBrowserClient(sess *huawei.Session) (*codeArtsClient, error) {
	if err := browser.EnsureDriver(); err != nil {
		return nil, fmt.Errorf("码道浏览器组件不可用: %w", err)
	}
	pw, err := playwright.Run()
	if err != nil {
		return nil, fmt.Errorf("启动码道浏览器组件失败: %w", err)
	}
	br, ctx, err := browser.NewStorageContextUA(pw, sess.CookieFile, true, sess.UserAgent())
	if err != nil {
		_ = pw.Stop()
		return nil, fmt.Errorf("创建码道独立会话失败: %w", err)
	}
	closeBrowser := func() {
		_ = ctx.Close()
		_ = br.Close()
		_ = pw.Stop()
	}
	ready := false
	defer func() {
		if !ready {
			closeBrowser()
		}
	}()
	page, err := ctx.NewPage()
	if err != nil {
		return nil, fmt.Errorf("打开码道页面失败: %w", err)
	}
	fmt.Printf("[码道] 普通 HTTP 会话不可用，正在通过当前账号浏览器会话登录码道…\n")
	if _, err := page.Goto(codeArtsPortal+"/", playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateDomcontentloaded,
		Timeout:   playwright.Float(45000),
	}); err != nil {
		return nil, fmt.Errorf("码道登录页面加载失败")
	}
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		if codeArtsPageOrigin(page) {
			probe, probeErr := page.Evaluate(`async () => {
				const controller = new AbortController();
				const timer = setTimeout(() => controller.abort(), 5000);
				try {
					const key = window.cftk_cookie_key_cf2 || window.app_cookie_prefix || 'devclouddevuibjtcftk';
					const cookie = document.cookie.split(';').map(s => s.trim()).find(s => s.startsWith(key + '='));
					if (!cookie || !cookie.slice(key.length + 1)) return false;
					const response = await fetch('/portal/rest/me', {
						headers: {'x-requested-with': 'XMLHttpRequest', 'cftk': decodeURIComponent(cookie.slice(key.length + 1))},
						credentials: 'same-origin', redirect: 'error', signal: controller.signal
					});
					if (!response.ok || response.headers.has('hw-ajax-redirect')) return false;
					const me = await response.json();
					return Boolean(me && me.id);
				} catch { return false; }
				finally { clearTimeout(timer); }
			}`)
			if probeErr == nil && probe == true {
				ready = true
				return &codeArtsClient{
					browserCall: func(method, path string, payload any, result any) error {
						return codeArtsBrowserCall(page, method, path, payload, result)
					},
					close: closeBrowser,
				}, nil
			}
		}
		if page.IsClosed() {
			break
		}
		time.Sleep(time.Second)
	}
	return nil, fmt.Errorf("码道独立登录未完成：请先在本程序重新登录该华为云账号，并确认该账号已在码道官网完成首次开通；外部浏览器登录不会同步到本程序")
}

func codeArtsPageOrigin(page playwright.Page) bool {
	u, err := url.Parse(page.URL())
	return err == nil && u.Scheme == "https" && u.Host == "codearts.huaweicloud.com" && u.User == nil
}

func codeArtsBrowserCall(page playwright.Page, method, path string, payload any, result any) error {
	if !codeArtsPageOrigin(page) {
		return fmt.Errorf("%w：浏览器已离开码道页面", errCodeArtsSession)
	}
	value, err := page.Evaluate(`async ({method, path, payload}) => {
		const controller = new AbortController();
		const timer = setTimeout(() => controller.abort(), 25000);
		try {
			const headers = {'accept': 'application/json', 'x-requested-with': 'XMLHttpRequest', 'language': 'zh-cn', 'x-language': 'zh-cn'};
			const key = window.cftk_cookie_key_cf2 || window.app_cookie_prefix || 'devclouddevuibjtcftk';
			const cookie = document.cookie.split(';').map(s => s.trim()).find(s => s.startsWith(key + '='));
			if (!cookie) return {sessionError: true};
			headers.cftk = decodeURIComponent(cookie.slice(key.length + 1));
			if (payload !== null) headers['content-type'] = 'application/json';
			const response = await fetch('/portal' + path, {
				method, headers, credentials: 'same-origin', redirect: 'error', signal: controller.signal,
				...(payload === null ? {} : {body: JSON.stringify(payload)})
			});
			if (response.headers.has('hw-ajax-redirect') || response.status === 401 || response.status === 403) return {sessionError: true};
			if (response.status !== 200) return {status: response.status};
			const body = await response.text();
			if (body.length > 2097152) return {error: '码道接口响应过大'};
			return {status: response.status, body};
		} catch { return {error: '码道页面内请求失败或超时，未自动重试，请核对官网状态'}; }
		finally { clearTimeout(timer); }
	}`, map[string]any{"method": method, "path": path, "payload": payload})
	if err != nil {
		return fmt.Errorf("码道页面内请求中断，未自动重试，请核对官网状态")
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("码道浏览器响应无法解析")
	}
	var response struct {
		Status       int    `json:"status"`
		Body         string `json:"body"`
		SessionError bool   `json:"sessionError"`
		Error        string `json:"error"`
	}
	if err := json.Unmarshal(encoded, &response); err != nil {
		return fmt.Errorf("码道浏览器响应格式异常")
	}
	if response.SessionError {
		return errCodeArtsSession
	}
	if response.Error != "" {
		return fmt.Errorf("%s", response.Error)
	}
	if response.Status != 200 {
		return fmt.Errorf("码道接口返回 HTTP %d", response.Status)
	}
	var envelope struct {
		Code *int            `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(response.Body), &envelope); err != nil || envelope.Code == nil {
		return fmt.Errorf("码道页面内接口未返回有效业务状态")
	}
	if *envelope.Code != 0 {
		return fmt.Errorf("码道接口未成功（业务码 %d）", *envelope.Code)
	}
	if result == nil {
		return nil
	}
	if len(envelope.Data) == 0 || string(envelope.Data) == "null" {
		return fmt.Errorf("码道接口响应缺少结果，无法确认状态")
	}
	if err := json.Unmarshal(envelope.Data, result); err != nil {
		return fmt.Errorf("码道接口结果格式无法识别")
	}
	return nil
}
