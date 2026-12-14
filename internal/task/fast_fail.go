package task

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/playwright-community/playwright-go"

	"cloudgrow/internal/config"
)

const realNameAuthErrorMsg = "当前华为云账号未完成实名认证，AI 开发者空间需先在华为云完成个人实名认证后才能使用"

// detectRealNameAuthPrompt 判断页面正文是否弹出了华为云「请完成实名认证」拦截弹窗。
// 命中后继续傻等工作区 / aishell 永远不会就绪，应立刻终止等待。
func detectRealNameAuthPrompt(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	for _, kw := range []string{
		"请完成实名认证",
		"请先完成实名认证",
		"需要先进行实名认证",
		"完成个人实名认证",
		"通过人脸识别方式完成个人实名认证",
		"实名认证后使用",
	} {
		if strings.Contains(text, kw) {
			return true
		}
	}
	return false
}

// pageShowsRealNameAuth 检查当前页面及其所有 frame 是否出现实名认证拦截弹窗。
func pageShowsRealNameAuth(page playwright.Page) bool {
	if page == nil {
		return false
	}
	if txt, err := page.Locator("body").InnerText(); err == nil && detectRealNameAuthPrompt(txt) {
		return true
	}
	for _, fr := range page.Frames() {
		if txt, err := fr.Locator("body").InnerText(); err == nil && detectRealNameAuthPrompt(txt) {
			return true
		}
	}
	return false
}

// isGitCodeNonRetryableErr 判断 GitCode 错误是否属于前置条件缺失/未绑定/未登录。
// 这类错误重试 3 轮只会白等，必须第一轮立刻结束。
func isGitCodeNonRetryableErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	for _, kw := range []string{
		"未找到 GitCode 会话",
		"缺少 GitCode",
		"未配置 GitCode",
		"未绑定",
		"请先登录 GitCode",
		"先在 Web 控制台先登录 GitCode",
		"先在 Web 控制台登录",
		"会话可能失效",
		"会话已失效",
		"会话过期",
		"会话失效",
	} {
		if strings.Contains(msg, kw) {
			return true
		}
	}
	return false
}

// hasAccountGitCodeCredentials 检查当前账号是否已在 account.json 配置了 GitCode 账密。
func hasAccountGitCodeCredentials() bool {
	acctID := strings.TrimSpace(config.AccountID())
	if acctID == "" {
		return false
	}
	acctFile := filepath.Join(config.Root(), "accounts", acctID, "account.json")
	raw, err := os.ReadFile(acctFile)
	if err != nil {
		return false
	}
	var acc struct {
		GitCodeUser string `json:"gitcode_user"`
		GitCodePass string `json:"gitcode_pass"`
	}
	if err := json.Unmarshal(raw, &acc); err != nil {
		return false
	}
	return strings.TrimSpace(acc.GitCodeUser) != "" && strings.TrimSpace(acc.GitCodePass) != ""
}
