package web

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type feishuConfig struct {
	Enabled    bool   `json:"enabled"`
	WebhookURL string `json:"webhook_url,omitempty"`
	Secret     string `json:"secret,omitempty"`
	MsgType    string `json:"msg_type,omitempty"` // "card" (default) | "text"
}

type emailConfig struct {
	Enabled  bool   `json:"enabled"`
	Preset   string `json:"preset,omitempty"` // "qq" | "163" | "gmail" | "outlook" | "custom"
	Host     string `json:"host,omitempty"`
	Port     int    `json:"port,omitempty"`
	SSLMode  string `json:"ssl_mode,omitempty"` // "ssl" | "starttls" | "none"
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	From     string `json:"from,omitempty"`
	To       string `json:"to,omitempty"`
}

type dingTalkConfig struct {
	Enabled    bool   `json:"enabled"`
	WebhookURL string `json:"webhook_url,omitempty"`
	Secret     string `json:"secret,omitempty"`
}

type weComConfig struct {
	Enabled    bool   `json:"enabled"`
	WebhookURL string `json:"webhook_url,omitempty"`
}

type telegramConfig struct {
	Enabled  bool   `json:"enabled"`
	BotToken string `json:"bot_token,omitempty"`
	ChatID   string `json:"chat_id,omitempty"`
	APIBase  string `json:"api_base,omitempty"`
}

const defaultTelegramAPIBase = "https://api.telegram.org"

// sendSMTPFn allows unit tests to intercept SMTP delivery cleanly without network calls.
var sendSMTPFn = sendEmailSMTPReal

func clonePushConfig(src *pushPlusConfig) pushPlusConfig {
	if src == nil {
		return *defaultPushPlusConfig()
	}
	cfg := *src
	if src.BarkEnabled != nil {
		b := *src.BarkEnabled
		cfg.BarkEnabled = &b
	}
	if src.PushPlusEnabled != nil {
		b := *src.PushPlusEnabled
		cfg.PushPlusEnabled = &b
	}
	if src.Feishu != nil {
		cp := *src.Feishu
		cfg.Feishu = &cp
	}
	if src.Email != nil {
		cp := *src.Email
		cfg.Email = &cp
	}
	if src.DingTalk != nil {
		cp := *src.DingTalk
		cfg.DingTalk = &cp
	}
	if src.WeCom != nil {
		cp := *src.WeCom
		cfg.WeCom = &cp
	}
	if src.Telegram != nil {
		cp := *src.Telegram
		cfg.Telegram = &cp
	}
	if src.ServerChan != nil {
		cp := *src.ServerChan
		cfg.ServerChan = &cp
	}
	if src.Webhook != nil {
		cp := *src.Webhook
		cfg.Webhook = &cp
	}
	return cfg
}

func (c *pushPlusConfig) feishuConfigured() bool {
	return c != nil && c.Feishu != nil && strings.TrimSpace(c.Feishu.WebhookURL) != ""
}

func (c *pushPlusConfig) feishuOn() bool {
	return c.feishuConfigured() && c.Feishu.Enabled
}

func (c *pushPlusConfig) emailConfigured() bool {
	return c != nil && c.Email != nil &&
		strings.TrimSpace(c.Email.Host) != "" &&
		strings.TrimSpace(c.Email.Username) != "" &&
		strings.TrimSpace(c.Email.Password) != ""
}

func (c *pushPlusConfig) emailOn() bool {
	return c.emailConfigured() && c.Email.Enabled
}

func (c *pushPlusConfig) dingTalkConfigured() bool {
	return c != nil && c.DingTalk != nil && strings.TrimSpace(c.DingTalk.WebhookURL) != ""
}

func (c *pushPlusConfig) dingTalkOn() bool {
	return c.dingTalkConfigured() && c.DingTalk.Enabled
}

func (c *pushPlusConfig) weComConfigured() bool {
	return c != nil && c.WeCom != nil && strings.TrimSpace(c.WeCom.WebhookURL) != ""
}

func (c *pushPlusConfig) weComOn() bool {
	return c.weComConfigured() && c.WeCom.Enabled
}

func (c *pushPlusConfig) telegramConfigured() bool {
	return c != nil && c.Telegram != nil &&
		strings.TrimSpace(c.Telegram.BotToken) != "" &&
		strings.TrimSpace(c.Telegram.ChatID) != ""
}

func (c *pushPlusConfig) telegramOn() bool {
	return c.telegramConfigured() && c.Telegram.Enabled
}

func (c *pushPlusConfig) anyExtraChannelOn() bool {
	if c == nil {
		return false
	}
	return c.feishuOn() || c.emailOn() || c.dingTalkOn() || c.weComOn() || c.telegramOn() || c.serverChanOn() || c.webhookOn()
}

func (c *pushPlusConfig) anyChannelOn() bool {
	if c == nil {
		return false
	}
	return c.barkOn() || c.pushPlusOn() || c.anyExtraChannelOn()
}

func (c *pushPlusConfig) anyChannelConfigured() bool {
	if c == nil {
		return false
	}
	return c.effectiveBarkURL() != "" ||
		c.effectivePushPlusToken() != "" ||
		c.feishuConfigured() ||
		c.emailConfigured() ||
		c.dingTalkConfigured() ||
		c.weComConfigured() ||
		c.telegramConfigured() || c.serverChanConfigured() || c.webhookConfigured()
}

func (c *pushPlusConfig) activeChannelNames() []string {
	if c == nil {
		return nil
	}
	var names []string
	if c.feishuOn() {
		names = append(names, "飞书")
	}
	if c.emailOn() {
		names = append(names, "邮箱")
	}
	if c.dingTalkOn() {
		names = append(names, "钉钉")
	}
	if c.weComOn() {
		names = append(names, "企业微信")
	}
	if c.telegramOn() {
		names = append(names, "Telegram")
	}
	if c.serverChanOn() {
		names = append(names, "Server酱")
	}
	if c.webhookOn() {
		names = append(names, "Webhook")
	}
	if c.barkOn() {
		names = append(names, "Bark")
	}
	if c.pushPlusOn() {
		names = append(names, "PushPlus")
	}
	return names
}

func validateHTTPURL(raw, fieldLabel string) (string, error) {
	uStr := strings.TrimSpace(raw)
	if uStr == "" {
		return "", nil
	}
	u, err := url.Parse(uStr)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("%s格式无效（需以 https:// 或 http:// 开头）", fieldLabel)
	}
	return uStr, nil
}

func maskWebhookURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return maskToken(raw)
	}
	maskedPath := u.Path
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) > 0 && parts[len(parts)-1] != "" {
		last := parts[len(parts)-1]
		if len(last) >= 8 || strings.Contains(last, "-") {
			parts[len(parts)-1] = maskToken(last)
			maskedPath = "/" + strings.Join(parts, "/")
		}
	}
	out := u.Scheme + "://" + u.Host + maskedPath
	if u.RawQuery != "" {
		q := u.Query()
		var pairs []string
		for k, vs := range q {
			for _, v := range vs {
				pairs = append(pairs, k+"="+maskToken(v))
			}
		}
		if len(pairs) > 0 {
			out += "?" + strings.Join(pairs, "&")
		}
	}
	return out
}

// ---- Feishu (飞书自定义机器人) ----

func computeFeishuSign(secret string, ts int64) string {
	// 飞书官方规范：以 "timestamp\nsecret" 为 HMAC-SHA256 密钥，对空消息做签名并 Base64 编码。
	stringToSign := fmt.Sprintf("%d\n%s", ts, secret)
	mac := hmac.New(sha256.New, []byte(stringToSign))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func sendFeishu(cfg *feishuConfig, title, content string, isAlert bool) error {
	if cfg == nil || strings.TrimSpace(cfg.WebhookURL) == "" {
		return fmt.Errorf("飞书 Webhook 地址为空")
	}
	endpoint, err := validateHTTPURL(cfg.WebhookURL, "飞书 Webhook 地址")
	if err != nil {
		return err
	}
	msgType := strings.ToLower(strings.TrimSpace(cfg.MsgType))
	if msgType != "text" {
		msgType = "card"
	}

	payload := map[string]any{}
	if sec := strings.TrimSpace(cfg.Secret); sec != "" {
		ts := time.Now().Unix()
		payload["timestamp"] = strconv.FormatInt(ts, 10)
		payload["sign"] = computeFeishuSign(sec, ts)
	}

	if msgType == "text" {
		payload["msg_type"] = "text"
		payload["content"] = map[string]any{
			"text": strings.TrimSpace(title + "\n" + content),
		}
	} else {
		tpl := "green"
		if isAlert {
			tpl = "red"
		}
		if strings.Contains(title, "部分失败") || strings.Contains(title, "等待同步") || strings.Contains(title, "人工") || strings.Contains(title, "待确认") {
			tpl = "orange"
		}
		var fields []map[string]any
		var details []string
		for _, line := range strings.Split(content, LF) {
			if strings.HasPrefix(line, "账号：") || strings.HasPrefix(line, "成长中心积分") || strings.HasPrefix(line, "码道活动积分") || strings.HasPrefix(line, "任务结果：") || strings.HasPrefix(line, "耗时：") {
				isShort := strings.HasPrefix(line, "账号：") || strings.HasPrefix(line, "码道活动积分：")
				fields = append(fields, map[string]any{"is_short": isShort, "text": map[string]any{"tag": "plain_text", "content": line}})
			} else {
				details = append(details, line)
			}
		}
		elements := []map[string]any{}
		if len(fields) > 0 {
			elements = append(elements, map[string]any{"tag": "div", "fields": fields}, map[string]any{"tag": "hr"})
		}
		if len(details) > 0 {
			elements = append(elements, map[string]any{"tag": "div", "text": map[string]any{"tag": "plain_text", "content": strings.Join(details, LF)}})
		}
		payload["msg_type"] = "interactive"
		payload["card"] = map[string]any{
			"config": map[string]any{
				"wide_screen_mode": true,
			},
			"header": map[string]any{
				"title": map[string]any{
					"tag":     "plain_text",
					"content": title,
				},
				"template": tpl,
			},
			"elements": elements,
		}
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("飞书消息序列化失败")
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("飞书请求构造失败")
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return fmt.Errorf("请求飞书推送失败（网络或超时）")
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("飞书返回错误 HTTP=%d", resp.StatusCode)
	}
	var fr struct {
		Code       int `json:"code"`
		StatusCode int `json:"StatusCode"`
	}
	if err := json.Unmarshal(raw, &fr); err != nil {
		return fmt.Errorf("飞书响应解析失败（HTTP %d）", resp.StatusCode)
	}
	if fr.Code != 0 {
		if fr.Code == 19021 {
			return fmt.Errorf("飞书签名校验失败（code=19021，请检查加签密钥或系统时间）")
		}
		return fmt.Errorf("飞书返回错误 code=%d", fr.Code)
	}
	if fr.StatusCode != 0 {
		return fmt.Errorf("飞书返回错误 StatusCode=%d", fr.StatusCode)
	}
	return nil
}

// ---- DingTalk (钉钉自定义机器人) ----

func computeDingTalkSign(secret string, tsMs int64) string {
	stringToSign := fmt.Sprintf("%d\n%s", tsMs, secret)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(stringToSign))
	return url.QueryEscape(base64.StdEncoding.EncodeToString(mac.Sum(nil)))
}

func sendDingTalk(cfg *dingTalkConfig, title, content string) error {
	if cfg == nil || strings.TrimSpace(cfg.WebhookURL) == "" {
		return fmt.Errorf("钉钉 Webhook 地址为空")
	}
	endpoint, err := validateHTTPURL(cfg.WebhookURL, "钉钉 Webhook 地址")
	if err != nil {
		return err
	}
	if sec := strings.TrimSpace(cfg.Secret); sec != "" {
		tsMs := time.Now().UnixMilli()
		sign := computeDingTalkSign(sec, tsMs)
		sep := "?"
		if strings.Contains(endpoint, "?") {
			sep = "&"
		}
		endpoint = fmt.Sprintf("%s%stimestamp=%d&sign=%s", endpoint, sep, tsMs, sign)
	}

	mdBody := strings.ReplaceAll(markdownNotification(title, content), "\r\n", "\n")
	mdBody = strings.ReplaceAll(mdBody, "\n", "  \n")
	payload := map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]any{
			"title": title,
			"text":  mdBody,
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("钉钉消息序列化失败")
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("钉钉请求构造失败")
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return fmt.Errorf("请求钉钉推送失败（网络或超时）")
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("钉钉返回错误 HTTP=%d", resp.StatusCode)
	}
	var dr struct {
		ErrCode int `json:"errcode"`
	}
	if err := json.Unmarshal(raw, &dr); err != nil {
		return fmt.Errorf("钉钉响应解析失败（HTTP %d）", resp.StatusCode)
	}
	if dr.ErrCode != 0 {
		if dr.ErrCode == 310000 {
			return fmt.Errorf("钉钉安全校验未通过（errcode=310000，请检查加签密钥或关键词）")
		}
		return fmt.Errorf("钉钉返回错误 errcode=%d", dr.ErrCode)
	}
	return nil
}

// ---- WeCom (企业微信群机器人) ----

func sendWeCom(cfg *weComConfig, title, content string) error {
	if cfg == nil || strings.TrimSpace(cfg.WebhookURL) == "" {
		return fmt.Errorf("企业微信 Webhook 地址为空")
	}
	endpoint, err := validateHTTPURL(cfg.WebhookURL, "企业微信 Webhook 地址")
	if err != nil {
		return err
	}
	payload := map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]any{
			"content": markdownNotification(title, content),
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("企业微信消息序列化失败")
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("企业微信请求构造失败")
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return fmt.Errorf("请求企业微信推送失败（网络或超时）")
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("企业微信返回错误 HTTP=%d", resp.StatusCode)
	}
	var wr struct {
		ErrCode int `json:"errcode"`
	}
	if err := json.Unmarshal(raw, &wr); err != nil {
		return fmt.Errorf("企业微信响应解析失败（HTTP %d）", resp.StatusCode)
	}
	if wr.ErrCode != 0 {
		return fmt.Errorf("企业微信返回错误 errcode=%d", wr.ErrCode)
	}
	return nil
}

// ---- Telegram Bot ----

func sendTelegram(cfg *telegramConfig, title, content string) error {
	if cfg == nil || strings.TrimSpace(cfg.BotToken) == "" || strings.TrimSpace(cfg.ChatID) == "" {
		return fmt.Errorf("Telegram Bot Token 或 Chat ID 为空")
	}
	apiBase := strings.TrimRight(strings.TrimSpace(cfg.APIBase), "/")
	if apiBase == "" {
		apiBase = defaultTelegramAPIBase
	}
	if _, err := validateHTTPURL(apiBase, "Telegram API 地址"); err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/bot%s/sendMessage", apiBase, strings.TrimSpace(cfg.BotToken))
	text := strings.TrimSpace(title + "\n\n" + content)
	payload := map[string]any{
		"chat_id":                  strings.TrimSpace(cfg.ChatID),
		"text":                     text,
		"disable_web_page_preview": true,
	}
	if strings.Contains(content, "任务结果：") {
		payload["text"] = telegramNotificationHTML(title, content)
		payload["parse_mode"] = "HTML"
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("Telegram 消息序列化失败")
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("Telegram 请求构造失败")
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return fmt.Errorf("请求 Telegram 推送失败（网络或超时，国内环境可配置反代 API 地址）")
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Telegram 返回错误 HTTP=%d", resp.StatusCode)
	}
	var tr struct {
		OK        bool `json:"ok"`
		ErrorCode int  `json:"error_code"`
	}
	if err := json.Unmarshal(raw, &tr); err != nil {
		return fmt.Errorf("Telegram 响应解析失败（HTTP %d）", resp.StatusCode)
	}
	if !tr.OK {
		return fmt.Errorf("Telegram 返回错误 code=%d", tr.ErrorCode)
	}
	return nil
}

// ---- Email SMTP (纯标准库，支持 465 隐式 SSL 与 587 STARTTLS) ----

func normalizeEmailConfig(e *emailConfig) {
	if e == nil {
		return
	}
	e.Preset = strings.ToLower(strings.TrimSpace(e.Preset))
	e.Host = strings.TrimSpace(e.Host)
	e.SSLMode = strings.ToLower(strings.TrimSpace(e.SSLMode))
	e.Username = strings.TrimSpace(e.Username)
	e.From = strings.TrimSpace(e.From)
	e.To = strings.TrimSpace(e.To)

	if e.SSLMode != "ssl" && e.SSLMode != "starttls" && e.SSLMode != "none" {
		if e.Port == 587 {
			e.SSLMode = "starttls"
		} else {
			e.SSLMode = "ssl"
		}
	}
	if e.Port <= 0 {
		if e.SSLMode == "starttls" {
			e.Port = 587
		} else {
			e.Port = 465
		}
	}
}

func sanitizeMailHeader(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

func parseEmailRecipients(rawTo, fallback string) ([]string, error) {
	src := strings.TrimSpace(rawTo)
	if src == "" {
		src = strings.TrimSpace(fallback)
	}
	if src == "" {
		return nil, fmt.Errorf("收件人邮箱不能为空")
	}
	replacer := strings.NewReplacer("；", ",", ";", ",", "，", ",")
	parts := strings.Split(replacer.Replace(src), ",")
	var out []string
	for _, p := range parts {
		addr := sanitizeMailHeader(p)
		if addr == "" {
			continue
		}
		if !strings.Contains(addr, "@") || strings.ContainsAny(addr, " <>\t") {
			return nil, fmt.Errorf("邮箱地址格式无效")
		}
		out = append(out, addr)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("收件人邮箱不能为空")
	}
	return out, nil
}

func wrapBase6476(data []byte) string {
	enc := base64.StdEncoding.EncodeToString(data)
	var b strings.Builder
	b.Grow(len(enc) + len(enc)/38 + 4)
	for i := 0; i < len(enc); i += 76 {
		end := i + 76
		if end > len(enc) {
			end = len(enc)
		}
		b.WriteString(enc[i:end])
		b.WriteString("\r\n")
	}
	return b.String()
}

func buildEmailMessage(from string, recipients []string, subject, body string) []byte {
	cleanFrom := sanitizeMailHeader(from)
	cleanSubj := sanitizeMailHeader(subject)
	encSubj := mime.BEncoding.Encode("utf-8", cleanSubj)
	var b strings.Builder
	fmt.Fprintf(&b, "From: CloudGrow <%s>\r\n", cleanFrom)
	fmt.Fprintf(&b, "To: %s\r\n", strings.Join(recipients, ", "))
	fmt.Fprintf(&b, "Subject: %s\r\n", encSubj)
	fmt.Fprintf(&b, "Date: %s\r\n", time.Now().Format(time.RFC1123Z))
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	b.WriteString("Content-Transfer-Encoding: base64\r\n")
	b.WriteString("\r\n")
	b.WriteString(wrapBase6476([]byte(body)))
	return []byte(b.String())
}

// smtpLoginAuth supports SMTP servers (e.g. Outlook/Office365/Exchange) that prefer AUTH LOGIN over PLAIN.
type smtpLoginAuth struct {
	username, password string
}

func (a *smtpLoginAuth) Start(_ *smtp.ServerInfo) (string, []byte, error) {
	return "LOGIN", []byte{}, nil
}

func (a *smtpLoginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	prompt := strings.ToLower(strings.TrimSpace(string(fromServer)))
	switch {
	case strings.Contains(prompt, "user"):
		return []byte(a.username), nil
	case strings.Contains(prompt, "pass"):
		return []byte(a.password), nil
	default:
		return nil, errors.New("unexpected SMTP LOGIN challenge")
	}
}

func classifySMTPError(stage string, err error) error {
	if err == nil {
		return nil
	}
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "535") || strings.Contains(low, "authentication") || strings.Contains(low, "auth"):
		return fmt.Errorf("SMTP 认证失败（请确认填写的是邮箱授权码而非登录密码）")
	case strings.Contains(low, "timeout") || strings.Contains(low, "deadline"):
		return fmt.Errorf("连接 SMTP 服务器超时（请检查服务器地址、端口及 SSL/STARTTLS 模式）")
	case strings.Contains(low, "handshake") || strings.Contains(low, "first record does not look like a tls"):
		return fmt.Errorf("SMTP TLS 握手失败（465 端口请选择 SSL，587 端口请选择 STARTTLS）")
	case strings.Contains(low, "connection refused") || strings.Contains(low, "no such host"):
		return fmt.Errorf("无法连接到 SMTP 服务器（请检查地址与端口是否正确）")
	default:
		return fmt.Errorf("SMTP %s失败", stage)
	}
}

func sendEmailSMTP(cfg *emailConfig, title, content string) error {
	return sendSMTPFn(cfg, title, content)
}

func sendEmailSMTPReal(cfg *emailConfig, title, content string) error {
	if cfg == nil {
		return fmt.Errorf("邮箱 SMTP 尚未配置")
	}
	c := *cfg
	normalizeEmailConfig(&c)
	if c.Host == "" || c.Username == "" || c.Password == "" {
		return fmt.Errorf("请先填写 SMTP 服务器、发件账号与授权码")
	}
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("SMTP 端口无效")
	}
	from := c.From
	if from == "" {
		from = c.Username
	}
	if !strings.Contains(from, "@") || strings.ContainsAny(from, "\r\n <>\t") {
		return fmt.Errorf("发件邮箱格式无效")
	}
	recipients, err := parseEmailRecipients(c.To, from)
	if err != nil {
		return err
	}

	addr := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	dialer := &net.Dialer{Timeout: 12 * time.Second}
	tlsCfg := &tls.Config{
		ServerName: c.Host,
		MinVersion: tls.VersionTLS12,
	}

	var conn net.Conn
	if c.SSLMode == "ssl" {
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, tlsCfg)
	} else {
		conn, err = dialer.Dial("tcp", addr)
	}
	if err != nil {
		return classifySMTPError("连接", err)
	}
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))

	client, err := smtp.NewClient(conn, c.Host)
	if err != nil {
		_ = conn.Close()
		return classifySMTPError("握手", err)
	}
	defer func() {
		_ = client.Close()
	}()

	if c.SSLMode == "starttls" {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(tlsCfg); err != nil {
				return classifySMTPError("STARTTLS 升级", err)
			}
		}
	}

	if ok, authMechs := client.Extension("AUTH"); ok {
		mechsUpper := strings.ToUpper(authMechs)
		var auth smtp.Auth
		if strings.Contains(mechsUpper, "PLAIN") {
			auth = smtp.PlainAuth("", c.Username, c.Password, c.Host)
		} else if strings.Contains(mechsUpper, "LOGIN") {
			auth = &smtpLoginAuth{username: c.Username, password: c.Password}
		} else {
			auth = smtp.PlainAuth("", c.Username, c.Password, c.Host)
		}
		if err := client.Auth(auth); err != nil {
			// 某些服务器虽宣称 PLAIN 却要求 LOGIN，自动回退重试一次。
			if strings.Contains(mechsUpper, "LOGIN") && strings.Contains(mechsUpper, "PLAIN") {
				if err2 := client.Auth(&smtpLoginAuth{username: c.Username, password: c.Password}); err2 != nil {
					return classifySMTPError("认证", err2)
				}
			} else {
				return classifySMTPError("认证", err)
			}
		}
	}

	if err := client.Mail(from); err != nil {
		return classifySMTPError("设置发件人", err)
	}
	for _, rcpt := range recipients {
		if err := client.Rcpt(rcpt); err != nil {
			return classifySMTPError("设置收件人", err)
		}
	}
	w, err := client.Data()
	if err != nil {
		return classifySMTPError("写入邮件内容", err)
	}
	msg := buildEmailMessage(from, recipients, title, content)
	if _, err := w.Write(msg); err != nil {
		_ = w.Close()
		return classifySMTPError("发送邮件内容", err)
	}
	if err := w.Close(); err != nil {
		return classifySMTPError("提交邮件", err)
	}
	// 部分国内邮箱（如 QQ/163）会在投递完成后提前断开，忽略 Quit 返回值以免误报失败。
	_ = client.Quit()
	return nil
}

// ---- Unified Dispatcher for Extra Channels ----

func (s *Server) dispatchExtraChannels(cfg *pushPlusConfig, evLabel, title, content string, isAlert bool) {
	if cfg == nil {
		return
	}
	if cfg.webhookOn() {
		if err := sendWebhook(cfg.Webhook, evLabel, title, content, isAlert); err != nil {
			svcLog("[推送] Webhook 发送失败（%s）：%v", evLabel, err)
		} else {
			svcLog("[推送] Webhook 已发送（%s）：%s", evLabel, title)
		}
	}
	if cfg.serverChanOn() {
		if err := sendServerChan(cfg.ServerChan, title, content); err != nil {
			svcLog("[推送] Server酱 发送失败（%s）：%v", evLabel, err)
		} else {
			svcLog("[推送] Server酱 已发送（%s）：%s", evLabel, title)
		}
	}
	if cfg.feishuOn() {
		if err := sendFeishu(cfg.Feishu, title, content, isAlert); err != nil {
			svcLog("[推送] 飞书发送失败（%s）：%v", evLabel, err)
		} else {
			svcLog("[推送] 飞书已发送（%s）：%s", evLabel, title)
		}
	}
	if cfg.emailOn() {
		if err := sendEmailSMTP(cfg.Email, title, content); err != nil {
			svcLog("[推送] 邮箱发送失败（%s）：%v", evLabel, err)
		} else {
			svcLog("[推送] 邮箱已发送（%s）：%s", evLabel, title)
		}
	}
	if cfg.dingTalkOn() {
		if err := sendDingTalk(cfg.DingTalk, title, content); err != nil {
			svcLog("[推送] 钉钉发送失败（%s）：%v", evLabel, err)
		} else {
			svcLog("[推送] 钉钉已发送（%s）：%s", evLabel, title)
		}
	}
	if cfg.weComOn() {
		if err := sendWeCom(cfg.WeCom, title, content); err != nil {
			svcLog("[推送] 企业微信发送失败（%s）：%v", evLabel, err)
		} else {
			svcLog("[推送] 企业微信已发送（%s）：%s", evLabel, title)
		}
	}
	if cfg.telegramOn() {
		if err := sendTelegram(cfg.Telegram, title, content); err != nil {
			svcLog("[推送] Telegram 发送失败（%s）：%v", evLabel, err)
		} else {
			svcLog("[推送] Telegram 已发送（%s）：%s", evLabel, title)
		}
	}
}
