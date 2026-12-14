package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// ServerChan Turbo SendKeys are case-sensitive. Never log the key or request URL.
type serverChanConfig struct {
	Enabled bool   `json:"enabled"`
	SendKey string `json:"sendkey,omitempty"`
	Channel string `json:"channel,omitempty"`
	NoIP    bool   `json:"noip,omitempty"`
}

var serverChanKeyRE = regexp.MustCompile(`^SCT[A-Za-z0-9_-]+$`)

func serverChanURL(key string) (string, error) {
	key = strings.TrimSpace(key)
	if !serverChanKeyRE.MatchString(key) {
		return "", fmt.Errorf("Server酱 SendKey 格式无效，请填写 SCT 开头的 Turbo 密钥（不支持 Max/SC3 密钥）")
	}
	return "https://sctapi.ftqq.com/" + key + ".send", nil
}
func (c *pushPlusConfig) serverChanConfigured() bool {
	return c != nil && c.ServerChan != nil && strings.TrimSpace(c.ServerChan.SendKey) != ""
}
func (c *pushPlusConfig) serverChanOn() bool { return c.serverChanConfigured() && c.ServerChan.Enabled }
func serverChanPublicConfig(c *pushPlusConfig) map[string]any {
	out := map[string]any{"enabled": false, "configured": false, "has_sendkey": false, "sendkey_masked": "", "channel": "", "noip": false}
	if c != nil && c.ServerChan != nil {
		out["enabled"] = c.ServerChan.Enabled
		out["configured"] = c.serverChanConfigured()
		out["has_sendkey"] = c.serverChanConfigured()
		out["sendkey_masked"] = maskToken(c.ServerChan.SendKey)
		out["channel"] = c.ServerChan.Channel
		out["noip"] = c.ServerChan.NoIP
	}
	return out
}
func sendServerChan(cfg *serverChanConfig, title, content string) error {
	if cfg == nil {
		return fmt.Errorf("请先配置 Server酱 SendKey")
	}
	endpoint, err := serverChanURL(cfg.SendKey)
	if err != nil {
		return err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = "CloudGrow 通知"
	}
	// Server酱 titles are short headings; keep the body intact as Markdown.
	if r := []rune(title); len(r) > 32 {
		title = string(r[:32])
	}
	payload := map[string]any{"title": title, "desp": markdownNotification(title, content)}
	if ch := strings.TrimSpace(cfg.Channel); ch != "" {
		payload["channel"] = ch
	}
	if cfg.NoIP {
		payload["noip"] = 1
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("Server酱 消息编码失败")
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("Server酱 请求构造失败")
	}
	req.Header.Set("Content-Type", "application/json;charset=utf-8")
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("Server酱 请求失败（网络或超时）")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("读取 Server酱 响应失败")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Server酱 返回 HTTP %d", resp.StatusCode)
	}
	var result struct {
		Code *int `json:"code"`
	}
	if json.Unmarshal(raw, &result) != nil || result.Code == nil {
		return fmt.Errorf("Server酱 响应格式异常")
	}
	if *result.Code != 0 {
		return fmt.Errorf("Server酱 推送失败（code=%d，请检查 SendKey、额度和接收端）", *result.Code)
	}
	return nil
}
