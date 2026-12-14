package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"cloudgrow/internal/config"
	"cloudgrow/internal/task"
)

// pushPlusConfig 持久化在 state/pushplus.json 中，支持飞书、邮箱 SMTP、钉钉、企业微信、Telegram、Bark、PushPlus、Server酱 Turbo 与通用 Webhook 九通道独立配置。
type pushPlusConfig struct {
	Token           string            `json:"token"`
	Enabled         bool              `json:"enabled"`
	Events          pushPlusEvents    `json:"events"`
	Topic           string            `json:"topic,omitempty"`
	BarkServer      string            `json:"bark_server,omitempty"`
	BarkKey         string            `json:"bark_key,omitempty"`
	BarkEnabled     *bool             `json:"bark_enabled,omitempty"`
	PushPlusEnabled *bool             `json:"pushplus_enabled,omitempty"`
	Feishu          *feishuConfig     `json:"feishu,omitempty"`
	Email           *emailConfig      `json:"email,omitempty"`
	DingTalk        *dingTalkConfig   `json:"dingtalk,omitempty"`
	WeCom           *weComConfig      `json:"wecom,omitempty"`
	Telegram        *telegramConfig   `json:"telegram,omitempty"`
	ServerChan      *serverChanConfig `json:"serverchan,omitempty"`
	Webhook         *webhookConfig    `json:"webhook,omitempty"`
}

type pushPlusEvents struct {
	TaskDone     bool `json:"task_done"`
	TaskFail     bool `json:"task_fail"`
	LoginExpired bool `json:"login_expired"`
}

const LF = string(rune(10))
const defaultBarkServer = "https://api.day.app"

var (
	pushCfgMu sync.RWMutex
	pushCfg   *pushPlusConfig
)

func pushPlusConfigPath() string {
	return filepath.Join(config.Root(), "state", "pushplus.json")
}

func defaultPushPlusConfig() *pushPlusConfig {
	return &pushPlusConfig{
		Enabled: true,
		Events: pushPlusEvents{
			TaskDone:     true,
			TaskFail:     true,
			LoginExpired: true,
		},
	}
}

// parseBarkInput parses either a bare Bark Key ("AbCd123") or a full URL ("https://api.day.app/AbCd123/...").
func parseBarkInput(rawKeyOrURL, customServer string) (server, key string, err error) {
	srv := strings.TrimRight(strings.TrimSpace(customServer), "/")
	if srv == "" {
		srv = defaultBarkServer
	}
	raw := strings.TrimSpace(rawKeyOrURL)
	if raw == "" {
		return srv, "", nil
	}
	if strings.HasPrefix(strings.ToLower(raw), "http://") || strings.HasPrefix(strings.ToLower(raw), "https://") {
		u, uerr := url.Parse(raw)
		if uerr != nil || u.Scheme == "" || u.Host == "" {
			return "", "", fmt.Errorf("Bark 地址格式无效")
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) == 0 || strings.TrimSpace(parts[0]) == "" {
			return "", "", fmt.Errorf("Bark 链接中缺少设备 Key")
		}
		return u.Scheme + "://" + u.Host, strings.TrimSpace(parts[0]), nil
	}
	// Strip accidental leading/trailing slashes if pasted cleanly.
	raw = strings.Trim(raw, "/")
	if idx := strings.IndexByte(raw, '/'); idx >= 0 {
		raw = raw[:idx]
	}
	if strings.TrimSpace(raw) == "" {
		return "", "", fmt.Errorf("Bark Key 不能为空")
	}
	if u, uerr := url.Parse(srv); uerr != nil || u.Scheme == "" || u.Host == "" {
		return "", "", fmt.Errorf("Bark 服务器地址格式无效（应以 https:// 或 http:// 开头）")
	}
	return srv, strings.TrimSpace(raw), nil
}

func normalizeLoadedPushConfig(cfg *pushPlusConfig) {
	if cfg == nil {
		return
	}
	// Transparently migrate legacy Token="https://api.day.app/<Key>" into separated Bark fields.
	if cfg.BarkKey == "" && isBarkURL(cfg.Token) {
		if srv, key, err := parseBarkInput(cfg.Token, ""); err == nil && key != "" {
			cfg.BarkServer = srv
			cfg.BarkKey = key
			if cfg.BarkEnabled == nil {
				b := cfg.Enabled
				cfg.BarkEnabled = &b
			}
		}
	}
	if strings.TrimSpace(cfg.BarkServer) == "" {
		cfg.BarkServer = defaultBarkServer
	}
}

func (c *pushPlusConfig) effectiveBarkURL() string {
	if c == nil {
		return ""
	}
	if k := strings.TrimSpace(c.BarkKey); k != "" {
		srv := strings.TrimRight(strings.TrimSpace(c.BarkServer), "/")
		if srv == "" {
			srv = defaultBarkServer
		}
		return srv + "/" + k
	}
	if isBarkURL(c.Token) {
		return strings.TrimSpace(c.Token)
	}
	return ""
}

func (c *pushPlusConfig) effectivePushPlusToken() string {
	if c == nil {
		return ""
	}
	if isBarkURL(c.Token) {
		return ""
	}
	return strings.TrimSpace(c.Token)
}

func (c *pushPlusConfig) barkOn() bool {
	if c == nil || c.effectiveBarkURL() == "" {
		return false
	}
	if c.BarkEnabled != nil {
		return *c.BarkEnabled
	}
	return c.Enabled
}

func (c *pushPlusConfig) pushPlusOn() bool {
	if c == nil || c.effectivePushPlusToken() == "" {
		return false
	}
	if c.PushPlusEnabled != nil {
		return *c.PushPlusEnabled
	}
	return c.Enabled
}

func loadPushPlusConfig() *pushPlusConfig {
	cfg := defaultPushPlusConfig()
	raw, err := os.ReadFile(pushPlusConfigPath())
	if err != nil {
		normalizeLoadedPushConfig(cfg)
		return cfg
	}
	if err := json.Unmarshal(raw, cfg); err != nil {
		def := defaultPushPlusConfig()
		normalizeLoadedPushConfig(def)
		return def
	}
	normalizeLoadedPushConfig(cfg)
	return cfg
}

func currentPushConfig() *pushPlusConfig {
	pushCfgMu.RLock()
	c := pushCfg
	pushCfgMu.RUnlock()
	if c != nil {
		normalizeLoadedPushConfig(c)
		return c
	}
	c = loadPushPlusConfig()
	pushCfgMu.Lock()
	pushCfg = c
	pushCfgMu.Unlock()
	return c
}

func savePushPlusConfig(c *pushPlusConfig) error {
	dir := filepath.Join(config.Root(), "state")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	normalizeLoadedPushConfig(c)
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	path := pushPlusConfigPath()
	if old, err := os.ReadFile(path); err == nil {
		_ = os.WriteFile(path+".bak", old, 0o600)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return err
	}
	pushCfgMu.Lock()
	pushCfg = c
	pushCfgMu.Unlock()
	return nil
}

type PushPlusPayload struct {
	Token    string `json:"token"`
	Title    string `json:"title"`
	Content  string `json:"content"`
	Template string `json:"template,omitempty"`
	Topic    string `json:"topic,omitempty"`
}

type PushPlusResponse struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data string `json:"data"`
}

const barkHuaweiIcon = "https://www.huaweicloud.com/favicon.ico"

type barkPayload struct {
	Title    string `json:"title"`
	Subtitle string `json:"subtitle,omitempty"`
	Body     string `json:"body"`
	Group    string `json:"group,omitempty"`
	Icon     string `json:"icon,omitempty"`
	Level    string `json:"level,omitempty"`
}

func isBarkURL(token string) bool {
	t := strings.ToLower(strings.TrimSpace(token))
	return strings.HasPrefix(t, "http://") || strings.HasPrefix(t, "https://")
}

func normalizeBarkURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("Bark 推送地址格式无效")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) == 0 || strings.TrimSpace(parts[0]) == "" {
		return "", fmt.Errorf("Bark 推送地址缺少设备 Key")
	}
	u.Path = "/" + parts[0]
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

func sendBarkRich(rawURL string, p barkPayload) error {
	endpoint, err := normalizeBarkURL(rawURL)
	if err != nil {
		return err
	}
	if p.Group == "" {
		p.Group = "CloudGrow"
	}
	if p.Icon == "" {
		p.Icon = barkHuaweiIcon
	}
	if p.Level == "" {
		p.Level = "active"
	}
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
	if err != nil {
		return fmt.Errorf("请求 Bark 推送失败（网络或超时）")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Bark 返回错误 HTTP=%d", resp.StatusCode)
	}
	var br struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &br); err == nil && br.Code != 0 && br.Code != 200 {
		return fmt.Errorf("Bark 返回错误 code=%d %s", br.Code, br.Message)
	}
	return nil
}

func sendBark(rawURL, title, content string) error {
	return sendBarkRich(rawURL, barkPayload{Title: title, Body: content, Group: "CloudGrow", Icon: barkHuaweiIcon, Level: "active"})
}

type taskNotificationSummary struct {
	Total, Done, Pending, Failed, Manual, Unknown, Disabled                                  int
	Accounts, AccountsDone, AccountsPending, AccountsFailed, AccountsManual, AccountsUnknown int
	OverallFailed                                                                            bool
	Known                                                                                    bool
	Details                                                                                  []string
}

func buildTaskNotificationSummary(result map[string]any) taskNotificationSummary {
	var summary taskNotificationSummary
	if result == nil {
		return summary
	}
	if accts, ok := result["accounts"].([]batchAcctResult); ok && len(accts) > 0 {
		summary.Accounts = len(accts)
		for _, acct := range accts {
			part := buildTaskNotificationSummaryFromLines(acct.Steps)
			if acct.TaskSteps != nil {
				part = buildTaskNotificationSummary(map[string]any{"steps": acct.TaskSteps})
				if len(acct.Steps) > len(acct.TaskSteps) {
					extra := buildTaskNotificationSummaryFromLines(acct.Steps[len(acct.TaskSteps):])
					part.Total += extra.Total
					part.Done += extra.Done
					part.Pending += extra.Pending
					part.Failed += extra.Failed
					part.Manual += extra.Manual
					part.Unknown += extra.Unknown
					part.Details = append(part.Details, extra.Details...)
				}
			}
			if len(acct.Steps) == 0 && len(acct.TaskSteps) == 0 {
				part = buildTaskNotificationSummary(map[string]any{"ok": acct.OK, "msg": acct.Msg})
			}
			if !acct.OK && part.Manual == 0 {
				part.OverallFailed = true
			}
			summary.Total += part.Total
			summary.Done += part.Done
			summary.Pending += part.Pending
			summary.Failed += part.Failed
			summary.Manual += part.Manual
			summary.Unknown += part.Unknown
			summary.Disabled += part.Disabled
			summary.Known = summary.Known || part.Known
			summary.OverallFailed = summary.OverallFailed || part.OverallFailed
			switch {
			case part.Failed > 0 || part.OverallFailed:
				summary.AccountsFailed++
			case part.Manual > 0:
				summary.AccountsManual++
			case part.Pending > 0:
				summary.AccountsPending++
			case part.Unknown > 0 || !part.Known:
				summary.AccountsUnknown++
			default:
				summary.AccountsDone++
			}
			name := acct.Remark
			if name == "" {
				name = acct.ID
			}
			if len(accts) > 1 {
				summary.Details = append(summary.Details, name+"："+part.resultLine())
			}
			for _, detail := range part.Details {
				summary.Details = append(summary.Details, detail)
			}
		}
		return summary
	}
	steps, hasSteps := result["steps"].([]map[string]any)
	if !hasSteps || len(steps) == 0 {
		summary.Known = false
		if ok, exists := result["ok"].(bool); exists {
			summary.Known = true
			summary.OverallFailed = !ok
		}
		if strOf(result["error"]) != "" {
			summary.Known = true
			summary.OverallFailed = true
		}
		if summary.OverallFailed {
			reason := strOf(result["error"])
			if reason == "" {
				reason = strOf(result["msg"])
			}
			if reason != "" {
				summary.Details = []string{"❌ " + clipStr(reason, 160)}
			}
		}
		return summary
	}
	summary.Known = true
	for _, step := range steps {
		if boolOf(step["disabled"]) {
			summary.Disabled++
			continue
		}
		summary.Total++
		name := strOf(step["name"])
		msg := strOf(step["msg"])
		detail := name
		if msg != "" {
			detail += "：" + clipStr(msg, 160)
		}
		switch {
		case boolOf(step["manual"]) || needsManual(step):
			summary.Manual++
			summary.Details = append(summary.Details, "👤 "+detail)
		case boolOf(step["pending_sync"]) || boolOf(step["pending_check"]):
			summary.Pending++
			summary.Details = append(summary.Details, "⏳ "+detail)
		case boolOf(step["ok"]):
			summary.Done++
		default:
			if _, exists := step["ok"].(bool); !exists {
				summary.Unknown++
				summary.Details = append(summary.Details, "？ "+detail)
			} else {
				summary.Failed++
				summary.Details = append(summary.Details, "❌ "+detail)
			}
		}
	}
	return summary
}

func buildTaskNotificationSummaryFromLines(lines []string) taskNotificationSummary {
	var summary taskNotificationSummary
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		summary.Known = true
		if strings.Contains(line, "已关闭") {
			summary.Disabled++
			continue
		}
		summary.Total++
		switch {
		case strings.HasPrefix(line, "👤 ") || strings.HasPrefix(line, "⚠ "):
			summary.Manual++
			summary.Details = append(summary.Details, line)
		case strings.HasPrefix(line, "⏳ "):
			summary.Pending++
			summary.Details = append(summary.Details, line)
		case strings.HasPrefix(line, "✓ "):
			summary.Done++
		case strings.HasPrefix(line, "✗ "):
			summary.Failed++
			summary.Details = append(summary.Details, "❌ "+strings.TrimPrefix(line, "✗ "))
		default:
			summary.Unknown++
			summary.Details = append(summary.Details, "？ "+line)
		}
	}
	return summary
}

func (s taskNotificationSummary) statusLabel() string {
	if s.Failed > 0 || s.OverallFailed {
		if s.Done > 0 || s.Pending > 0 || s.Manual > 0 {
			return "部分失败"
		}
		return "失败"
	}
	if s.Manual > 0 {
		return "需人工处理"
	}
	if s.Pending > 0 {
		return "已提交，等待同步"
	}
	if s.Unknown > 0 || !s.Known {
		return "状态待确认"
	}
	if s.Total == 0 && s.Disabled > 0 {
		return "任务已关闭"
	}
	if s.Total == 0 {
		return "执行成功（无任务明细）"
	}
	return "全部完成"
}

func (s taskNotificationSummary) resultLine() string {
	if s.Total == 0 {
		if s.Disabled > 0 {
			return fmt.Sprintf("已关闭 %d 项", s.Disabled)
		}
		return s.statusLabel()
	}
	line := fmt.Sprintf("完成 %d · 待同步 %d · 失败 %d", s.Done, s.Pending, s.Failed)
	if s.Manual > 0 {
		line += fmt.Sprintf(" · 待人工 %d", s.Manual)
	}
	if s.Unknown > 0 {
		line += fmt.Sprintf(" · 未确认 %d", s.Unknown)
	}
	return line + fmt.Sprintf("（共 %d 项）", s.Total)
}

func (s taskNotificationSummary) details() string { return strings.Join(s.Details, LF) }

func codeArtsBalanceForNotify(id string) string {
	if id == "" || id == batchAllID {
		return "未知"
	}
	balance, at, ok := task.CachedCodeArtsBalance(filepath.Join(config.Root(), "accounts", id, "state"))
	if !ok {
		return "未知"
	}
	return fmt.Sprintf("%s（缓存 %s）", strconv.FormatFloat(balance, 'f', -1, 64), at.Local().Format("01-02 15:04"))
}

func markdownNotification(title, content string) string {
	escape := strings.NewReplacer("\\", "\\\\", "*", "\\*", "_", "\\_", "[", "\\[", "]", "\\]", "<", "&lt;", ">", "&gt;", "`", "\\`")
	return "**" + escape.Replace(title) + "**" + LF + LF + escape.Replace(strings.TrimSpace(content))
}

func telegramNotificationHTML(title, content string) string {
	return "<b>" + html.EscapeString(strings.TrimSpace(title)) + "</b>\n" + html.EscapeString(strings.TrimSpace(content))
}

func buildTaskNotificationContent(n *jobNotify, beanLines []beanLine, beanTotal int, beanAny bool) (string, taskNotificationSummary) {
	summary := buildTaskNotificationSummary(n.Result)
	var b strings.Builder
	if len(beanLines) > 1 {
		fmt.Fprintf(&b, "账号统计：完成 %d · 待同步 %d · 失败 %d · 待人工 %d · 未确认 %d%s", summary.AccountsDone, summary.AccountsPending, summary.AccountsFailed, summary.AccountsManual, summary.AccountsUnknown, LF)
		fmt.Fprintf(&b, "成长中心积分合计：%s%s", knownPointsSummary(beanLines, beanTotal, beanAny), LF)
	}
	for _, line := range beanLines {
		id := line.AccountID
		if id == "" && n.Account != batchAllID {
			id = n.Account
		}
		points := "未知"
		if line.OK {
			points = formatPoints(line.Beans)
			if entry, ok := cachedPointsEntry(id); ok && entry.Points == line.Beans {
				points += "（缓存 " + entry.At.Local().Format("01-02 15:04") + "）"
			}
		}
		if len(beanLines) == 1 {
			fmt.Fprintf(&b, "账号：%s%s成长中心积分：%s%s码道活动积分：%s%s", line.Label, LF, points, LF, codeArtsBalanceForNotify(id), LF)
		} else {
			fmt.Fprintf(&b, "• %s：成长中心 %s · 码道 %s%s", line.Label, points, codeArtsBalanceForNotify(id), LF)
		}
	}
	fmt.Fprintf(&b, "任务结果：%s%s", summary.resultLine(), LF)
	if detail := summary.details(); detail != "" {
		b.WriteString("需要关注：" + LF + detail + LF)
	}
	if summary.Done > 0 && len(summary.Details) > 0 {
		fmt.Fprintf(&b, "其余 %d 项已完成%s", summary.Done, LF)
	}
	if summary.Pending > 0 {
		b.WriteString("注：待同步不代表平台已确认完成。" + LF)
	}
	if n.ErrMsg != "" && !summary.OverallFailed && summary.Failed == 0 {
		b.WriteString("异常：" + clipStr(n.ErrMsg, 120) + LF)
	}
	fmt.Fprintf(&b, "耗时：%s%s时间：%s", n.Elapsed.Round(time.Second), LF, time.Now().Format("01-02 15:04"))
	return strings.TrimSpace(b.String()), summary
}

func formatPoints(n int) string { return strconv.Itoa(n) }

func knownPointsSummary(lines []beanLine, total int, any bool) string {
	if !any {
		return "未知"
	}
	if allBeansKnown(lines) {
		return formatPoints(total)
	}
	return fmt.Sprintf("已知部分 %s（含未知账号）", formatPoints(total))
}

func buildBarkJobPayload(n *jobNotify, status string, failed bool, beanLines []beanLine, beanTotal int, beanAny bool) barkPayload {
	summary := buildTaskNotificationSummary(n.Result)
	badge, level := "✅", "active"
	if failed {
		badge, level = "⚠️", "timeSensitive"
	} else if summary.Pending > 0 || summary.Manual > 0 || summary.Unknown > 0 {
		badge = "⏳"
	}
	label := strings.TrimPrefix(strings.TrimSpace(n.Label), "全部 · ")
	if label == "" {
		label = "任务"
	}
	if status == "" {
		status = summary.statusLabel()
	}
	title := fmt.Sprintf("%s CloudGrow · %s %s", badge, label, status)
	var subParts []string
	if summary.Total > 0 {
		title += fmt.Sprintf("（%d/%d）", summary.Done, summary.Total)
	}
	if len(beanLines) == 1 {
		if beanLines[0].OK {
			subParts = append(subParts, "成长中心 "+formatPoints(beanLines[0].Beans))
		} else {
			subParts = append(subParts, "成长中心未知")
		}
		id := beanLines[0].AccountID
		if id == "" {
			id = n.Account
		}
		subParts = append(subParts, "码道 "+codeArtsBalanceForNotify(id))
	} else if len(beanLines) > 1 {
		subParts = append(subParts, "成长中心合计 "+knownPointsSummary(beanLines, beanTotal, beanAny))
	}
	if n.Elapsed > 0 {
		subParts = append(subParts, n.Elapsed.Round(time.Second).String())
	}
	content, _ := buildTaskNotificationContent(n, beanLines, beanTotal, beanAny)
	return barkPayload{Title: title, Subtitle: strings.Join(subParts, " · "), Body: content, Group: "CloudGrow", Icon: barkHuaweiIcon, Level: level}
}

func pushEventLabel(event string) string {
	switch event {
	case "task_done":
		return "任务完成"
	case "task_fail":
		return "任务失败"
	case "login_expired":
		return "会话失效"
	default:
		return event
	}
}

func sendPushPlus(token, title, content, topic string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return fmt.Errorf("推送配置为空")
	}
	if isBarkURL(token) {
		return sendBark(token, title, content)
	}
	payload := PushPlusPayload{
		Token:    token,
		Title:    title,
		Content:  content,
		Template: "txt",
		Topic:    topic,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost,
		"https://www.pushplus.plus/send", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("请求 pushplus 失败（网络或超时）")
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var pr PushPlusResponse
	if err := json.Unmarshal(raw, &pr); err != nil {
		return fmt.Errorf("pushplus 响应解析失败（HTTP %d）", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || pr.Code != 200 {
		return fmt.Errorf("pushplus 返回错误 HTTP=%d code=%d", resp.StatusCode, pr.Code)
	}
	return nil
}

func (s *Server) notify(event, title, content string) {
	cfg := currentPushConfig()
	if cfg == nil {
		return
	}
	on := false
	switch event {
	case "task_done":
		on = cfg.Events.TaskDone
	case "task_fail":
		on = cfg.Events.TaskFail
	case "login_expired":
		on = cfg.Events.LoginExpired
	}
	if !on {
		return
	}
	evLabel := pushEventLabel(event)
	if cfg.barkOn() {
		level := "active"
		if event == "login_expired" || event == "task_fail" {
			level = "timeSensitive"
		}
		if err := sendBarkRich(cfg.effectiveBarkURL(), barkPayload{
			Title: title, Body: content, Group: "CloudGrow", Icon: barkHuaweiIcon, Level: level,
		}); err != nil {
			svcLog("[推送] Bark 发送失败（%s）：%v", evLabel, err)
		} else {
			svcLog("[推送] Bark 已发送（%s）：%s", evLabel, title)
		}
	}
	if cfg.pushPlusOn() {
		if err := sendPushPlus(cfg.effectivePushPlusToken(), title, content, cfg.Topic); err != nil {
			svcLog("[推送] PushPlus 发送失败（%s）：%v", evLabel, err)
		} else {
			svcLog("[推送] PushPlus 已发送（%s）：%s", evLabel, title)
		}
	}
	s.dispatchExtraChannels(cfg, evLabel, title, content, event == "login_expired" || event == "task_fail")
}

// ---- HTTP handlers ----

func (s *Server) handlePushPlusGet(w http.ResponseWriter, r *http.Request) {
	cfg := currentPushConfig()
	barkKey := strings.TrimSpace(cfg.BarkKey)
	if barkKey == "" && isBarkURL(cfg.Token) {
		_, barkKey, _ = parseBarkInput(cfg.Token, cfg.BarkServer)
	}
	ppTok := cfg.effectivePushPlusToken()
	barkSrv := strings.TrimSpace(cfg.BarkServer)
	if barkSrv == "" {
		barkSrv = defaultBarkServer
	}

	feishuResp := map[string]any{
		"enabled":        false,
		"configured":     false,
		"has_webhook":    false,
		"webhook_masked": "",
		"has_secret":     false,
		"msg_type":       "card",
	}
	if cfg.Feishu != nil {
		mt := strings.ToLower(strings.TrimSpace(cfg.Feishu.MsgType))
		if mt != "text" {
			mt = "card"
		}
		feishuResp["enabled"] = cfg.Feishu.Enabled
		feishuResp["configured"] = cfg.feishuConfigured()
		feishuResp["has_webhook"] = strings.TrimSpace(cfg.Feishu.WebhookURL) != ""
		feishuResp["webhook_masked"] = maskWebhookURL(cfg.Feishu.WebhookURL)
		feishuResp["has_secret"] = strings.TrimSpace(cfg.Feishu.Secret) != ""
		feishuResp["msg_type"] = mt
	}

	emailResp := map[string]any{
		"enabled":      false,
		"configured":   false,
		"preset":       "qq",
		"host":         "",
		"port":         465,
		"ssl_mode":     "ssl",
		"username":     "",
		"has_password": false,
		"from":         "",
		"to":           "",
	}
	if cfg.Email != nil {
		ec := *cfg.Email
		normalizeEmailConfig(&ec)
		preset := ec.Preset
		if preset == "" {
			preset = "custom"
		}
		emailResp["enabled"] = ec.Enabled
		emailResp["configured"] = cfg.emailConfigured()
		emailResp["preset"] = preset
		emailResp["host"] = ec.Host
		emailResp["port"] = ec.Port
		emailResp["ssl_mode"] = ec.SSLMode
		emailResp["username"] = ec.Username
		emailResp["has_password"] = strings.TrimSpace(ec.Password) != ""
		emailResp["from"] = ec.From
		emailResp["to"] = ec.To
	}

	dingResp := map[string]any{
		"enabled":        false,
		"configured":     false,
		"has_webhook":    false,
		"webhook_masked": "",
		"has_secret":     false,
	}
	if cfg.DingTalk != nil {
		dingResp["enabled"] = cfg.DingTalk.Enabled
		dingResp["configured"] = cfg.dingTalkConfigured()
		dingResp["has_webhook"] = strings.TrimSpace(cfg.DingTalk.WebhookURL) != ""
		dingResp["webhook_masked"] = maskWebhookURL(cfg.DingTalk.WebhookURL)
		dingResp["has_secret"] = strings.TrimSpace(cfg.DingTalk.Secret) != ""
	}

	wecomResp := map[string]any{
		"enabled":        false,
		"configured":     false,
		"has_webhook":    false,
		"webhook_masked": "",
	}
	if cfg.WeCom != nil {
		wecomResp["enabled"] = cfg.WeCom.Enabled
		wecomResp["configured"] = cfg.weComConfigured()
		wecomResp["has_webhook"] = strings.TrimSpace(cfg.WeCom.WebhookURL) != ""
		wecomResp["webhook_masked"] = maskWebhookURL(cfg.WeCom.WebhookURL)
	}

	tgResp := map[string]any{
		"enabled":      false,
		"configured":   false,
		"has_token":    false,
		"token_masked": "",
		"chat_id":      "",
		"api_base":     defaultTelegramAPIBase,
	}
	if cfg.Telegram != nil {
		apiBase := strings.TrimSpace(cfg.Telegram.APIBase)
		if apiBase == "" {
			apiBase = defaultTelegramAPIBase
		}
		tgResp["enabled"] = cfg.Telegram.Enabled
		tgResp["configured"] = cfg.telegramConfigured()
		tgResp["has_token"] = strings.TrimSpace(cfg.Telegram.BotToken) != ""
		tgResp["token_masked"] = maskToken(cfg.Telegram.BotToken)
		tgResp["chat_id"] = strings.TrimSpace(cfg.Telegram.ChatID)
		tgResp["api_base"] = apiBase
	}

	activeNames := cfg.activeChannelNames()
	if activeNames == nil {
		activeNames = []string{}
	}

	writeJSON(w, map[string]any{
		"enabled":         cfg.anyChannelOn(),
		"active_count":    len(activeNames),
		"active_channels": activeNames,
		"topic":           cfg.Topic,
		"events":          cfg.Events,
		"has_token":       cfg.anyChannelConfigured(),
		"token_masked":    maskToken(ppTok),
		"bark": map[string]any{
			"enabled":    cfg.barkOn() || (cfg.BarkEnabled != nil && *cfg.BarkEnabled),
			"server":     barkSrv,
			"has_key":    barkKey != "",
			"key_masked": maskToken(barkKey),
		},
		"pushplus": map[string]any{
			"enabled":      cfg.pushPlusOn() || (cfg.PushPlusEnabled != nil && *cfg.PushPlusEnabled),
			"has_token":    ppTok != "",
			"token_masked": maskToken(ppTok),
			"topic":        cfg.Topic,
		},
		"feishu":     feishuResp,
		"email":      emailResp,
		"dingtalk":   dingResp,
		"wecom":      wecomResp,
		"telegram":   tgResp,
		"serverchan": serverChanPublicConfig(cfg),
		"webhook":    webhookPublicConfig(cfg),
	})
}

func (s *Server) handlePushPlusSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req struct {
		Channel         string `json:"channel"` // "" | "bark" | "pushplus" | "feishu" | "email" | "dingtalk" | "wecom" | "telegram" | "events"
		Token           string `json:"token"`
		ClearToken      bool   `json:"clear_token"`
		ClearBark       bool   `json:"clear_bark"`
		ClearPushPlus   bool   `json:"clear_pushplus"`
		ClearFeishu     bool   `json:"clear_feishu"`
		ClearEmail      bool   `json:"clear_email"`
		ClearDingTalk   bool   `json:"clear_dingtalk"`
		ClearWeCom      bool   `json:"clear_wecom"`
		ClearTelegram   bool   `json:"clear_telegram"`
		ClearServerChan bool   `json:"clear_serverchan"`
		ClearWebhook    bool   `json:"clear_webhook"`
		ServerChan      *struct {
			Enabled *bool  `json:"enabled"`
			SendKey string `json:"sendkey"`
			Channel string `json:"channel"`
			NoIP    *bool  `json:"noip"`
		} `json:"serverchan"`
		Webhook *struct {
			Enabled      *bool   `json:"enabled"`
			URL          string  `json:"url"`
			Method       string  `json:"method"`
			ContentType  string  `json:"content_type"`
			Headers      string  `json:"headers"`
			ClearHeaders bool    `json:"clear_headers"`
			BodyTemplate *string `json:"body_template"`
			Secret       string  `json:"secret"`
			ClearSecret  bool    `json:"clear_secret"`
		} `json:"webhook"`
		Enabled         *bool   `json:"enabled"`
		BarkKey         string  `json:"bark_key"`
		BarkServer      string  `json:"bark_server"`
		BarkEnabled     *bool   `json:"bark_enabled"`
		PushPlusEnabled *bool   `json:"pushplus_enabled"`
		Topic           *string `json:"topic"`
		Feishu          *struct {
			Enabled     *bool  `json:"enabled"`
			WebhookURL  string `json:"webhook_url"`
			Secret      string `json:"secret"`
			ClearSecret bool   `json:"clear_secret"`
			MsgType     string `json:"msg_type"`
		} `json:"feishu"`
		Email *struct {
			Enabled  *bool  `json:"enabled"`
			Preset   string `json:"preset"`
			Host     string `json:"host"`
			Port     int    `json:"port"`
			SSLMode  string `json:"ssl_mode"`
			Username string `json:"username"`
			Password string `json:"password"`
			From     string `json:"from"`
			To       string `json:"to"`
		} `json:"email"`
		DingTalk *struct {
			Enabled     *bool  `json:"enabled"`
			WebhookURL  string `json:"webhook_url"`
			Secret      string `json:"secret"`
			ClearSecret bool   `json:"clear_secret"`
		} `json:"dingtalk"`
		WeCom *struct {
			Enabled    *bool  `json:"enabled"`
			WebhookURL string `json:"webhook_url"`
		} `json:"wecom"`
		Telegram *struct {
			Enabled  *bool  `json:"enabled"`
			BotToken string `json:"bot_token"`
			ChatID   string `json:"chat_id"`
			APIBase  string `json:"api_base"`
		} `json:"telegram"`
		Events *struct {
			TaskDone     bool `json:"task_done"`
			TaskFail     bool `json:"task_fail"`
			LoginExpired bool `json:"login_expired"`
		} `json:"events"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}

	cfg := clonePushConfig(currentPushConfig())
	// If legacy Token was a Bark URL, migrate cleanly so clearing/saving stays isolated.
	if isBarkURL(cfg.Token) {
		if srv, key, err := parseBarkInput(cfg.Token, cfg.BarkServer); err == nil && key != "" {
			if cfg.BarkKey == "" {
				cfg.BarkKey = key
				cfg.BarkServer = srv
			}
		}
		cfg.Token = ""
	}

	if req.ClearBark {
		cfg.BarkKey = ""
		if isBarkURL(cfg.Token) {
			cfg.Token = ""
		}
	}
	if req.ClearPushPlus || req.ClearToken {
		cfg.Token = ""
		if req.ClearToken && req.Channel == "" {
			cfg.BarkKey = ""
		}
	}
	if req.ClearFeishu {
		cfg.Feishu = nil
	}
	if req.ClearEmail {
		cfg.Email = nil
	}
	if req.ClearDingTalk {
		cfg.DingTalk = nil
	}
	if req.ClearWeCom {
		cfg.WeCom = nil
	}
	if req.ClearTelegram {
		cfg.Telegram = nil
	}
	if req.ClearServerChan {
		cfg.ServerChan = nil
	}
	if req.ClearWebhook {
		cfg.Webhook = nil
	}
	if req.Webhook != nil {
		if cfg.Webhook == nil {
			cfg.Webhook = &webhookConfig{}
		}
		if rawURL := strings.TrimSpace(req.Webhook.URL); rawURL != "" {
			validURL, err := validateWebhookEndpointURL(rawURL)
			if err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			cfg.Webhook.URL = validURL
		}
		if req.Webhook.Method != "" || cfg.Webhook.Method == "" {
			method, err := normalizeWebhookMethod(req.Webhook.Method)
			if err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			cfg.Webhook.Method = method
		}
		if req.Webhook.ContentType != "" || cfg.Webhook.ContentType == "" {
			ct, err := normalizeWebhookContentType(req.Webhook.ContentType)
			if err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			cfg.Webhook.ContentType = ct
		}
		if req.Webhook.ClearHeaders {
			cfg.Webhook.Headers = ""
		} else if hdrs := strings.TrimSpace(req.Webhook.Headers); hdrs != "" {
			if _, err := parseWebhookHeaders(hdrs); err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			cfg.Webhook.Headers = hdrs
		}
		if req.Webhook.BodyTemplate != nil {
			cfg.Webhook.BodyTemplate = strings.TrimSpace(*req.Webhook.BodyTemplate)
		}
		if err := validateWebhookBodyTemplate(cfg.Webhook.Method, cfg.Webhook.ContentType, cfg.Webhook.BodyTemplate); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		if req.Webhook.ClearSecret {
			cfg.Webhook.Secret = ""
		} else if sec := strings.TrimSpace(req.Webhook.Secret); sec != "" {
			cfg.Webhook.Secret = sec
		}
		if req.Webhook.Enabled != nil {
			cfg.Webhook.Enabled = *req.Webhook.Enabled
		}
		if cfg.Webhook.Enabled && strings.TrimSpace(cfg.Webhook.URL) == "" {
			writeJSON(w, map[string]any{"error": "请先填写通用 Webhook 地址再启用"})
			return
		}
	}
	if req.ServerChan != nil {
		if cfg.ServerChan == nil {
			cfg.ServerChan = &serverChanConfig{}
		}
		if key := strings.TrimSpace(req.ServerChan.SendKey); key != "" {
			if _, err := serverChanURL(key); err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			cfg.ServerChan.SendKey = key
		}
		cfg.ServerChan.Channel = strings.TrimSpace(req.ServerChan.Channel)
		if req.ServerChan.NoIP != nil {
			cfg.ServerChan.NoIP = *req.ServerChan.NoIP
		}
		if req.ServerChan.Enabled != nil {
			cfg.ServerChan.Enabled = *req.ServerChan.Enabled
		}
		if cfg.ServerChan.Enabled && strings.TrimSpace(cfg.ServerChan.SendKey) == "" {
			writeJSON(w, map[string]any{"error": "请先填写 Server酱 SendKey 再启用"})
			return
		}
	}

	// Handle Bark updates cleanly (accepts key-only OR full URL!)
	if req.BarkKey != "" || req.BarkServer != "" {
		curSrv := cfg.BarkServer
		if req.BarkServer != "" {
			curSrv = req.BarkServer
		}
		if req.BarkKey != "" {
			srv, key, err := parseBarkInput(req.BarkKey, curSrv)
			if err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			cfg.BarkServer = srv
			cfg.BarkKey = key
		} else {
			srv, _, err := parseBarkInput("", curSrv)
			if err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			cfg.BarkServer = srv
		}
	}
	if req.BarkEnabled != nil {
		b := *req.BarkEnabled
		cfg.BarkEnabled = &b
	}

	// Handle PushPlus updates
	if t := strings.TrimSpace(req.Token); t != "" {
		if isBarkURL(t) && req.Channel != "pushplus" {
			srv, key, err := parseBarkInput(t, cfg.BarkServer)
			if err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			cfg.BarkServer = srv
			cfg.BarkKey = key
		} else {
			cfg.Token = t
		}
	}
	if req.Topic != nil {
		cfg.Topic = strings.TrimSpace(*req.Topic)
	}
	if req.PushPlusEnabled != nil {
		b := *req.PushPlusEnabled
		cfg.PushPlusEnabled = &b
	}

	// Handle Feishu updates
	if req.Feishu != nil {
		if cfg.Feishu == nil {
			cfg.Feishu = &feishuConfig{}
		}
		if u := strings.TrimSpace(req.Feishu.WebhookURL); u != "" {
			valid, err := validateHTTPURL(u, "飞书 Webhook 地址")
			if err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			cfg.Feishu.WebhookURL = valid
		}
		if req.Feishu.ClearSecret {
			cfg.Feishu.Secret = ""
		} else if sec := strings.TrimSpace(req.Feishu.Secret); sec != "" {
			cfg.Feishu.Secret = sec
		}
		if mt := strings.ToLower(strings.TrimSpace(req.Feishu.MsgType)); mt == "card" || mt == "text" {
			cfg.Feishu.MsgType = mt
		}
		if req.Feishu.Enabled != nil {
			cfg.Feishu.Enabled = *req.Feishu.Enabled
		}
	}

	// Handle Email SMTP updates
	if req.Email != nil {
		if cfg.Email == nil {
			cfg.Email = &emailConfig{}
		}
		if p := strings.TrimSpace(req.Email.Preset); p != "" {
			cfg.Email.Preset = strings.ToLower(p)
		}
		if h := strings.TrimSpace(req.Email.Host); h != "" {
			if strings.ContainsAny(h, " \t\r\n/") {
				writeJSON(w, map[string]any{"error": "SMTP 服务器地址格式无效（只需填写域名，如 smtp.qq.com）"})
				return
			}
			cfg.Email.Host = h
		}
		if req.Email.Port != 0 {
			if req.Email.Port < 1 || req.Email.Port > 65535 {
				writeJSON(w, map[string]any{"error": "SMTP 端口范围需在 1 ~ 65535 之间"})
				return
			}
			cfg.Email.Port = req.Email.Port
		}
		if sm := strings.ToLower(strings.TrimSpace(req.Email.SSLMode)); sm == "ssl" || sm == "starttls" || sm == "none" {
			cfg.Email.SSLMode = sm
		}
		if u := strings.TrimSpace(req.Email.Username); u != "" {
			cfg.Email.Username = u
		}
		if pw := strings.TrimSpace(req.Email.Password); pw != "" {
			cfg.Email.Password = pw
		}
		cfg.Email.From = strings.TrimSpace(req.Email.From)
		cfg.Email.To = strings.TrimSpace(req.Email.To)
		if cfg.Email.To != "" {
			if _, err := parseEmailRecipients(cfg.Email.To, cfg.Email.Username); err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
		}
		if req.Email.Enabled != nil {
			cfg.Email.Enabled = *req.Email.Enabled
		}
		normalizeEmailConfig(cfg.Email)
	}

	// Handle DingTalk updates
	if req.DingTalk != nil {
		if cfg.DingTalk == nil {
			cfg.DingTalk = &dingTalkConfig{}
		}
		if u := strings.TrimSpace(req.DingTalk.WebhookURL); u != "" {
			valid, err := validateHTTPURL(u, "钉钉 Webhook 地址")
			if err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			cfg.DingTalk.WebhookURL = valid
		}
		if req.DingTalk.ClearSecret {
			cfg.DingTalk.Secret = ""
		} else if sec := strings.TrimSpace(req.DingTalk.Secret); sec != "" {
			cfg.DingTalk.Secret = sec
		}
		if req.DingTalk.Enabled != nil {
			cfg.DingTalk.Enabled = *req.DingTalk.Enabled
		}
	}

	// Handle WeCom updates
	if req.WeCom != nil {
		if cfg.WeCom == nil {
			cfg.WeCom = &weComConfig{}
		}
		if u := strings.TrimSpace(req.WeCom.WebhookURL); u != "" {
			valid, err := validateHTTPURL(u, "企业微信 Webhook 地址")
			if err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			cfg.WeCom.WebhookURL = valid
		}
		if req.WeCom.Enabled != nil {
			cfg.WeCom.Enabled = *req.WeCom.Enabled
		}
	}

	// Handle Telegram updates
	if req.Telegram != nil {
		if cfg.Telegram == nil {
			cfg.Telegram = &telegramConfig{}
		}
		if tok := strings.TrimSpace(req.Telegram.BotToken); tok != "" {
			cfg.Telegram.BotToken = tok
		}
		if cid := strings.TrimSpace(req.Telegram.ChatID); cid != "" {
			cfg.Telegram.ChatID = cid
		}
		if base := strings.TrimSpace(req.Telegram.APIBase); base != "" {
			valid, err := validateHTTPURL(base, "Telegram API 地址")
			if err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			cfg.Telegram.APIBase = strings.TrimRight(valid, "/")
		} else {
			cfg.Telegram.APIBase = defaultTelegramAPIBase
		}
		if req.Telegram.Enabled != nil {
			cfg.Telegram.Enabled = *req.Telegram.Enabled
		}
	}

	if req.Enabled != nil {
		cfg.Enabled = *req.Enabled
	}
	cfg.Enabled = cfg.anyChannelOn()

	if req.Events != nil {
		cfg.Events = pushPlusEvents{
			TaskDone:     req.Events.TaskDone,
			TaskFail:     req.Events.TaskFail,
			LoginExpired: req.Events.LoginExpired,
		}
	}
	if err := savePushPlusConfig(&cfg); err != nil {
		writeJSON(w, map[string]any{"error": "保存失败: " + err.Error()})
		return
	}
	active := cfg.activeChannelNames()
	if len(active) == 0 {
		svcLog("[推送] 推送配置已更新（当前未启用任何通道）")
	} else {
		svcLog("[推送] 推送配置已更新（已启用：%s）", strings.Join(active, " / "))
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) handlePushPlusTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req struct {
		Channel string `json:"channel"` // "" | "feishu" | "email" | "dingtalk" | "wecom" | "telegram" | "bark" | "pushplus"
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req)

	cfg := currentPushConfig()
	nowStr := time.Now().Format("2006-01-02 15:04:05")

	switch req.Channel {
	case "webhook":
		if !cfg.webhookConfigured() {
			writeJSON(w, map[string]any{"error": "请先填写并保存通用 Webhook 地址"})
			return
		}
		title := "CloudGrow · Webhook 测试推送"
		content := fmt.Sprintf("这是一条测试消息。\n发送时间：%s\n通用 Webhook 推送通道配置正确。", nowStr)
		if err := sendWebhook(cfg.Webhook, "测试推送", title, content, false); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		svcLog("[推送] Webhook 测试推送发送成功")
		writeJSON(w, map[string]any{"ok": true, "msg": "Webhook 测试推送已发送，请查看接收端"})
		return
	case "serverchan":
		if !cfg.serverChanConfigured() {
			writeJSON(w, map[string]any{"error": "请先填写并保存 Server酱 SendKey"})
			return
		}
		if err := sendServerChan(cfg.ServerChan, "CloudGrow · Server酱 测试", "这是一条测试消息。\n发送时间："+nowStr); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		svcLog("[推送] Server酱 测试推送发送成功")
		writeJSON(w, map[string]any{"ok": true, "msg": "Server酱 测试推送已发送，请查看接收端"})
		return
	case "feishu":
		if !cfg.feishuConfigured() {
			writeJSON(w, map[string]any{"error": "请先填写并保存飞书 Webhook 地址"})
			return
		}
		title := "CloudGrow · 飞书测试推送"
		content := fmt.Sprintf("这是一条测试消息。\n发送时间：%s\n飞书机器人配置正确，后续任务战报与掉线提醒将推送至此群。", nowStr)
		if err := sendFeishu(cfg.Feishu, title, content, false); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		svcLog("[推送] 飞书测试推送发送成功")
		writeJSON(w, map[string]any{"ok": true, "msg": "飞书测试推送已发送，请查看飞书群消息"})
		return

	case "email":
		if !cfg.emailConfigured() {
			writeJSON(w, map[string]any{"error": "请先填写并保存 SMTP 服务器、发件账号与授权码"})
			return
		}
		title := "【CloudGrow】邮箱 SMTP 测试推送"
		content := fmt.Sprintf("这是一条测试邮件。\n\n发送时间：%s\n邮箱 SMTP 通道工作正常，后续巡航战报与掉线提醒将发送至此邮箱。", nowStr)
		if err := sendEmailSMTP(cfg.Email, title, content); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		svcLog("[推送] 邮箱 SMTP 测试推送发送成功")
		writeJSON(w, map[string]any{"ok": true, "msg": "测试邮件已发送，请检查收件箱（如未收到请留意垃圾箱）"})
		return

	case "dingtalk":
		if !cfg.dingTalkConfigured() {
			writeJSON(w, map[string]any{"error": "请先填写并保存钉钉 Webhook 地址"})
			return
		}
		title := "CloudGrow · 钉钉测试推送"
		content := fmt.Sprintf("这是一条测试消息。\n发送时间：%s\n钉钉机器人配置正确。", nowStr)
		if err := sendDingTalk(cfg.DingTalk, title, content); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		svcLog("[推送] 钉钉测试推送发送成功")
		writeJSON(w, map[string]any{"ok": true, "msg": "钉钉测试推送已发送，请查看钉钉群消息"})
		return

	case "wecom":
		if !cfg.weComConfigured() {
			writeJSON(w, map[string]any{"error": "请先填写并保存企业微信 Webhook 地址"})
			return
		}
		title := "CloudGrow · 企业微信测试推送"
		content := fmt.Sprintf("这是一条测试消息。\n发送时间：%s\n企业微信机器人配置正确。", nowStr)
		if err := sendWeCom(cfg.WeCom, title, content); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		svcLog("[推送] 企业微信测试推送发送成功")
		writeJSON(w, map[string]any{"ok": true, "msg": "企业微信测试推送已发送，请查看群消息"})
		return

	case "telegram":
		if !cfg.telegramConfigured() {
			writeJSON(w, map[string]any{"error": "请先填写并保存 Telegram Bot Token 与 Chat ID"})
			return
		}
		title := "CloudGrow · Telegram 测试推送"
		content := fmt.Sprintf("发送时间：%s\nTelegram Bot 推送配置正确。", nowStr)
		if err := sendTelegram(cfg.Telegram, title, content); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		svcLog("[推送] Telegram 测试推送发送成功")
		writeJSON(w, map[string]any{"ok": true, "msg": "Telegram 测试推送已发送"})
		return

	case "bark":
		ep := cfg.effectiveBarkURL()
		if ep == "" {
			writeJSON(w, map[string]any{"error": "请先填写并保存 Bark Key"})
			return
		}
		if err := sendBarkRich(ep, barkPayload{
			Title: "📱 CloudGrow · Bark 测试推送",
			Body:  fmt.Sprintf("发送时间：%s\nBark 通道工作正常，会话掉线时会使用强提醒推送。", nowStr),
			Group: "CloudGrow",
			Icon:  barkHuaweiIcon,
			Level: "active",
		}); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		svcLog("[推送] Bark 测试推送发送成功")
		writeJSON(w, map[string]any{"ok": true, "msg": "Bark 测试推送已发送，请查看手机通知"})
		return

	case "pushplus":
		tok := cfg.effectivePushPlusToken()
		if tok == "" {
			writeJSON(w, map[string]any{"error": "请先填写并保存 PushPlus Token"})
			return
		}
		title := "【CloudGrow】PushPlus 测试推送"
		content := fmt.Sprintf("这是一条测试消息。\n\n发送时间：%s\nPushPlus 配置正确。", nowStr)
		if err := sendPushPlus(tok, title, content, cfg.Topic); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		svcLog("[推送] PushPlus 测试推送发送成功")
		writeJSON(w, map[string]any{"ok": true, "msg": "PushPlus 测试推送已发送，请查看微信"})
		return
	}

	// Default: test whichever configured channel(s) exist
	var sentAny bool
	if cfg.webhookConfigured() {
		if err := sendWebhook(cfg.Webhook, "测试推送", "CloudGrow · 测试推送", "发送时间："+nowStr, false); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		sentAny = true
	}
	if cfg.serverChanConfigured() {
		if err := sendServerChan(cfg.ServerChan, "CloudGrow · 测试推送", "发送时间："+nowStr); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		sentAny = true
	}
	if cfg.feishuConfigured() {
		if err := sendFeishu(cfg.Feishu, "CloudGrow · 测试推送", "发送时间："+nowStr, false); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		sentAny = true
	}
	if cfg.emailConfigured() {
		if err := sendEmailSMTP(cfg.Email, "【CloudGrow】测试推送", "发送时间："+nowStr); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		sentAny = true
	}
	if cfg.dingTalkConfigured() {
		if err := sendDingTalk(cfg.DingTalk, "CloudGrow · 测试推送", "发送时间："+nowStr); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		sentAny = true
	}
	if cfg.weComConfigured() {
		if err := sendWeCom(cfg.WeCom, "CloudGrow · 测试推送", "发送时间："+nowStr); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		sentAny = true
	}
	if cfg.telegramConfigured() {
		if err := sendTelegram(cfg.Telegram, "CloudGrow · 测试推送", "发送时间："+nowStr); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		sentAny = true
	}
	if ep := cfg.effectiveBarkURL(); ep != "" {
		if err := sendBarkRich(ep, barkPayload{
			Title: "📱 CloudGrow · 测试推送",
			Body:  fmt.Sprintf("发送时间：%s\n通知推送配置正确。", nowStr),
			Group: "CloudGrow",
			Icon:  barkHuaweiIcon,
			Level: "active",
		}); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		sentAny = true
	}
	if tok := cfg.effectivePushPlusToken(); tok != "" {
		if err := sendPushPlus(tok, "【CloudGrow】测试推送", "发送时间："+nowStr, cfg.Topic); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		sentAny = true
	}
	if !sentAny {
		writeJSON(w, map[string]any{"error": "尚未配置任何推送通道"})
		return
	}
	svcLog("[推送] 测试推送发送成功")
	writeJSON(w, map[string]any{"ok": true, "msg": "测试推送已发送"})
}

func maskToken(t string) string {
	r := []rune(strings.TrimSpace(t))
	if len(r) == 0 {
		return ""
	}
	if len(r) <= 4 {
		return strings.Repeat("*", len(r))
	}
	if len(r) <= 8 {
		return strings.Repeat("*", len(r)-4) + string(r[len(r)-4:])
	}
	return string(r[:4]) + strings.Repeat("*", len(r)-8) + string(r[len(r)-4:])
}
