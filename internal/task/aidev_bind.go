package task

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"cloudgrow/internal/huawei"
)

func formatAidevCallErr(prefix string, err error) error {
	var ne net.Error
	low := strings.ToLower(err.Error())
	if (errors.As(err, &ne) && ne.Timeout()) || strings.Contains(low, "deadline exceeded") || strings.Contains(low, "timeout") {
		return fmt.Errorf("%s：AI 云原生官网接口响应超时（官方服务暂时繁忙，请稍后重试）", prefix)
	}
	return fmt.Errorf("%s: %w", prefix, err)
}

func formatAidevStatusErr(prefix string, st int, raw []byte) error {
	if st == http.StatusBadGateway || st == http.StatusServiceUnavailable || st == http.StatusGatewayTimeout {
		return fmt.Errorf("%s HTTP %d（AI 云原生官网服务端暂时繁忙，属官方波动，请稍后重试）", prefix, st)
	}
	return fmt.Errorf("%s HTTP %d: %s", prefix, st, harmonyClip(string(raw)))
}

func (c *aidevClient) accessToken() (string, error) {
	// Session bootstrap is safe to repeat, unlike OAuth callback submission.
	// Retry transient gateway failures once, with a bounded per-request timeout.
	var st int
	var raw []byte
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		st, raw, err = c.call("/api/v1/auth/huawei/eui-session", http.MethodPost, map[string]any{})
		var ne net.Error
		retryable := (err != nil && errors.As(err, &ne) && (ne.Timeout() || ne.Temporary())) ||
			(err == nil && (st == http.StatusBadGateway || st == http.StatusServiceUnavailable || st == http.StatusGatewayTimeout))
		if !retryable || attempt == 1 {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if err != nil {
		return "", formatAidevCallErr("建立 AI 云原生会话失败", err)
	}
	if st < 200 || st >= 300 {
		return "", formatAidevStatusErr("AI 云原生会话接口返回", st, raw)
	}
	var resp struct {
		Data struct {
			AccessToken string `json:"access_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", fmt.Errorf("解析 AI 云原生会话失败: %w", err)
	}
	tok := strings.TrimSpace(resp.Data.AccessToken)
	if tok == "" {
		return "", fmt.Errorf("AI 云原生接口未返回 access_token（请检查华为云登录状态）")
	}
	return tok, nil
}

func (c *aidevClient) callBearer(path, method, bearer string, body any) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = strings.NewReader(string(raw))
	}
	req, err := http.NewRequest(method, aidevBase+path, rd)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("User-Agent", c.ua)
	req.Header.Set("Cookie", c.cookie)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", aidevBase+"/")
	req.Header.Set("Origin", aidevBase)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	return resp.StatusCode, raw, err
}

// AidevBindStatus 查询 AI 云原生实践中心（aidevbp）的 GitCode 绑定状态。
func AidevBindStatus(sess *huawei.Session) (bool, string, error) {
	return AidevBindStatusTimeout(sess, 0)
}

// AidevBindStatusTimeout 使用自定义超时查询 AI 云原生实践中心 GitCode 绑定状态。
func AidevBindStatusTimeout(sess *huawei.Session, timeout time.Duration) (bool, string, error) {
	c, err := newAidevClient(sess)
	if err != nil {
		return false, "", err
	}
	if timeout > 0 {
		c.http.Timeout = timeout
	}
	tok, err := c.accessToken()
	if err != nil {
		return false, "", err
	}
	return c.bindingStatus(tok)
}

// bindingStatus reuses the current session token within one operation.
func (c *aidevClient) bindingStatus(tok string) (bool, string, error) {
	st, raw, err := c.callBearer("/api/v1/growth/gitcode/binding", http.MethodGet, tok, nil)
	if err != nil {
		return false, "", formatAidevCallErr("查询 AI 云原生绑定状态失败", err)
	}
	if st != http.StatusOK {
		return false, "", formatAidevStatusErr("AI 云原生绑定接口返回", st, raw)
	}
	var resp struct {
		Bound   bool `json:"bound"`
		Binding struct {
			GitCodeUsername string `json:"gitcode_username"`
		} `json:"binding"`
		Data struct {
			Bound   bool `json:"bound"`
			Binding struct {
				GitCodeUsername string `json:"gitcode_username"`
			} `json:"binding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return false, "", fmt.Errorf("解析 AI 云原生绑定状态失败: %w", err)
	}
	bound := resp.Data.Bound || resp.Bound
	gitUser := strings.TrimSpace(resp.Data.Binding.GitCodeUsername)
	if gitUser == "" {
		gitUser = strings.TrimSpace(resp.Binding.GitCodeUsername)
	}
	return bound, gitUser, nil
}

// AidevBindGitCode 通过 GitCode OAuth 自动完成 AI 云原生实践中心（aidevbp）的绑定。
func AidevBindGitCode(sess *huawei.Session, stateDir string, headless bool) (map[string]any, error) {
	c, err := newAidevClient(sess)
	if err != nil {
		return nil, err
	}
	tok, err := c.accessToken()
	if err != nil {
		return nil, err
	}

	bound, gitUser, berr := c.bindingStatus(tok)
	if berr != nil {
		return nil, fmt.Errorf("绑定前核对失败，未发起重复授权: %w", berr)
	}
	if bound {
		return map[string]any{
			"ok":       true,
			"already":  true,
			"git_user": gitUser,
			"msg":      "AI 云原生实践中心已绑定，无需重复",
		}, nil
	}

	st, raw, err := c.callBearer("/api/v1/growth/gitcode/authorize", http.MethodPost, tok, map[string]any{})
	if err != nil {
		return nil, formatAidevCallErr("获取 AI 云原生授权地址失败", err)
	}
	if st < 200 || st >= 300 {
		return nil, formatAidevStatusErr("获取 AI 云原生授权地址", st, raw)
	}
	var authResp struct {
		AuthorizeURL string `json:"authorize_url"`
		Data         struct {
			AuthorizeURL string `json:"authorize_url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &authResp); err != nil {
		return nil, fmt.Errorf("解析 AI 云原生授权地址失败: %w", err)
	}
	authURL := strings.TrimSpace(authResp.Data.AuthorizeURL)
	if authURL == "" {
		authURL = strings.TrimSpace(authResp.AuthorizeURL)
	}
	if authURL == "" {
		return nil, fmt.Errorf("AI 云原生接口未返回 authorize_url")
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
			"msg":     "未拿到 GitCode OAuth code（请检查 GitCode 登录态或是否在远程桌面需要确认）",
		}, nil
	}

	st, raw, err = c.callBearer("/api/v1/growth/gitcode/callback", http.MethodPost, tok, map[string]any{
		"code":  oauthRes.Code,
		"state": oauthRes.State,
	})
	if err != nil {
		return nil, formatAidevCallErr("提交 AI 云原生绑定回调失败", err)
	}
	if st < 200 || st >= 300 {
		return nil, formatAidevStatusErr("提交 AI 云原生绑定失败", st, raw)
	}

	bound, gitUser, berr = c.bindingStatus(tok)
	if berr != nil {
		return map[string]any{
			"ok":  false,
			"msg": "OAuth 回调已提交，但状态复核失败（不代表未绑定，请先刷新查询）：" + berr.Error(),
		}, nil
	}
	if !bound {
		return map[string]any{
			"ok":  false,
			"msg": "OAuth 回调已提交，但服务端尚未确认绑定生效，请稍后重新查询",
		}, nil
	}
	return map[string]any{
		"ok":       true,
		"git_user": gitUser,
		"msg":      "AI 云原生实践中心 GitCode OAuth 绑定成功",
	}, nil
}
