package task

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"cloudgrow/internal/fsutil"
	"cloudgrow/internal/huawei"
)

type developerRefreshGate struct {
	mu      sync.Mutex
	at      time.Time
	lastTry time.Time
	lastErr error
}

var developerRefreshGates sync.Map

// PreparePracticeSession refreshes the shared developer EUI identity independently
// from Grow's koocdp_sid. Parallel site checks share one refresh per account.
func PreparePracticeSession(stateDir string) (*huawei.Session, error) {
	key := filepath.Clean(stateDir)
	value, _ := developerRefreshGates.LoadOrStore(key, &developerRefreshGate{})
	gate := value.(*developerRefreshGate)
	gate.mu.Lock()
	defer gate.mu.Unlock()
	sess, err := huawei.NewForAccount(stateDir)
	if err != nil {
		return nil, err
	}
	if !gate.at.IsZero() && time.Since(gate.at) < 5*time.Minute {
		return sess, nil
	}
	if gate.lastErr != nil && time.Since(gate.lastTry) < 5*time.Second {
		return nil, gate.lastErr
	}
	gate.lastTry = time.Now()
	gate.lastErr = refreshDeveloperSession(sess)
	if gate.lastErr != nil {
		return nil, gate.lastErr
	}
	gate.at = time.Now()
	return sess, nil
}

func refreshDeveloperSession(sess *huawei.Session) error {
	cli := *sess.HTTPClient()
	base := cli.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	capture := &cookieCaptureTransport{base: base}
	cli.Transport = capture
	cli.Timeout = 15 * time.Second
	req, err := http.NewRequest(http.MethodGet, authCASDeveloperURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", sess.UserAgent())
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	resp, err := cli.Do(req)
	if err != nil {
		return fmt.Errorf("开发者站身份续期请求失败: %w", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<18))
	resp.Body.Close()
	if resp.Request == nil || resp.Request.URL == nil {
		return fmt.Errorf("开发者站续期未返回有效跳转目标")
	}
	if resp.StatusCode != http.StatusOK || resp.Request.URL.Hostname() != "developer.huaweicloud.com" {
		return fmt.Errorf("开发者站身份未完成续期（HTTP %d，仍停留在 %s）；成长中心会话与开发者身份相互独立", resp.StatusCode, resp.Request.URL.Hostname())
	}
	// Persist only server-issued cookies; never extend local expiry or copy cookies
	// to another domain. Do not write an unverified login-page response to disk.
	captured := capture.Cookies()
	refreshed := false
	for _, item := range captured {
		if item.cookie.Name == "_fr_ssid" && item.cookie.Value != "" && item.cookie.MaxAge >= 0 {
			refreshed = true
		}
	}
	devCookieHdr := sess.CookieHeaderForURL(aidevBase + "/")
	hasValidIdentity := refreshed ||
		strings.Contains(devCookieHdr, "_fr_ssid=") ||
		(strings.TrimSpace(resp.Request.URL.Query().Get("ticket")) != "" &&
			(strings.Contains(devCookieHdr, "cbc-sid=") || strings.Contains(devCookieHdr, "SID=")))
	if !hasValidIdentity {
		return fmt.Errorf("开发者站未返回有效身份凭据，请通过浏览器恢复开发者站登录；不会据此注销华为云账号")
	}
	if len(captured) == 0 {
		return nil
	}
	blob, err := os.ReadFile(sess.CookieFile)
	if err != nil {
		return err
	}
	var raw []storedCookie
	if err = json.Unmarshal(blob, &raw); err != nil {
		return err
	}
	merged := mergeCapturedCookies(raw, captured)
	data, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(sess.CookieFile, data, 0o600)
}
