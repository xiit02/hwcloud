package task

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/playwright-community/playwright-go"

	"cloudgrow/internal/browser"
)

// errGitCodeOAuthNeedLogin indicates the stored GitCode session is missing or redirected to login.
var errGitCodeOAuthNeedLogin = errors.New("GitCode 会话缺失或已失效，需要重新登录 GitCode")

type gitCodeOAuthResult struct {
	Code         string
	State        string
	CallbackPath string
	Clicked      bool
	FinalURL     string
	PageSnippet  string
}

func IsGitCodeOAuthNeedLogin(err error) bool {
	return errors.Is(err, errGitCodeOAuthNeedLogin)
}

func extractOAuthCallbackParams(rawURL string) (code, state, pathAndQuery string) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", "", ""
	}
	q := u.Query()
	code = q.Get("code")
	state = q.Get("state")
	pathAndQuery = u.EscapedPath()
	if u.RawQuery != "" {
		pathAndQuery += "?" + u.RawQuery
	}
	return code, state, pathAndQuery
}

func isGitCodeOAuthLoginURL(rawURL string) bool {
	low := strings.ToLower(strings.TrimSpace(rawURL))
	return strings.Contains(low, "gitcode.com/login") || strings.Contains(low, "atomgit.com/login")
}

func isRetryableOAuthNavErr(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	for _, kw := range []string{
		"err_connection_closed",
		"err_connection_reset",
		"err_connection_timed_out",
		"err_timed_out",
		"err_empty_response",
		"err_http2_protocol_error",
		"err_socket_not_connected",
		"err_aborted",
		"timeout",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// runGitCodeOAuthAuthorize opens GitCode's OAuth authorize URL using the account's saved
// gitcode_state.json, automatically clicks authorize if prompted, and captures the callback code/state.
func runGitCodeOAuthAuthorize(stateDir, authorizeURL string, headless bool) (*gitCodeOAuthResult, error) {
	gcState := gitcodeStateFileIn(stateDir)
	if _, err := os.Stat(gcState); err != nil {
		return nil, fmt.Errorf("%w（未找到 %s）", errGitCodeOAuthNeedLogin, gcState)
	}
	if err := browser.EnsureDriver(); err != nil {
		return nil, err
	}
	pw, err := playwright.Run()
	if err != nil {
		return nil, err
	}
	defer pw.Stop()

	br, ctx, err := browser.NewStorageContext(pw, gcState, headless)
	if err != nil {
		return nil, err
	}
	defer br.Close()
	defer ctx.Close()

	page, err := ctx.NewPage()
	if err != nil {
		return nil, err
	}

	var mu sync.Mutex
	out := &gitCodeOAuthResult{}
	recordCallback := func(u string) {
		if !strings.Contains(u, "/oauth/gitcode/callback") {
			return
		}
		c, st, pq := extractOAuthCallbackParams(u)
		mu.Lock()
		defer mu.Unlock()
		if c != "" || out.CallbackPath == "" {
			if c != "" {
				out.Code = c
			}
			if st != "" {
				out.State = st
			}
			if pq != "" {
				out.CallbackPath = pq
			}
		}
	}
	hasCode := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return out.Code != ""
	}
	page.On("request", func(r playwright.Request) {
		recordCallback(r.URL())
	})

	var gotoResp playwright.Response
	var gotoErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 2 * time.Second)
		}
		gotoResp, gotoErr = page.Goto(authorizeURL, playwright.PageGotoOptions{
			WaitUntil: playwright.WaitUntilStateDomcontentloaded,
			Timeout:   playwright.Float(60000),
		})
		if gotoErr == nil || hasCode() {
			gotoErr = nil
			break
		}
		if !isRetryableOAuthNavErr(gotoErr) {
			break
		}
	}
	if gotoErr != nil {
		return nil, fmt.Errorf("打开 GitCode 授权页失败: %w", gotoErr)
	}
	if !hasCode() {
		if wafErr := checkGitCodeWAFBlock(gotoResp, page); wafErr != nil {
			return nil, wafErr
		}
	}

	// 统一快轮询：不再先盲等 6 秒再找按钮；按钮一渲染就立刻点击，拿到 code 后立刻收尾。
	tryClickAuthorizeJS := `() => {
		const labels = ['同意授权', '确认授权', '授权并登录', '授权', 'Authorize', '允许'];
		const nodes = document.querySelectorAll('button, a, .btn, [role="button"], input[type="submit"]');
		for (const label of labels) {
			for (const el of nodes) {
				if (el.disabled) continue;
				const st = window.getComputedStyle(el);
				if (st.display === 'none' || st.visibility === 'hidden' || parseFloat(st.opacity) === 0) continue;
				const r = el.getBoundingClientRect();
				if (r.width < 20 || r.height < 14) continue;
				const txt = (el.innerText || el.value || '').trim();
				if (!txt) continue;
				if (txt === label || (txt.length <= 16 && txt.includes(label))) {
					el.scrollIntoView({block: 'center'});
					el.click();
					return label;
				}
			}
		}
		return '';
	}`

	deadline := time.Now().Add(35 * time.Second)
	for time.Now().Before(deadline) {
		u := page.URL()
		recordCallback(u)
		if hasCode() {
			// 短暂留 300ms 让浏览器完成收尾即可，业务方会自行 POST callback
			page.WaitForTimeout(300)
			break
		}
		if isGitCodeOAuthLoginURL(u) {
			return nil, errGitCodeOAuthNeedLogin
		}
		if !out.Clicked {
			if v, err := page.Evaluate(tryClickAuthorizeJS); err == nil {
				if label, _ := v.(string); label != "" {
					out.Clicked = true
					fmt.Printf("[*] 点击 GitCode OAuth 授权按钮：%s\n", label)
				}
			}
		}
		page.WaitForTimeout(250)
	}

	finalURL := page.URL()
	mu.Lock()
	out.FinalURL = finalURL
	if out.State == "" {
		if _, fallbackState, _ := extractOAuthCallbackParams(authorizeURL); fallbackState != "" {
			out.State = fallbackState
		}
	}
	missingCode := out.Code == ""
	mu.Unlock()
	if missingCode {
		body, _ := page.Locator("body").InnerText()
		mu.Lock()
		out.PageSnippet = harmonyClip(body)
		mu.Unlock()
	}
	return out, nil
}
