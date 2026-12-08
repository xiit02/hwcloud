package task

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"cloudgrow/internal/huawei"
)

// AI 办公实践中心的行为上报走它自己的 JSONP 登录接口和埋点接口，
// 与 devdata 那套成长中心接口是两个不同的后端。
const (
	hohBase        = "https://hands-on-agent.developer.huaweicloud.com"
	hohLoginPath   = "/api/islogin?callback=checklogin"
	hohClickPath   = "/api/track/aishell_click"
	hohVisitPath   = "/api/track/visit"
	hohBindingPath = "/api/binding/status?hw_account_name="
)

type hohUser struct {
	Username string `json:"username"`
	DomainID string `json:"domainId"`
	UserID   string `json:"userId"`
}

// hohRequestTimeout 用会话 cookie 打实践中心接口，支持自定义只读查询超时。
func hohRequestTimeout(session *huawei.Session, method, path string, payload any, timeout time.Duration) ([]byte, error) {
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, hohBase+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", session.UserAgent())
	req.Header.Set("Referer", hohBase+"/")
	req.Header.Set("Origin", hohBase)
	req.Header.Set("Accept", "*/*")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	cli := session.HTTPClient()
	if timeout > 0 {
		copied := *cli
		copied.Timeout = timeout
		cli = &copied
	}
	resp, err := cli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("实践中心接口返回 HTTP %d: %s", resp.StatusCode, clipBody(data))
	}
	return data, nil
}

// hohRequest 用会话 cookie 打实践中心接口。
func hohRequest(session *huawei.Session, method, path string, payload any) ([]byte, error) {
	return hohRequestTimeout(session, method, path, payload, 0)
}

func hohLoginTimeout(session *huawei.Session, timeout time.Duration) (*hohUser, error) {
	data, err := hohRequestTimeout(session, http.MethodGet, hohLoginPath, nil, timeout)
	if err != nil {
		return nil, err
	}
	text := string(data)
	start := strings.Index(text, "(")
	end := strings.LastIndex(text, ")")
	if start < 0 || end <= start {
		return nil, fmt.Errorf("登录态解析失败: %s", clipBody(data))
	}
	var u hohUser
	if err := json.Unmarshal([]byte(text[start+1:end]), &u); err != nil {
		return nil, fmt.Errorf("登录态 JSON 解析失败: %w", err)
	}
	if u.Username == "" {
		return nil, fmt.Errorf("实践中心未登录，请确认 cookie 含 .huaweicloud.com 域")
	}
	return &u, nil
}

// hohLogin 读 JSONP 里的登录信息。
func hohLogin(session *huawei.Session) (*hohUser, error) {
	return hohLoginTimeout(session, 0)
}

func hohStatusWithSession(session *huawei.Session, force bool) (map[string]any, error) {
	return hohStatusWithSessionTimeout(session, force, 0)
}

func hohStatusWithSessionTimeout(session *huawei.Session, force bool, timeout time.Duration) (map[string]any, error) {
	u, err := hohLoginTimeout(session, timeout)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"username":  u.Username,
		"domain_id": u.DomainID,
		"user_id":   u.UserID,
		"bound":     false,
	}
	q := url.Values{}
	q.Set("hw_account_name", u.Username)
	if u.DomainID != "" {
		q.Set("hw_domain_id", u.DomainID)
	}
	if force {
		q.Set("force", "1")
	}
	data, err := hohRequestTimeout(session, http.MethodGet, "/api/binding/status?"+q.Encode(), nil, timeout)
	if err != nil {
		return nil, fmt.Errorf("查询 Agent 实践中心绑定状态失败: %w", err)
	}
	var bind map[string]any
	if err := json.Unmarshal(data, &bind); err != nil {
		return nil, fmt.Errorf("解析 Agent 实践中心绑定状态失败: %w", err)
	}
	if b, ok := bind["bound"].(bool); ok {
		out["bound"] = b
	}
	out["binding"] = bind["binding"]
	return out, nil
}

// HohStatusForSessionTimeout 使用显式账号会话与超时限制查询 Agent 实践中心绑定状态。
func HohStatusForSessionTimeout(session *huawei.Session, timeout time.Duration) (map[string]any, error) {
	if session == nil {
		return nil, fmt.Errorf("会话为空")
	}
	return hohStatusWithSessionTimeout(session, false, timeout)
}

// HohStatusForSession 使用显式账号会话查询 Agent 实践中心（hands-on-agent）的 GitCode 绑定状态。
func HohStatusForSession(session *huawei.Session) (map[string]any, error) {
	return HohStatusForSessionTimeout(session, 0)
}

// HohStatus 返回 Agent 实践中心的账号与 GitCode 绑定状态。
func HohStatus() (map[string]any, error) {
	session, err := huawei.New("")
	if err != nil {
		return nil, err
	}
	return hohStatusWithSession(session, false)
}

func hohOAuthAuthorizeURL(session *huawei.Session, u *hohUser) (string, error) {
	q := url.Values{}
	q.Set("hw_account_name", u.Username)
	if u.DomainID != "" {
		q.Set("hw_domain_id", u.DomainID)
	}
	if u.UserID != "" {
		q.Set("hw_user_id", u.UserID)
	}
	startURL := hohBase + "/oauth/gitcode/authorize?" + q.Encode()
	req, err := http.NewRequest(http.MethodGet, startURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", session.UserAgent())
	req.Header.Set("Referer", hohBase+"/")

	baseCli := session.HTTPClient()
	cli := &http.Client{
		Jar:     baseCli.Jar,
		Timeout: 20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := cli.Do(req)
	if err != nil {
		return "", fmt.Errorf("获取 Agent 实践中心授权链接失败: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))

	if loc := strings.TrimSpace(resp.Header.Get("Location")); loc != "" {
		if strings.HasPrefix(loc, "/") {
			loc = hohBase + loc
		}
		return loc, nil
	}
	if resp.StatusCode == http.StatusOK {
		var j struct {
			AuthorizeURL string `json:"authorize_url"`
		}
		if json.Unmarshal(raw, &j) == nil && strings.TrimSpace(j.AuthorizeURL) != "" {
			return strings.TrimSpace(j.AuthorizeURL), nil
		}
	}
	return "", fmt.Errorf("Agent 实践中心授权入口返回 HTTP %d: %s", resp.StatusCode, clipBody(raw))
}

// HohBindGitCodeOAuth 通过新版 GitCode OAuth (/oauth/gitcode/authorize) 完成 Agent 实践中心绑定。
// 原 POST /api/binding/create 已于服务端停用并返回 HTTP 410 (binding_create_disabled)。
func HohBindGitCodeOAuth(session *huawei.Session, stateDir string, headless bool) (map[string]any, error) {
	if session == nil {
		return nil, fmt.Errorf("华为云会话为空")
	}
	u, err := hohLogin(session)
	if err != nil {
		return nil, err
	}
	if st, err := hohStatusWithSession(session, true); err == nil {
		if bound, _ := st["bound"].(bool); bound {
			return map[string]any{
				"ok":       true,
				"already":  true,
				"bound":    true,
				"binding":  st["binding"],
				"username": u.Username,
				"msg":      "Agent 实践中心已绑定，无需重复",
			}, nil
		}
	}

	authURL, err := hohOAuthAuthorizeURL(session, u)
	if err != nil {
		return nil, err
	}

	oauthRes, err := runGitCodeOAuthAuthorize(stateDir, authURL, headless)
	if err != nil {
		return nil, err
	}
	if oauthRes.Code == "" {
		return map[string]any{
			"ok":      false,
			"clicked": oauthRes.Clicked,
			"url":     oauthRes.FinalURL,
			"page":    oauthRes.PageSnippet,
			"msg":     "未拿到 GitCode OAuth code（请确认 GitCode 登录态有效或在远程桌面完成授权确认）",
		}, nil
	}

	// 检查浏览器命中回调后服务端是否已完成绑定；若尚未生效则携带华为云 Cookie 补打回调一次。
	st, stErr := hohStatusWithSession(session, true)
	if stErr == nil {
		if bound, _ := st["bound"].(bool); bound {
			return map[string]any{
				"ok":       true,
				"bound":    true,
				"binding":  st["binding"],
				"username": u.Username,
				"msg":      "Agent 实践中心 GitCode OAuth 绑定成功",
			}, nil
		}
	}
	if oauthRes.CallbackPath != "" {
		_, _ = hohRequest(session, http.MethodGet, oauthRes.CallbackPath, nil)
		st, stErr = hohStatusWithSession(session, true)
		if stErr == nil {
			if bound, _ := st["bound"].(bool); bound {
				return map[string]any{
					"ok":       true,
					"bound":    true,
					"binding":  st["binding"],
					"username": u.Username,
					"msg":      "Agent 实践中心 GitCode OAuth 绑定成功",
				}, nil
			}
		}
	}
	return map[string]any{
		"ok":    false,
		"bound": false,
		"msg":   "OAuth 授权回调已完成，但 Agent 实践中心暂未返回已绑定状态，请稍后刷新重试",
	}, nil
}

// HohTaskStatus 返回实践中心的账号绑定事实（GitHub / GitCode 是否已绑定）。
//
// 2026-11-23 修正（重要）：这里原来靠正则匹配卡片里的「已完成」文字，
// 但实测那是**静态模板**，不是真实状态：
//   - CSS `.task-status { display: none }` 默认全隐藏；
//   - 前端 renderTask() 明确写 `card.classList.remove('task-done')`，
//     注释是「始终不限制、不锁定、不计数」。
// 也就是说页面 HTML 里所有卡片都硬编码着「已完成」，服务端从不渲染状态。
// 旧实现因此对每个账号都返回 taskGrapeStar=true / taskStar=true /
// taskIssue=true —— 全假阳性，会让上层把没做的任务当成已完成而跳过。
//
// 现在只报**能够证实的**状态：GitHub 绑定态走 /api/github/status，
// GitCode 绑定态走 /api/binding/status；任务完成与否以成长中心
// /user/tasks 的 is_finish 为准（由激励服务异步结算）。
func HohTaskStatus() (map[string]bool, error) {
	session, err := huawei.New("")
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	if gh, err := hohGitHubStatus(session); err == nil {
		out["githubBound"] = gh.HasGitHub
	}
	if b, err := hohBindingStatus(session); err == nil {
		out["gitcodeBound"] = b.GitCodeBound
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("实践中心状态不可用（绑定接口均失败）")
	}
	return out, nil
}
func TrackDevSpace() (map[string]any, error) {
	session, err := huawei.New("")
	if err != nil {
		return nil, err
	}
	u, err := hohLogin(session)
	if err != nil {
		return nil, err
	}
	payload := map[string]string{
		"hw_account_name": u.Username,
		"hw_domain_id":    u.DomainID,
	}
	out := map[string]any{"account": u.Username}
	for name, path := range map[string]string{"click": hohClickPath, "visit": hohVisitPath} {
		data, err := hohRequest(session, http.MethodPost, path, payload)
		if err != nil {
			out[name] = "err: " + err.Error()
			continue
		}
		out[name] = strings.TrimSpace(string(data))
	}
	return out, nil
}
