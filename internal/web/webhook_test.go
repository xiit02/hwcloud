package web

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestWebhookURLAndHeadersValidation(t *testing.T) {
	if got, err := validateWebhookEndpointURL(" https://example.com/hook?title={{title}}&msg={{content}} "); err != nil || !strings.HasPrefix(got, "https://example.com/hook") {
		t.Fatalf("valid template URL rejected: %q %v", got, err)
	}
	for _, bad := range []string{"ftp://example.com/hook", "not-a-url", "https://{{title}}.example.com/hook"} {
		if _, err := validateWebhookEndpointURL(bad); err == nil {
			t.Fatalf("accepted invalid URL: %s", bad)
		}
	}
	hdrs, err := parseWebhookHeaders("Authorization: Bearer tok123\nX-Custom: val")
	if err != nil || hdrs["Authorization"] != "Bearer tok123" || hdrs["X-Custom"] != "val" {
		t.Fatalf("line headers parse failed: %+v %v", hdrs, err)
	}
	hdrs, err = parseWebhookHeaders(`{"Authorization":"Bearer json-tok","X-Env":"prod"}`)
	if err != nil || hdrs["Authorization"] != "Bearer json-tok" || hdrs["X-Env"] != "prod" {
		t.Fatalf("json headers parse failed: %+v %v", hdrs, err)
	}
	if masked := maskWebhookHeaderNames("X-B: secret1\nAuthorization: Bearer secret2"); masked != "Authorization, X-B" || strings.Contains(masked, "secret") {
		t.Fatalf("unexpected masked header names: %q", masked)
	}
	for _, bad := range []string{"NoColonHeader", `{"bad-json"`, ": empty-key"} {
		if _, err := parseWebhookHeaders(bad); err == nil {
			t.Fatalf("accepted malformed header: %s", bad)
		}
	}
}

func TestWebhookRequestModesAndSigning(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)

	// 1. Default JSON POST with custom headers and HMAC-SHA256 signature
	cfg := &webhookConfig{
		URL:     "https://hooks.example.com/notify/secret-token-1234",
		Method:  "POST",
		Headers: "Authorization: Bearer my-header-secret",
		Secret:  "my-signing-secret",
	}
	req, err := buildWebhookRequest(cfg, "任务完成", "标题", "第一行\n\"引号\"", false, now)
	if err != nil {
		t.Fatal(err)
	}
	if req.Method != http.MethodPost || req.Header.Get("Authorization") != "Bearer my-header-secret" {
		t.Fatalf("unexpected method/header: %s %q", req.Method, req.Header.Get("Authorization"))
	}
	rawBody, _ := io.ReadAll(req.Body)
	var payload map[string]any
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		t.Fatalf("invalid default json body: %v (%s)", err, string(rawBody))
	}
	if payload["title"] != "标题" || payload["content"] != "第一行\n\"引号\"" || payload["event"] != "任务完成" || payload["level"] != "info" || payload["source"] != "CloudGrow" {
		t.Fatalf("unexpected payload: %+v", payload)
	}
	ts := req.Header.Get("X-CloudGrow-Timestamp")
	mac := hmac.New(sha256.New, []byte(cfg.Secret))
	mac.Write([]byte(ts + "\n"))
	mac.Write(rawBody)
	wantSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if gotSig := req.Header.Get("X-CloudGrow-Signature"); gotSig != wantSig {
		t.Fatalf("signature mismatch: got %q want %q", gotSig, wantSig)
	}

	// 2. Custom JSON template safely escapes newlines and quotes
	tplCfg := &webhookConfig{
		URL:          "https://hooks.example.com/slack",
		Method:       "POST",
		ContentType:  "json",
		BodyTemplate: `{"text":"{{title}}\n{{content}}","lvl":"{{level}}"}`,
	}
	req, err = buildWebhookRequest(tplCfg, "告警", `标题 "A"`, "line1\nline2", true, now)
	if err != nil {
		t.Fatal(err)
	}
	rawBody, _ = io.ReadAll(req.Body)
	var custom map[string]any
	if err := json.Unmarshal(rawBody, &custom); err != nil {
		t.Fatalf("template produced invalid json: %v (%s)", err, string(rawBody))
	}
	if custom["text"] != "标题 \"A\"\nline1\nline2" || custom["lvl"] != "alert" {
		t.Fatalf("unexpected rendered template: %+v", custom)
	}

	// 3. Form POST
	formCfg := &webhookConfig{
		URL:         "https://hooks.example.com/form",
		Method:      "POST",
		ContentType: "form",
	}
	req, err = buildWebhookRequest(formCfg, "测试", "hello", "world", false, now)
	if err != nil {
		t.Fatal(err)
	}
	rawBody, _ = io.ReadAll(req.Body)
	vals, err := url.ParseQuery(string(rawBody))
	if err != nil || vals.Get("title") != "hello" || vals.Get("content") != "world" {
		t.Fatalf("unexpected form body: %s (%v)", string(rawBody), err)
	}

	// 4. GET with URL placeholders
	getCfg := &webhookConfig{
		URL:    "https://hooks.example.com/get?t={{title}}&c={{content}}",
		Method: "GET",
	}
	req, err = buildWebhookRequest(getCfg, "测试", "标题 A", "正文 B", false, now)
	if err != nil {
		t.Fatal(err)
	}
	if req.Method != http.MethodGet || req.Body != nil {
		t.Fatalf("GET request should not have body: %s %v", req.Method, req.Body)
	}
	if req.URL.Query().Get("t") != "标题 A" || req.URL.Query().Get("c") != "正文 B" {
		t.Fatalf("GET query placeholders not rendered: %s", req.URL.String())
	}
}

func TestWebhookDeliveryAndRedaction(t *testing.T) {
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	cfg := &webhookConfig{
		URL:     "https://hooks.example.com/notify/SUPER_SECRET_HOOK_TOKEN",
		Headers: "Authorization: Bearer SUPER_SECRET_HEADER",
		Secret:  "SUPER_SECRET_SIGN",
	}
	http.DefaultTransport = notifyMock(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 204, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	if err := sendWebhook(cfg, "测试", "标题", "正文", false); err != nil {
		t.Fatalf("204 No Content should succeed: %v", err)
	}

	http.DefaultTransport = notifyMock(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 500, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("SUPER_SECRET_HOOK_TOKEN"))}, nil
	})
	if err := sendWebhook(cfg, "测试", "标题", "正文", false); err == nil || strings.Contains(err.Error(), "SUPER_SECRET") {
		t.Fatalf("HTTP 500 missing or leaking error: %v", err)
	}

	http.DefaultTransport = notifyMock(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("dial failed: " + cfg.URL)
	})
	if err := sendWebhook(cfg, "测试", "标题", "正文", false); err == nil || strings.Contains(err.Error(), "SUPER_SECRET") {
		t.Fatalf("network error leaked secret URL: %v", err)
	}
}

func TestWebhookConfigAPIAndDispatch(t *testing.T) {
	t.Setenv("CLOUDGROW_HOME", t.TempDir())
	pushCfgMu.Lock()
	old := pushCfg
	pushCfg = nil
	pushCfgMu.Unlock()
	t.Cleanup(func() { pushCfgMu.Lock(); pushCfg = old; pushCfgMu.Unlock() })

	s, err := NewServer("")
	if err != nil {
		t.Fatal(err)
	}
	post := func(payload string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		s.handlePushPlusSave(rec, httptest.NewRequest("POST", "/api/pushplus/save", bytes.NewBufferString(payload)))
		return rec.Body.String()
	}

	// Reject enabling without URL
	if out := post(`{"channel":"webhook","webhook":{"enabled":true}}`); !strings.Contains(out, `"error"`) {
		t.Fatalf("enabled webhook without URL: %s", out)
	}

	// Reject malformed JSON body_template when content_type is json
	if out := post(`{"channel":"webhook","webhook":{"enabled":true,"url":"https://hooks.example.com/v1/test","method":"POST","content_type":"json","body_template":"{\"msg\": \"{{title}\""}}`); !strings.Contains(out, `"error"`) {
		t.Fatalf("malformed JSON template accepted: %s", out)
	}

	// Save full config
	if out := post(`{"channel":"webhook","webhook":{"enabled":true,"url":"https://hooks.example.com/v1/SECRET_TOKEN_9999","method":"POST","content_type":"json","body_template":"{\"msg\":\"{{title}}\"}","headers":"Authorization: Bearer HEADER_SECRET_9999","secret":"SIGN_SECRET_9999"}}`); !strings.Contains(out, `"ok":true`) {
		t.Fatal(out)
	}
	cfg := currentPushConfig()
	if !cfg.webhookOn() || !cfg.anyChannelConfigured() || !cfg.anyChannelOn() {
		t.Fatal("webhook-only config not enabled")
	}

	// Verify clone isolation
	clone := clonePushConfig(cfg)
	clone.Webhook.Secret = "mutated"
	if cfg.Webhook.Secret == "mutated" {
		t.Fatal("config clone aliases original webhook")
	}

	// Verify GET response redacts URL token, header values, and signing secret
	rec := httptest.NewRecorder()
	s.handlePushPlusGet(rec, httptest.NewRequest("GET", "/api/pushplus", nil))
	body := rec.Body.String()
	for _, secret := range []string{"SECRET_TOKEN_9999", "HEADER_SECRET_9999", "SIGN_SECRET_9999"} {
		if strings.Contains(body, secret) {
			t.Fatalf("GET /api/pushplus leaked %s: %s", secret, body)
		}
	}

	// Blank URL/headers/secret preserves existing values while disabling
	if out := post(`{"channel":"webhook","webhook":{"enabled":false,"url":"","headers":"","secret":""}}`); !strings.Contains(out, `"ok":true`) {
		t.Fatal(out)
	}
	cur := currentPushConfig()
	if cur.Webhook.URL != "https://hooks.example.com/v1/SECRET_TOKEN_9999" || cur.Webhook.Headers != "Authorization: Bearer HEADER_SECRET_9999" || cur.Webhook.Secret != "SIGN_SECRET_9999" {
		t.Fatalf("blank save lost secrets: %+v", cur.Webhook)
	}

	// Explicit clear_headers and clear_secret
	if out := post(`{"channel":"webhook","webhook":{"clear_headers":true,"clear_secret":true}}`); !strings.Contains(out, `"ok":true`) {
		t.Fatal(out)
	}
	cur = currentPushConfig()
	if cur.Webhook.Headers != "" || cur.Webhook.Secret != "" {
		t.Fatalf("clear flags did not clear fields: %+v", cur.Webhook)
	}

	// Test endpoint and dispatch gating
	oldTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = oldTransport })
	calls := 0
	http.DefaultTransport = notifyMock(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}, nil
	})
	rec = httptest.NewRecorder()
	s.handlePushPlusTest(rec, httptest.NewRequest("POST", "/api/pushplus/test", strings.NewReader(`{"channel":"webhook"}`)))
	if calls != 1 || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("test endpoint failed: calls=%d body=%s", calls, rec.Body.String())
	}
	s.dispatchExtraChannels(currentPushConfig(), "测试", "标题", "正文", false)
	if calls != 1 {
		t.Fatal("disabled webhook was dispatched")
	}
	if out := post(`{"channel":"webhook","webhook":{"enabled":true}}`); !strings.Contains(out, `"ok":true`) {
		t.Fatal(out)
	}
	s.dispatchExtraChannels(currentPushConfig(), "测试", "标题", "正文", false)
	if calls != 2 {
		t.Fatal("enabled webhook was not dispatched")
	}

	// Clear entire webhook channel
	if out := post(`{"channel":"webhook","clear_webhook":true}`); !strings.Contains(out, `"ok":true`) {
		t.Fatal(out)
	}
	if currentPushConfig().Webhook != nil {
		t.Fatal("clear_webhook failed")
	}
}
