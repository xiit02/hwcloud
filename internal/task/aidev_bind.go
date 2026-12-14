package task

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"cloudgrow/internal/huawei"
)

type aidevCachedToken struct {
	token     string
	expiresAt time.Time
}

type aidevTokenSlot struct {
	mu     sync.Mutex
	cached aidevCachedToken
}

var aidevTokenCache sync.Map

func aidevCookieCacheKey(cookie string) string {
	sum := sha256.Sum256([]byte(aidevEndpointBase + "\n" + strings.TrimSpace(cookie)))
	return hex.EncodeToString(sum[:])
}

func parseJWTExpiry(tok string) time.Time {
	parts := strings.Split(strings.TrimSpace(tok), ".")
	if len(parts) < 2 {
		return time.Time{}
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(raw, &claims) != nil || claims.Exp <= 0 {
		return time.Time{}
	}
	return time.Unix(claims.Exp, 0)
}

func aidevSlotForCookie(cookie string) *aidevTokenSlot {
	key := aidevCookieCacheKey(cookie)
	v, _ := aidevTokenCache.LoadOrStore(key, &aidevTokenSlot{})
	return v.(*aidevTokenSlot)
}

// WarmAidevSession 在后台预热开发者站身份与 AI 云原生会话 token（1 小时有效），
// 让用户打开三站绑定弹窗或点 OAuth 绑定时无需干等 20+ 秒的 eui-session。
func WarmAidevSession(stateDir string) {
	if strings.TrimSpace(stateDir) == "" {
		return
	}
	sess, err := PreparePracticeSession(stateDir)
	if err != nil || sess == nil {
		return
	}
	c, err := newAidevClient(sess)
	if err != nil {
		return
	}
	c.http.Timeout = 40 * time.Second
	_, _ = c.accessToken()
}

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
	return c.accessTokenMode(false)
}

func (c *aidevClient) accessTokenForce() (string, error) {
	return c.accessTokenMode(true)
}

func (c *aidevClient) accessTokenMode(forceRefresh bool) (string, error) {
	slot := aidevSlotForCookie(c.cookie)
	slot.mu.Lock()
	defer slot.mu.Unlock()

	now := time.Now()
	if !forceRefresh && slot.cached.token != "" && now.Before(slot.cached.expiresAt) {
		return slot.cached.token, nil
	}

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
	exp := parseJWTExpiry(tok)
	if exp.IsZero() {
		exp = time.Now().Add(45 * time.Minute)
	} else {
		exp = exp.Add(-5 * time.Minute)
	}
	if exp.After(time.Now()) {
		slot.cached = aidevCachedToken{token: tok, expiresAt: exp}
	}
	return tok, nil
}

var aidevRetryDelay = 1500 * time.Millisecond

func aidevIsRetryableCall(st int, err error, retry401 bool) bool {
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && (ne.Timeout() || ne.Temporary()) {
			return true
		}
		low := strings.ToLower(err.Error())
		return strings.Contains(low, "timeout") || strings.Contains(low, "deadline exceeded")
	}
	if st == http.StatusBadGateway || st == http.StatusServiceUnavailable || st == http.StatusGatewayTimeout {
		return true
	}
	return retry401 && st == http.StatusUnauthorized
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
	req, err := http.NewRequest(method, aidevEndpointBase+path, rd)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("User-Agent", c.ua)
	req.Header.Set("Cookie", c.cookie)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", aidevEndpointBase+"/")
	req.Header.Set("Origin", aidevEndpointBase)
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

// callBearerResilient retries transient 5xx/timeout and post-eui-session 401
// (aidevbp occasionally rejects a freshly issued JWT for 1-2s due to replica/cache lag).
func (c *aidevClient) callBearerResilient(path, method, tok string, body any) (int, []byte, string, error) {
	activeTok := tok
	var st int
	var raw []byte
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		st, raw, err = c.callBearer(path, method, activeTok, body)
		if !aidevIsRetryableCall(st, err, true) || attempt == 2 {
			return st, raw, activeTok, err
		}
		if aidevRetryDelay > 0 {
			time.Sleep(aidevRetryDelay)
		}
		// 第 2 次仍返回 401 时，强制刷新 eui-session 换新 token 再试一次
		if err == nil && st == http.StatusUnauthorized && attempt == 1 {
			if freshTok, terr := c.accessTokenForce(); terr == nil && freshTok != "" {
				activeTok = freshTok
				if aidevRetryDelay > 0 {
					time.Sleep(aidevRetryDelay / 2)
				}
			}
		}
	}
	return st, raw, activeTok, err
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
	bound, gitUser, _, err := c.bindingStatusWithToken(tok)
	return bound, gitUser, err
}

// bindingStatus reuses the current session token within one operation.
func (c *aidevClient) bindingStatus(tok string) (bool, string, error) {
	bound, gitUser, _, err := c.bindingStatusWithToken(tok)
	return bound, gitUser, err
}

func (c *aidevClient) bindingStatusWithToken(tok string) (bool, string, string, error) {
	st, raw, activeTok, err := c.callBearerResilient("/api/v1/growth/gitcode/binding", http.MethodGet, tok, nil)
	if err != nil {
		return false, "", activeTok, formatAidevCallErr("查询 AI 云原生绑定状态失败", err)
	}
	if st != http.StatusOK {
		return false, "", activeTok, formatAidevStatusErr("AI 云原生绑定接口返回", st, raw)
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
		return false, "", activeTok, fmt.Errorf("解析 AI 云原生绑定状态失败: %w", err)
	}
	bound := resp.Data.Bound || resp.Bound
	gitUser := strings.TrimSpace(resp.Data.Binding.GitCodeUsername)
	if gitUser == "" {
		gitUser = strings.TrimSpace(resp.Binding.GitCodeUsername)
	}
	return bound, gitUser, activeTok, nil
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

	bound, gitUser, tok, berr := c.bindingStatusWithToken(tok)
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

	st, raw, tok, err := c.callBearerResilient("/api/v1/growth/gitcode/authorize", http.MethodPost, tok, map[string]any{})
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

	st, raw, tok, err = c.callBearerResilient("/api/v1/growth/gitcode/callback", http.MethodPost, tok, map[string]any{
		"code":  oauthRes.Code,
		"state": oauthRes.State,
	})
	if err != nil {
		return nil, formatAidevCallErr("提交 AI 云原生绑定回调失败", err)
	}
	if st < 200 || st >= 300 {
		return nil, formatAidevStatusErr("提交 AI 云原生绑定失败", st, raw)
	}

	bound, gitUser, _, berr = c.bindingStatusWithToken(tok)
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
