package task

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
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

	out := &gitCodeOAuthResult{}
	page.On("request", func(r playwright.Request) {
		u := r.URL()
		if !strings.Contains(u, "/oauth/gitcode/callback") {
			return
		}
		if c, st, pq := extractOAuthCallbackParams(u); c != "" || out.CallbackPath == "" {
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
	})

	if _, err := page.Goto(authorizeURL, playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateDomcontentloaded,
		Timeout:   playwright.Float(60000),
	}); err != nil {
		return nil, fmt.Errorf("打开 GitCode 授权页失败: %w", err)
	}

	// Wait briefly for SPA/redirect settlement; bail early if redirected to GitCode login page.
	for i := 0; i < 12; i++ {
		u := page.URL()
		if strings.Contains(u, "/oauth/gitcode/callback") {
			if c, st, pq := extractOAuthCallbackParams(u); c != "" {
				out.Code = c
				if st != "" {
					out.State = st
				}
				out.CallbackPath = pq
			}
		}
		if out.Code != "" {
			break
		}
		if strings.Contains(strings.ToLower(u), "gitcode.com/login") {
			return nil, errGitCodeOAuthNeedLogin
		}
		page.WaitForTimeout(500)
	}

	if out.Code == "" {
		// Poll briefly for SPA authorize button to render and click it.
		for wait := 0; wait < 10 && out.Code == "" && !out.Clicked; wait++ {
			if strings.Contains(strings.ToLower(page.URL()), "gitcode.com/login") {
				return nil, errGitCodeOAuthNeedLogin
			}
			for _, label := range []string{"同意授权", "确认授权", "授权并登录", "授权", "Authorize", "允许"} {
				for _, sel := range []string{
					`button:has-text("%s")`,
					`.btn:has-text("%s")`,
					`a:has-text("%s")`,
				} {
					loc := page.Locator(fmt.Sprintf(sel, label))
					if n, _ := loc.Count(); n == 0 {
						continue
					}
					if vis, _ := loc.First().IsVisible(); !vis {
						continue
					}
					if err := loc.First().Click(playwright.LocatorClickOptions{
						Timeout: playwright.Float(6000),
					}); err == nil {
						out.Clicked = true
						fmt.Printf("[*] 点击 GitCode OAuth 授权按钮：%s\n", label)
						break
					}
				}
				if out.Clicked {
					break
				}
			}
			if !out.Clicked {
				page.WaitForTimeout(800)
			}
		}
	}

	deadline := time.Now().Add(35 * time.Second)
	for time.Now().Before(deadline) {
		u := page.URL()
		if strings.Contains(u, "/oauth/gitcode/callback") {
			if c, st, pq := extractOAuthCallbackParams(u); c != "" {
				out.Code = c
				if st != "" {
					out.State = st
				}
				out.CallbackPath = pq
			}
		}
		if out.Code != "" {
			// Give callback page 1.5s to finish server/XHR handoff if it runs in browser.
			page.WaitForTimeout(1500)
			break
		}
		if strings.Contains(strings.ToLower(u), "gitcode.com/login") {
			return nil, errGitCodeOAuthNeedLogin
		}
		page.WaitForTimeout(800)
	}

	out.FinalURL = page.URL()
	if out.State == "" {
		if _, fallbackState, _ := extractOAuthCallbackParams(authorizeURL); fallbackState != "" {
			out.State = fallbackState
		}
	}
	if out.Code == "" {
		body, _ := page.Locator("body").InnerText()
		out.PageSnippet = harmonyClip(body)
	}
	return out, nil
}
