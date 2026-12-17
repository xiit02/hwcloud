package task

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/playwright-community/playwright-go"
)

var gitcodeWAFEventIDRe = regexp.MustCompile(`(?i)event\s*id\s*[:：]\s*([a-z0-9._-]+)`)

// formatGitCodeWAFError 判断 GitCode 响应/页面是否命中华为云 WAF 418 风控拦截。
// 命中时返回明确可读的错误提示（含 Event ID），避免继续干等超时或误报「页面改版」。
func formatGitCodeWAFError(status int, title, bodyText string) error {
	lowTitle := strings.ToLower(strings.TrimSpace(title))
	lowBody := strings.ToLower(bodyText)

	blocked := status == 418 ||
		strings.Contains(lowTitle, "access is blocked") ||
		strings.Contains(lowTitle, "访问被拒绝") ||
		strings.Contains(lowBody, "your request has been intercepted") ||
		strings.Contains(lowBody, "configure related parameters on the waf console") ||
		strings.Contains(lowBody, "请求已被拦截") ||
		(strings.Contains(lowBody, "418") && strings.Contains(lowBody, "event id"))
	if !blocked {
		return nil
	}

	eventPart := ""
	if m := gitcodeWAFEventIDRe.FindStringSubmatch(bodyText); len(m) >= 2 && m[1] != "" {
		eventPart = "，Event ID: " + m[1]
	}
	return fmt.Errorf("GitCode 被华为云 WAF 风控拦截（HTTP 418%s）：通常因当前云服务器/机房 IP 或代理节点触发风控，请尝试更换网络出口或关闭代理后重试", eventPart)
}

// checkGitCodeWAFBlock 在 page.Goto 后做零开销快速检测：仅当 HTTP 状态为 418 时再等 DOM 就绪并提取 Event ID。
func checkGitCodeWAFBlock(resp playwright.Response, page playwright.Page) error {
	if resp == nil || resp.Status() != 418 {
		return nil
	}
	if page != nil && !page.IsClosed() {
		_ = page.WaitForLoadState(playwright.PageWaitForLoadStateOptions{
			State:   playwright.LoadStateDomcontentloaded,
			Timeout: playwright.Float(3000),
		})
	}
	title, body := readPageTitleAndBodyHead(page)
	return formatGitCodeWAFError(418, title, body)
}

// checkGitCodeWAFBlockPage 在页面元素查找失败时兜底检测是否已跳转到 WAF 拦截页。
func checkGitCodeWAFBlockPage(page playwright.Page) error {
	title, body := readPageTitleAndBodyHead(page)
	return formatGitCodeWAFError(0, title, body)
}

func readPageTitleAndBodyHead(page playwright.Page) (string, string) {
	if page == nil || page.IsClosed() {
		return "", ""
	}
	title, _ := page.Title()
	body := ""
	if v, err := page.Evaluate(`() => (document.body && document.body.innerText ? document.body.innerText : '').slice(0, 1200)`); err == nil {
		if s, ok := v.(string); ok {
			body = s
		}
	}
	return title, body
}
