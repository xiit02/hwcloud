package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServerChanURL(t *testing.T) {
	got, err := serverChanURL(" SCT123AbCd_09-Token ")
	if err != nil || got != "https://sctapi.ftqq.com/SCT123AbCd_09-Token.send" {
		t.Fatalf("bad URL: %s %v", got, err)
	}
	for _, key := range []string{"SCT", "sctp123tabc", "scx-1-abc", "SCTabc/path", "SCTabc?x=y", "sctabc", "SCTa b"} {
		if _, err := serverChanURL(key); err == nil {
			t.Fatalf("accepted malformed/other version key: %s", key)
		}
	}
}
func TestServerChanDeliveryAndRedaction(t *testing.T) {
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	cfg := &serverChanConfig{SendKey: "SCT123SECRETsecret123", Channel: "9|18", NoIP: true}
	http.DefaultTransport = notifyMock(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.URL.Host != "sctapi.ftqq.com" || r.URL.Path != "/SCT123SECRETsecret123.send" {
			t.Fatalf("incorrect request: %s %s", r.Method, r.URL)
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if payload["title"] != "测试" || payload["desp"] != "**测试**\n\n正文" || payload["channel"] != cfg.Channel || payload["noip"] != float64(1) {
			t.Fatalf("bad payload: %+v", payload)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":0}`))}, nil
	})
	if err := sendServerChan(cfg, "测试", "正文"); err != nil {
		t.Fatal(err)
	}
	for _, response := range []string{`{"code":400,"message":"SCT123SECRETsecret123"}`, `{}`, `not-json`} {
		http.DefaultTransport = notifyMock(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(response))}, nil
		})
		if err := sendServerChan(cfg, "test", "test"); err == nil || strings.Contains(err.Error(), cfg.SendKey) {
			t.Fatalf("missing or leaking error: %v", err)
		}
	}
	http.DefaultTransport = notifyMock(func(r *http.Request) (*http.Response, error) { return nil, errors.New("request URL: " + cfg.SendKey) })
	if err := sendServerChan(cfg, "test", "test"); err == nil || strings.Contains(err.Error(), cfg.SendKey) {
		t.Fatalf("network error leaked: %v", err)
	}
}
func TestServerChanConfigAPIAndDispatch(t *testing.T) {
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
	if out := post(`{"channel":"serverchan","serverchan":{"enabled":true,"sendkey":"SCT123SecRet123456789","channel":"9|18","noip":true}}`); !strings.Contains(out, `"ok":true`) {
		t.Fatal(out)
	}
	cfg := currentPushConfig()
	if !cfg.serverChanOn() || !cfg.anyChannelConfigured() || !cfg.anyChannelOn() {
		t.Fatal("ServerChan-only config not enabled")
	}
	clone := clonePushConfig(cfg)
	clone.ServerChan.SendKey = "different"
	if cfg.ServerChan.SendKey == "different" {
		t.Fatal("config clone aliases original")
	}
	if out := post(`{"channel":"serverchan","serverchan":{"enabled":false,"sendkey":"","channel":"9","noip":false}}`); !strings.Contains(out, `"ok":true`) {
		t.Fatal(out)
	}
	if currentPushConfig().ServerChan.SendKey != "SCT123SecRet123456789" {
		t.Fatal("blank input lost existing key")
	}
	if loadPushPlusConfig().ServerChan.SendKey != currentPushConfig().ServerChan.SendKey {
		t.Fatal("not persisted")
	}
	rec := httptest.NewRecorder()
	s.handlePushPlusGet(rec, httptest.NewRequest("GET", "/api/pushplus", nil))
	if strings.Contains(rec.Body.String(), "SecRet123456789") {
		t.Fatal("raw key exposed")
	}
	if out := post(`{"channel":"serverchan","serverchan":{"enabled":true,"sendkey":"sctp123tabc"}}`); !strings.Contains(out, `"error"`) {
		t.Fatal("non-Turbo key accepted")
	}
	oldTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = oldTransport })
	calls := 0
	http.DefaultTransport = notifyMock(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":0}`))}, nil
	})
	rec = httptest.NewRecorder()
	s.handlePushPlusTest(rec, httptest.NewRequest("POST", "/api/pushplus/test", strings.NewReader(`{"channel":"serverchan"}`)))
	if calls != 1 || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatal("test endpoint did not send")
	}
	s.dispatchExtraChannels(currentPushConfig(), "测试", "标题", "正文", false)
	if calls != 1 {
		t.Fatal("disabled channel dispatched")
	}
	if out := post(`{"channel":"serverchan","serverchan":{"enabled":true}}`); !strings.Contains(out, `"ok":true`) {
		t.Fatal(out)
	}
	s.dispatchExtraChannels(currentPushConfig(), "测试", "标题", "正文", false)
	if calls != 2 {
		t.Fatal("enabled channel not dispatched")
	}
	if out := post(`{"channel":"serverchan","clear_serverchan":true}`); !strings.Contains(out, `"ok":true`) {
		t.Fatal(out)
	}
	if currentPushConfig().ServerChan != nil {
		t.Fatal("clear failed")
	}
}
