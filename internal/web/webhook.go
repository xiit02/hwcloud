package web

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// webhookConfig configures a generic HTTP Webhook notification target.
// Never log raw URLs, custom header values, or signing secrets.
type webhookConfig struct {
	Enabled      bool   `json:"enabled"`
	URL          string `json:"url,omitempty"`
	Method       string `json:"method,omitempty"`        // "POST" (default) | "GET" | "PUT"
	ContentType  string `json:"content_type,omitempty"`  // "json" (default) | "form" | "text"
	Headers      string `json:"headers,omitempty"`       // JSON object or "Key: Value" lines
	BodyTemplate string `json:"body_template,omitempty"` // Optional custom template supporting {{title}}, {{content}}, {{event}}, {{level}}, {{timestamp}}
	Secret       string `json:"secret,omitempty"`        // Optional HMAC-SHA256 signing secret
}

func normalizeWebhookMethod(raw string) (string, error) {
	m := strings.ToUpper(strings.TrimSpace(raw))
	if m == "" {
		return http.MethodPost, nil
	}
	switch m {
	case http.MethodPost, http.MethodGet, http.MethodPut:
		return m, nil
	default:
		return "", fmt.Errorf("通用 Webhook 请求方式仅支持 POST、GET 或 PUT")
	}
}

func normalizeWebhookContentType(raw string) (string, error) {
	ct := strings.ToLower(strings.TrimSpace(raw))
	if ct == "" {
		return "json", nil
	}
	switch ct {
	case "json", "form", "text":
		return ct, nil
	default:
		return "", fmt.Errorf("通用 Webhook 内容格式仅支持 json、form 或 text")
	}
}

func validateWebhookEndpointURL(raw string) (string, error) {
	uStr := strings.TrimSpace(raw)
	if uStr == "" {
		return "", nil
	}
	if sep := strings.Index(uStr, "://"); sep > 0 {
		authority := uStr[sep+3:]
		if cut := strings.IndexAny(authority, "/?#"); cut >= 0 {
			authority = authority[:cut]
		}
		if strings.ContainsAny(authority, "{}") {
			return "", fmt.Errorf("通用 Webhook 地址格式无效（域名中不可包含模板占位符）")
		}
	}
	// Replace supported placeholders temporarily so URL validation works on template URLs too.
	probe := strings.NewReplacer(
		"{{title}}", "title",
		"{{content}}", "content",
		"{{event}}", "event",
		"{{level}}", "info",
		"{{timestamp}}", "2026-01-01T00:00:00Z",
	).Replace(uStr)
	if _, err := validateHTTPURL(probe, "通用 Webhook 地址"); err != nil {
		return "", err
	}
	return uStr, nil
}

func parseWebhookHeaders(raw string) (map[string]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	headers := make(map[string]string)
	if strings.HasPrefix(trimmed, "{") {
		var parsed map[string]string
		if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
			return nil, fmt.Errorf("自定义请求头 JSON 格式无效（示例：{\"Authorization\":\"Bearer xxx\"}）")
		}
		for k, v := range parsed {
			key := strings.TrimSpace(k)
			val := strings.TrimSpace(v)
			if key == "" {
				return nil, fmt.Errorf("自定义请求头名称不能为空")
			}
			if strings.ContainsAny(key, "\r\n:") || strings.ContainsAny(val, "\r\n") {
				return nil, fmt.Errorf("自定义请求头包含非法换行或字符")
			}
			headers[key] = val
		}
		return headers, nil
	}
	for _, line := range strings.Split(trimmed, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" {
			continue
		}
		idx := strings.Index(line, ":")
		if idx <= 0 {
			return nil, fmt.Errorf("自定义请求头格式无效，请每行使用 Key: Value 或 JSON 对象格式")
		}
		key := strings.TrimSpace(line[:idx])
		val := strings.TrimSpace(line[idx+1:])
		if key == "" || strings.ContainsAny(key, "\r\n") || strings.ContainsAny(val, "\r\n") {
			return nil, fmt.Errorf("自定义请求头包含非法名称或换行")
		}
		headers[key] = val
	}
	return headers, nil
}

func maskWebhookHeaderNames(raw string) string {
	hdrs, err := parseWebhookHeaders(raw)
	if err != nil || len(hdrs) == 0 {
		return ""
	}
	names := make([]string, 0, len(hdrs))
	for k := range hdrs {
		names = append(names, k)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

func (c *pushPlusConfig) webhookConfigured() bool {
	return c != nil && c.Webhook != nil && strings.TrimSpace(c.Webhook.URL) != ""
}

func (c *pushPlusConfig) webhookOn() bool {
	return c.webhookConfigured() && c.Webhook.Enabled
}

func webhookPublicConfig(c *pushPlusConfig) map[string]any {
	out := map[string]any{
		"enabled":        false,
		"configured":     false,
		"has_url":        false,
		"url_masked":     "",
		"method":         http.MethodPost,
		"content_type":   "json",
		"body_template":  "",
		"has_headers":    false,
		"headers_masked": "",
		"has_secret":     false,
	}
	if c != nil && c.Webhook != nil {
		method, err := normalizeWebhookMethod(c.Webhook.Method)
		if err != nil {
			method = http.MethodPost
		}
		ct, err := normalizeWebhookContentType(c.Webhook.ContentType)
		if err != nil {
			ct = "json"
		}
		out["enabled"] = c.Webhook.Enabled
		out["configured"] = c.webhookConfigured()
		out["has_url"] = c.webhookConfigured()
		out["url_masked"] = maskWebhookURL(c.Webhook.URL)
		out["method"] = method
		out["content_type"] = ct
		out["body_template"] = c.Webhook.BodyTemplate
		out["has_headers"] = strings.TrimSpace(c.Webhook.Headers) != ""
		out["headers_masked"] = maskWebhookHeaderNames(c.Webhook.Headers)
		out["has_secret"] = strings.TrimSpace(c.Webhook.Secret) != ""
	}
	return out
}

func validateWebhookBodyTemplate(method, contentType, raw string) error {
	tpl := strings.TrimSpace(raw)
	if tpl == "" || method == http.MethodGet || contentType != "json" {
		return nil
	}
	rendered := strings.NewReplacer(
		"{{title}}", webhookJSONStringEscape("title"),
		"{{content}}", webhookJSONStringEscape("content"),
		"{{event}}", webhookJSONStringEscape("event"),
		"{{level}}", webhookJSONStringEscape("info"),
		"{{timestamp}}", webhookJSONStringEscape("2026-01-01T00:00:00Z"),
	).Replace(tpl)
	if !json.Valid([]byte(rendered)) {
		return fmt.Errorf("通用 Webhook JSON 模板格式无效，请检查引号与括号配对")
	}
	return nil
}

func webhookJSONStringEscape(s string) string {
	b, err := json.Marshal(s)
	if err != nil || len(b) < 2 {
		return s
	}
	return string(b[1 : len(b)-1])
}

func buildWebhookRequest(cfg *webhookConfig, evLabel, title, content string, isAlert bool, now time.Time) (*http.Request, error) {
	if cfg == nil || strings.TrimSpace(cfg.URL) == "" {
		return nil, fmt.Errorf("请先配置通用 Webhook 地址")
	}
	endpoint, err := validateWebhookEndpointURL(cfg.URL)
	if err != nil {
		return nil, err
	}
	method, err := normalizeWebhookMethod(cfg.Method)
	if err != nil {
		return nil, err
	}
	ct, err := normalizeWebhookContentType(cfg.ContentType)
	if err != nil {
		return nil, err
	}
	customHeaders, err := parseWebhookHeaders(cfg.Headers)
	if err != nil {
		return nil, err
	}

	title = strings.TrimSpace(title)
	if title == "" {
		title = "CloudGrow 通知"
	}
	evLabel = strings.TrimSpace(evLabel)
	if evLabel == "" {
		evLabel = "通知"
	}
	level := "info"
	if isAlert {
		level = "alert"
	}
	tsISO := now.Format(time.RFC3339)

	// Render URL placeholders with query escaping (useful for GET webhooks and tokenized endpoints).
	targetURL := strings.NewReplacer(
		"{{title}}", url.QueryEscape(title),
		"{{content}}", url.QueryEscape(content),
		"{{event}}", url.QueryEscape(evLabel),
		"{{level}}", url.QueryEscape(level),
		"{{timestamp}}", url.QueryEscape(tsISO),
	).Replace(endpoint)

	var bodyBytes []byte
	var defaultContentType string
	if method != http.MethodGet {
		tpl := strings.TrimSpace(cfg.BodyTemplate)
		switch ct {
		case "json":
			defaultContentType = "application/json; charset=utf-8"
			if tpl != "" {
				rendered := strings.NewReplacer(
					"{{title}}", webhookJSONStringEscape(title),
					"{{content}}", webhookJSONStringEscape(content),
					"{{event}}", webhookJSONStringEscape(evLabel),
					"{{level}}", webhookJSONStringEscape(level),
					"{{timestamp}}", webhookJSONStringEscape(tsISO),
				).Replace(tpl)
				bodyBytes = []byte(rendered)
			} else {
				payload := map[string]any{
					"title":     title,
					"content":   content,
					"event":     evLabel,
					"level":     level,
					"source":    "CloudGrow",
					"timestamp": tsISO,
				}
				bodyBytes, err = json.Marshal(payload)
				if err != nil {
					return nil, fmt.Errorf("通用 Webhook 消息编码失败")
				}
			}
		case "form":
			defaultContentType = "application/x-www-form-urlencoded"
			if tpl != "" {
				rendered := strings.NewReplacer(
					"{{title}}", url.QueryEscape(title),
					"{{content}}", url.QueryEscape(content),
					"{{event}}", url.QueryEscape(evLabel),
					"{{level}}", url.QueryEscape(level),
					"{{timestamp}}", url.QueryEscape(tsISO),
				).Replace(tpl)
				bodyBytes = []byte(rendered)
			} else {
				form := url.Values{}
				form.Set("title", title)
				form.Set("content", content)
				form.Set("event", evLabel)
				form.Set("level", level)
				form.Set("source", "CloudGrow")
				form.Set("timestamp", tsISO)
				bodyBytes = []byte(form.Encode())
			}
		case "text":
			defaultContentType = "text/plain; charset=utf-8"
			if tpl != "" {
				rendered := strings.NewReplacer(
					"{{title}}", title,
					"{{content}}", content,
					"{{event}}", evLabel,
					"{{level}}", level,
					"{{timestamp}}", tsISO,
				).Replace(tpl)
				bodyBytes = []byte(rendered)
			} else {
				bodyBytes = []byte(title + "\n\n" + content)
			}
		}
	}

	var bodyReader io.Reader
	if len(bodyBytes) > 0 {
		bodyReader = bytes.NewReader(bodyBytes)
	}
	req, err := http.NewRequest(method, targetURL, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("通用 Webhook 请求构造失败")
	}
	if defaultContentType != "" {
		req.Header.Set("Content-Type", defaultContentType)
	}
	req.Header.Set("User-Agent", "CloudGrow-Webhook/1.0")
	for k, v := range customHeaders {
		req.Header.Set(k, v)
	}
	if secret := strings.TrimSpace(cfg.Secret); secret != "" {
		tsUnix := strconv.FormatInt(now.Unix(), 10)
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(tsUnix))
		mac.Write([]byte("\n"))
		if len(bodyBytes) > 0 {
			mac.Write(bodyBytes)
		} else {
			mac.Write([]byte(title))
			mac.Write([]byte("\n"))
			mac.Write([]byte(content))
		}
		req.Header.Set("X-CloudGrow-Timestamp", tsUnix)
		req.Header.Set("X-CloudGrow-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	return req, nil
}

func sendWebhook(cfg *webhookConfig, evLabel, title, content string, isAlert bool) error {
	req, err := buildWebhookRequest(cfg, evLabel, title, content, isAlert, time.Now())
	if err != nil {
		return err
	}
	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("通用 Webhook 请求失败（网络或超时）")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("通用 Webhook 返回 HTTP %d", resp.StatusCode)
	}
	return nil
}
