package task

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"cloudgrow/internal/huawei"
)

// 鸿蒙实践中心的 GitCode 绑定（GitCode Star 任务的前置条件）。
//
// 为什么必须走浏览器：
//   GitCode 的 /oauth/authorize 页面是纯 SPA（<div id="app"></div> 里
//   由 JS 渲染授权按钮），用 curl 拿到的 HTML 里没有任何表单或 code。
//   所以只能开真浏览器，载入 GitCode 会话，点「授权」，
//   让它跳到 harmonybp 的 /oauth/gitcode/callback?code=...&state=...
//
// 两个会话缺一不可：
//   - harmonybp 会话（华为云 Cookie）→ 拿 authorize_url、最后提交绑定
//   - gitcode 会话（gitcode_state.json）→ 在 GitCode 侧确认授权
//
// 提交绑定的接口是 POST /api/growth/bindings/gitcode，body 是
// {"code": "...", "state": "..."}（见 OAuthCallbackView 的 y("gitcode", {code, state})）。
// 直接传 username 会 400 git_login_required —— 绑定认的是 OAuth code，
// 不是用户名。

// HarmonyBindResult 绑定结果
type HarmonyBindResult struct {
	OK      bool   `json:"ok"`
	Code    string `json:"code,omitempty"`
	State   string `json:"state,omitempty"`
	Status  string `json:"status"`
	Err     string `json:"error,omitempty"`
	GitName string `json:"git_name,omitempty"`
}

// HarmonyBindStatus 查询鸿蒙开发实践中心（harmonybp）的 GitCode 绑定状态。
func HarmonyBindStatus(sess *huawei.Session) (bool, string, error) {
	return HarmonyBindStatusTimeout(sess, 0)
}

// HarmonyBindStatusTimeout 使用自定义超时查询鸿蒙开发实践中心 GitCode 绑定状态。
func HarmonyBindStatusTimeout(sess *huawei.Session, timeout time.Duration) (bool, string, error) {
	c, err := newHarmonyClient(sess)
	if err != nil {
		return false, "", err
	}
	if timeout > 0 {
		c.http.Timeout = timeout
	}
	st, raw, err := c.call("/api/growth/bindings", http.MethodGet, nil)
	if err != nil {
		return false, "", fmt.Errorf("查询鸿蒙绑定状态失败: %w", err)
	}
	if st != http.StatusOK {
		return false, "", fmt.Errorf("鸿蒙绑定接口返回 HTTP %d: %s", st, harmonyClip(string(raw)))
	}
	var b struct {
		Bindings []map[string]any `json:"bindings"`
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		return false, "", fmt.Errorf("解析鸿蒙绑定响应失败: %w", err)
	}
	if len(b.Bindings) == 0 {
		return false, "", nil
	}
	gitName := ""
	for _, item := range b.Bindings {
		for _, k := range []string{"git_name", "gitcode_username", "username", "login", "account", "name"} {
			if v, ok := item[k].(string); ok && strings.TrimSpace(v) != "" {
				gitName = strings.TrimSpace(v)
				break
			}
		}
		if gitName != "" {
			break
		}
	}
	return true, gitName, nil
}

// HarmonyBindGitCode 完成 GitCode → 鸿蒙实践中心的 OAuth 绑定。
//
// 步骤：
//  1. 用华为云会话取 authorize_url
//  2. 开浏览器载入 GitCode 会话，访问 authorize_url，点授权
//  3. 拦截跳到 harmonybp/oauth/gitcode/callback 的请求，取出 code/state
//  4. 用华为云会话 POST /api/growth/bindings/gitcode {code, state}
func HarmonyBindGitCode(sess *huawei.Session, stateDir string, headless bool) (map[string]any, error) {
	c, err := newHarmonyClient(sess)
	if err != nil {
		return nil, err
	}

	// 已经绑过就不重复
	if st, raw, err := c.call("/api/growth/bindings", http.MethodGet, nil); err == nil && st == http.StatusOK {
		var b struct {
			Bindings []map[string]any `json:"bindings"`
		}
		if json.Unmarshal(raw, &b) == nil && len(b.Bindings) > 0 {
			return map[string]any{
				"ok":       true,
				"already":  true,
				"bindings": b.Bindings,
				"msg":      "GitCode 已绑定，无需重复",
			}, nil
		}
	}

	// 1. authorize_url
	st, raw, err := c.call("/api/growth/bindings/gitcode/oauth/url", http.MethodGet, nil)
	if err != nil {
		return nil, err
	}
	if st != http.StatusOK {
		return nil, fmt.Errorf("取授权地址 HTTP %d: %s", st, harmonyClip(string(raw)))
	}
	var urlResp struct {
		Configured   bool   `json:"configured"`
		AuthorizeURL string `json:"authorize_url"`
	}
	if err := json.Unmarshal(raw, &urlResp); err != nil {
		return nil, fmt.Errorf("解析授权地址失败: %v", err)
	}
	if urlResp.AuthorizeURL == "" {
		return nil, fmt.Errorf("服务端没给 authorize_url（configured=%v）", urlResp.Configured)
	}

	// 2. 浏览器授权（复用公共 GitCode OAuth 引擎）
	oauthRes, err := runGitCodeOAuthAuthorize(stateDir, urlResp.AuthorizeURL, headless)
	if err != nil {
		return nil, err
	}
	if oauthRes.Code == "" {
		return map[string]any{
			"ok":      false,
			"clicked": oauthRes.Clicked,
			"url":     oauthRes.FinalURL,
			"page":    oauthRes.PageSnippet,
			"msg":     "没拿到 OAuth code：授权按钮可能没点到，或 GitCode 会话已失效",
		}, nil
	}

	// 3. 提交绑定
	st, raw, err = c.call("/api/growth/bindings/gitcode", http.MethodPost,
		map[string]any{"code": oauthRes.Code, "state": oauthRes.State})
	if err != nil {
		return nil, err
	}
	if st != http.StatusOK {
		return map[string]any{
			"ok":     false,
			"status": fmt.Sprintf("HTTP %d", st),
			"detail": harmonyClip(string(raw)),
			"code":   oauthRes.Code,
		}, nil
	}

	var bindResp map[string]any
	_ = json.Unmarshal(raw, &bindResp)
	out := map[string]any{"ok": true, "code": oauthRes.Code, "bind": bindResp}

	// 顺手复查一次 Star 任务状态
	if st2, raw2, err2 := c.call("/api/growth/tasks/gitcode-star", http.MethodGet, nil); err2 == nil && st2 == http.StatusOK {
		var t2 struct {
			Task struct {
				TodayStatus string `json:"today_status"`
				GitBound    bool   `json:"git_bound"`
				GitName     string `json:"git_name"`
			} `json:"task"`
		}
		if json.Unmarshal(raw2, &t2) == nil {
			out["git_bound"] = t2.Task.GitBound
			out["git_name"] = t2.Task.GitName
			out["task_status"] = t2.Task.TodayStatus
		}
	}
	return out, nil
}

// gitcodeStateFileIn 返回指定账号 state 目录下的 GitCode 会话文件。
func gitcodeStateFileIn(stateDir string) string {
	return stateDir + "/gitcode_state.json"
}
