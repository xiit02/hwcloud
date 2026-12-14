package web

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestFeishuSignCardTextAndErrorSanitization(t *testing.T) {
	// Verify Feishu official HMAC-SHA256(key="ts\nsecret", data="") signature determinism.
	sig := computeFeishuSign("demo-secret", 1700000000)
	if sig == "" {
		t.Fatal("expected non-empty feishu signature")
	}
	if _, err := base64.StdEncoding.DecodeString(sig); err != nil {
		t.Fatalf("feishu signature is not valid base64: %v", err)
	}

	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })

	var captured map[string]any
	http.DefaultTransport = notifyMock(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "open.feishu.cn" {
			t.Fatalf("unexpected host: %s", r.URL.Host)
		}
		if err := json.NewDecoder(r.Body).Decode(&captured); err != nil {
			t.Fatal(err)
		}
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(`{"code":0,"msg":"success"}`)),
			Header:     make(http.Header),
		}, nil
	})

	cfg := &feishuConfig{
		Enabled:    true,
		WebhookURL: "https://open.feishu.cn/open-apis/bot/v2/hook/FAKE-HOOK-SECRET-9999",
		Secret:     "FEISHU_SECRET_ABC",
		MsgType:    "card",
	}
	if err := sendFeishu(cfg, "掉线告警", "请重新登录", true); err != nil {
		t.Fatalf("sendFeishu card failed: %v", err)
	}
	if captured["msg_type"] != "interactive" {
		t.Fatalf("expected interactive card, got %v", captured["msg_type"])
	}
	if captured["timestamp"] == "" || captured["sign"] == "" {
		t.Fatalf("expected timestamp and sign in signed request: %v", captured)
	}
	card, _ := captured["card"].(map[string]any)
	hdr, _ := card["header"].(map[string]any)
	if hdr["template"] != "red" {
		t.Fatalf("expected red alert template, got %v", hdr["template"])
	}
	if err := sendFeishu(cfg, "每日任务 已提交，等待同步", "账号：fixture\n任务结果：完成 1 · 待同步 1 · 失败 0\n⏳ Star：等待平台确认", false); err != nil {
		t.Fatal(err)
	}
	card = captured["card"].(map[string]any)
	if card["header"].(map[string]any)["template"] != "orange" {
		t.Fatal("waiting card must be orange")
	}
	elements := card["elements"].([]any)
	if _, ok := elements[0].(map[string]any)["fields"]; !ok {
		t.Fatal("missing two-column card summary")
	}

	// Plain text mode
	captured = nil
	cfg.MsgType = "text"
	if err := sendFeishu(cfg, "测试标题", "测试内容", false); err != nil {
		t.Fatalf("sendFeishu text failed: %v", err)
	}
	if captured["msg_type"] != "text" {
		t.Fatalf("expected text msg_type, got %v", captured["msg_type"])
	}

	// Error must never leak secret or hook URL even if reflected by server.
	http.DefaultTransport = notifyMock(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: 400,
			Body:       io.NopCloser(strings.NewReader(`{"code":19021,"msg":"bad FEISHU_SECRET_ABC FAKE-HOOK-SECRET-9999"}`)),
			Header:     make(http.Header),
		}, nil
	})
	err := sendFeishu(cfg, "t", "c", false)
	if err == nil {
		t.Fatal("expected error on HTTP 400")
	}
	if strings.Contains(err.Error(), "FEISHU_SECRET_ABC") || strings.Contains(err.Error(), "FAKE-HOOK-SECRET-9999") {
		t.Fatalf("secret leaked in feishu error: %v", err)
	}
}

func TestDingTalkWeComAndTelegramSenders(t *testing.T) {
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })

	// 1. DingTalk with HMAC signing
	var dingQuery string
	var dingBody map[string]any
	http.DefaultTransport = notifyMock(func(r *http.Request) (*http.Response, error) {
		dingQuery = r.URL.RawQuery
		_ = json.NewDecoder(r.Body).Decode(&dingBody)
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(`{"errcode":0,"errmsg":"ok"}`)),
			Header:     make(http.Header),
		}, nil
	})
	err := sendDingTalk(&dingTalkConfig{
		Enabled:    true,
		WebhookURL: "https://oapi.dingtalk.com/robot/send?access_token=DING_TOK_123",
		Secret:     "SEC_DING_DEMO",
	}, "巡航完成", "第一行\n第二行")
	if err != nil {
		t.Fatalf("sendDingTalk failed: %v", err)
	}
	if !strings.Contains(dingQuery, "timestamp=") || !strings.Contains(dingQuery, "sign=") {
		t.Fatalf("expected signed dingtalk query, got %q", dingQuery)
	}
	md, _ := dingBody["markdown"].(map[string]any)
	if !strings.Contains(md["text"].(string), "第一行  \n第二行") {
		t.Fatalf("expected markdown line break conversion, got %q", md["text"])
	}

	// 2. WeCom markdown + credential safety on error
	http.DefaultTransport = notifyMock(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(`{"errcode":93000,"errmsg":"invalid WECOM_KEY_999"}`)),
			Header:     make(http.Header),
		}, nil
	})
	err = sendWeCom(&weComConfig{
		Enabled:    true,
		WebhookURL: "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=WECOM_KEY_999",
	}, "标题", "内容")
	if err == nil || strings.Contains(err.Error(), "WECOM_KEY_999") {
		t.Fatalf("expected sanitized wecom error, got %v", err)
	}

	// 3. Telegram with custom reverse-proxy API base + token safety
	var tgURL string
	http.DefaultTransport = notifyMock(func(r *http.Request) (*http.Response, error) {
		tgURL = r.URL.String()
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":1}}`)),
			Header:     make(http.Header),
		}, nil
	})
	err = sendTelegram(&telegramConfig{
		Enabled:  true,
		BotToken: "123456:TG_SECRET_TOKEN",
		ChatID:   "987654321",
		APIBase:  "https://tg-proxy.example.com/",
	}, "通知", "正文")
	if err != nil {
		t.Fatalf("sendTelegram failed: %v", err)
	}
	if tgURL != "https://tg-proxy.example.com/bot123456:TG_SECRET_TOKEN/sendMessage" {
		t.Fatalf("unexpected telegram endpoint: %s", tgURL)
	}

	http.DefaultTransport = notifyMock(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("dial tcp 123456:TG_SECRET_TOKEN failed")
	})
	err = sendTelegram(&telegramConfig{
		Enabled:  true,
		BotToken: "123456:TG_SECRET_TOKEN",
		ChatID:   "987654321",
	}, "通知", "正文")
	if err == nil || strings.Contains(err.Error(), "TG_SECRET_TOKEN") {
		t.Fatalf("telegram token leaked in error: %v", err)
	}
}

func TestEmailSMTPHelpersAndErrorClassification(t *testing.T) {
	rcpts, err := parseEmailRecipients("a@example.com，b@example.com; c@example.com", "fallback@example.com")
	if err != nil || len(rcpts) != 3 || rcpts[0] != "a@example.com" || rcpts[2] != "c@example.com" {
		t.Fatalf("parseEmailRecipients failed: rcpts=%v err=%v", rcpts, err)
	}
	fallback, err := parseEmailRecipients("", "me@qq.com")
	if err != nil || len(fallback) != 1 || fallback[0] != "me@qq.com" {
		t.Fatalf("expected fallback recipient, got %v err=%v", fallback, err)
	}
	if _, err := parseEmailRecipients("not-an-email", ""); err == nil {
		t.Fatal("expected invalid email error")
	}

	raw := string(buildEmailMessage("me@qq.com", []string{"me@qq.com"}, "【CloudGrow】日常任务成功\r\nBcc:evil@x.com", "积分：1200\n全部完成"))
	if strings.Contains(raw, "\r\nBcc:") {
		t.Fatalf("CRLF header injection was not stripped: %s", raw)
	}
	if !strings.Contains(raw, "Subject: =?utf-8?b?") {
		t.Fatalf("expected RFC 2047 UTF-8 subject encoding: %s", raw)
	}
	parts := strings.SplitN(raw, "\r\n\r\n", 2)
	if len(parts) != 2 {
		t.Fatalf("invalid MIME message structure")
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(parts[1], "\r\n", ""))
	if err != nil || string(decoded) != "积分：1200\n全部完成" {
		t.Fatalf("unexpected decoded body: %q err=%v", string(decoded), err)
	}

	ec := &emailConfig{Host: "smtp.office365.com", Port: 587}
	normalizeEmailConfig(ec)
	if ec.SSLMode != "starttls" {
		t.Fatalf("expected 587 to default to starttls, got %q", ec.SSLMode)
	}

	eAuth := classifySMTPError("认证", errors.New("535 Error: authentication failed SECRET_PASS_123"))
	if !strings.Contains(eAuth.Error(), "授权码") || strings.Contains(eAuth.Error(), "SECRET_PASS_123") {
		t.Fatalf("unexpected auth error classification: %v", eAuth)
	}
}

func TestMultiChannelAPISaveGetMaskTestAndNotifyJobDone(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLOUDGROW_HOME", home)
	pointsCachePathOverride = filepath.Join(t.TempDir(), "points_cache.json")
	t.Cleanup(func() { pointsCachePathOverride = "" })

	dir := filepath.Join(home, "accounts", "hw_multi")
	os.MkdirAll(filepath.Join(dir, "state"), 0o700)
	os.WriteFile(filepath.Join(dir, "account.json"), []byte(`{"id":"hw_multi"}`), 0o600)

	pushCfgMu.Lock()
	pushCfg = nil
	pushCfgMu.Unlock()
	t.Cleanup(func() {
		pushCfgMu.Lock()
		pushCfg = nil
		pushCfgMu.Unlock()
	})

	s, err := NewServer("")
	if err != nil {
		t.Fatal(err)
	}

	postJSON := func(handler http.HandlerFunc, body map[string]any) map[string]any {
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/api/pushplus/save", bytes.NewReader(b))
		rec := httptest.NewRecorder()
		handler(rec, req)
		if rec.Code != 200 {
			t.Fatalf("unexpected status %d: %s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		return out
	}

	// Save all 5 new channels (Bark & PushPlus stay disabled/unconfigured).
	for _, payload := range []map[string]any{
		{
			"channel": "feishu",
			"feishu": map[string]any{
				"enabled":     true,
				"webhook_url": "https://open.feishu.cn/open-apis/bot/v2/hook/FEISHU-RAW-TOKEN-1234",
				"secret":      "FEISHU-RAW-SEC",
				"msg_type":    "card",
			},
		},
		{
			"channel": "email",
			"email": map[string]any{
				"enabled":  true,
				"preset":   "qq",
				"host":     "smtp.qq.com",
				"port":     465,
				"ssl_mode": "ssl",
				"username": "demo@qq.com",
				"password": "QQ-AUTH-PASSWORD-RAW",
				"to":       "recv@qq.com",
			},
		},
		{
			"channel": "dingtalk",
			"dingtalk": map[string]any{
				"enabled":     true,
				"webhook_url": "https://oapi.dingtalk.com/robot/send?access_token=DING-RAW-TOK-8888",
				"secret":      "SEC-DING-RAW",
			},
		},
		{
			"channel": "wecom",
			"wecom": map[string]any{
				"enabled":     true,
				"webhook_url": "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=WECOM-RAW-KEY-7777",
			},
		},
		{
			"channel": "telegram",
			"telegram": map[string]any{
				"enabled":   true,
				"bot_token": "999999:TG-RAW-BOT-TOKEN",
				"chat_id":   "-100123456",
				"api_base":  "https://api.telegram.org",
			},
		},
	} {
		res := postJSON(s.handlePushPlusSave, payload)
		if res["ok"] != true {
			t.Fatalf("save failed for %v: %v", payload["channel"], res)
		}
	}

	// Verify GET masks all credentials and never echoes raw secrets!
	getRec := httptest.NewRecorder()
	s.handlePushPlusGet(getRec, httptest.NewRequest(http.MethodGet, "/api/pushplus", nil))
	rawGet := getRec.Body.String()
	for _, secret := range []string{
		"FEISHU-RAW-TOKEN-1234", "FEISHU-RAW-SEC",
		"QQ-AUTH-PASSWORD-RAW",
		"DING-RAW-TOK-8888", "SEC-DING-RAW",
		"WECOM-RAW-KEY-7777",
		"TG-RAW-BOT-TOKEN",
	} {
		if strings.Contains(rawGet, secret) {
			t.Fatalf("raw secret %q leaked in GET /api/pushplus response: %s", secret, rawGet)
		}
	}
	var getOut map[string]any
	if err := json.Unmarshal(getRec.Body.Bytes(), &getOut); err != nil {
		t.Fatal(err)
	}
	if int(getOut["active_count"].(float64)) != 5 {
		t.Fatalf("expected active_count=5, got %v", getOut["active_count"])
	}

	// Verify notifyJobDone dispatches to ALL 5 new channels when Bark & PushPlus are OFF!
	oldTransport := http.DefaultTransport
	oldSMTP := sendSMTPFn
	oldGrow := newGrowNotifySession
	oldOld := newNotifySession
	t.Cleanup(func() {
		http.DefaultTransport = oldTransport
		sendSMTPFn = oldSMTP
		newGrowNotifySession = oldGrow
		newNotifySession = oldOld
	})

	newGrowNotifySession = func(dir string) (growNotifySession, error) {
		return beanFixture{value: 520}, nil
	}
	newNotifySession = func(dir string) (notifyBeanSession, error) {
		return beanFixture{value: 520}, nil
	}

	hits := map[string]int{}
	http.DefaultTransport = notifyMock(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Host {
		case "open.feishu.cn":
			hits["feishu"]++
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"code":0}`)), Header: make(http.Header)}, nil
		case "oapi.dingtalk.com":
			hits["dingtalk"]++
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"errcode":0}`)), Header: make(http.Header)}, nil
		case "qyapi.weixin.qq.com":
			hits["wecom"]++
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"errcode":0}`)), Header: make(http.Header)}, nil
		case "api.telegram.org":
			hits["telegram"]++
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true}`)), Header: make(http.Header)}, nil
		default:
			t.Fatalf("unexpected outbound host: %s", r.URL.Host)
			return nil, nil
		}
	})
	var smtpTitle, smtpBody string
	sendSMTPFn = func(cfg *emailConfig, title, content string) error {
		hits["email"]++
		smtpTitle = title
		smtpBody = content
		return nil
	}

	s.notifyJobDone(&jobNotify{
		Name:    "daily",
		Label:   "每日巡航",
		Account: "hw_multi",
		Result:  map[string]any{"ok": true},
	})

	for _, ch := range []string{"feishu", "email", "dingtalk", "wecom", "telegram"} {
		if hits[ch] != 1 {
			t.Fatalf("expected channel %s hit=1, got %v", ch, hits)
		}
	}
	if !strings.Contains(smtpTitle, "每日巡航 执行成功（无任务明细）") || !strings.Contains(smtpBody, "任务结果：执行成功（无任务明细）") {
		t.Fatalf("unexpected smtp message: title=%q body=%q", smtpTitle, smtpBody)
	}

	// Verify per-channel test endpoint & clear isolation
	for _, ch := range []string{"feishu", "email", "dingtalk", "wecom", "telegram"} {
		res := postJSON(s.handlePushPlusTest, map[string]any{"channel": ch})
		if res["ok"] != true {
			t.Fatalf("test endpoint failed for %s: %v", ch, res)
		}
	}
	postJSON(s.handlePushPlusSave, map[string]any{"channel": "feishu", "clear_feishu": true})
	if currentPushConfig().feishuConfigured() || !currentPushConfig().emailConfigured() {
		t.Fatal("clearing feishu should isolate and preserve email config")
	}
}

func TestEmailSMTPRealLoopbackLoginAuth(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var receivedData strings.Builder
	var sawAuthLogin, sawMailFrom, sawRcptTo bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		write := func(s string) { _, _ = conn.Write([]byte(s + "\r\n")) }
		write("220 mock.smtp.local ESMTP")
		inData := false
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			trimmed := strings.TrimRight(line, "\r\n")
			if inData {
				if trimmed == "." {
					inData = false
					write("250 2.0.0 OK queued")
					continue
				}
				receivedData.WriteString(line)
				continue
			}
			upper := strings.ToUpper(trimmed)
			switch {
			case strings.HasPrefix(upper, "EHLO") || strings.HasPrefix(upper, "HELO"):
				write("250-mock.smtp.local")
				write("250 AUTH LOGIN")
			case upper == "AUTH LOGIN":
				sawAuthLogin = true
				write("334 " + base64.StdEncoding.EncodeToString([]byte("Username:")))
				_, _ = r.ReadString('\n')
				write("334 " + base64.StdEncoding.EncodeToString([]byte("Password:")))
				_, _ = r.ReadString('\n')
				write("235 2.7.0 Authentication successful")
			case strings.HasPrefix(upper, "MAIL FROM:"):
				sawMailFrom = true
				write("250 OK")
			case strings.HasPrefix(upper, "RCPT TO:"):
				sawRcptTo = true
				write("250 OK")
			case upper == "DATA":
				inData = true
				write("354 Start mail input")
			case upper == "QUIT":
				write("221 Bye")
				return
			default:
				write("250 OK")
			}
		}
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	err = sendEmailSMTPReal(&emailConfig{
		Enabled:  true,
		Host:     host,
		Port:     port,
		SSLMode:  "none",
		Username: "sender@example.com",
		Password: "APP_AUTH_CODE_DEMO",
		To:       "target@example.com",
	}, "【CloudGrow】实机 SMTP 回环测试", "每日任务全部完成\n当前积分：1580")
	if err != nil {
		t.Fatalf("sendEmailSMTPReal loopback failed: %v", err)
	}
	<-done
	if !sawAuthLogin || !sawMailFrom || !sawRcptTo {
		t.Fatalf("missing SMTP phases: auth=%v mail=%v rcpt=%v", sawAuthLogin, sawMailFrom, sawRcptTo)
	}
	raw := receivedData.String()
	if !strings.Contains(raw, "From: CloudGrow <sender@example.com>") || !strings.Contains(raw, "To: target@example.com") {
		t.Fatalf("unexpected MIME headers: %s", raw)
	}
}
