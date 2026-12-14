package task

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestAidevBindingStatusRetriesTransient401AndRefreshesToken(t *testing.T) {
	oldBase := aidevEndpointBase
	oldDelay := aidevRetryDelay
	t.Cleanup(func() {
		aidevEndpointBase = oldBase
		aidevRetryDelay = oldDelay
	})
	aidevRetryDelay = 5 * time.Millisecond

	t.Run("recovers_on_same_token_retry", func(t *testing.T) {
		var bindCalls atomic.Int32
		var euiCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/auth/huawei/eui-session":
				euiCalls.Add(1)
				_, _ = w.Write([]byte(`{"code":"OK","data":{"access_token":"tok-1"}}`))
			case "/api/v1/growth/gitcode/binding":
				if bindCalls.Add(1) == 1 {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"code":"UNAUTHORIZED","message":"Authentication required"}`))
					return
				}
				_, _ = w.Write([]byte(`{"code":"OK","data":{"bound":true,"binding":{"gitcode_username":"fixture-user"}}}`))
			}
		}))
		defer srv.Close()
		aidevEndpointBase = srv.URL

		c := &aidevClient{cookie: "_fr_ssid=test", ua: "test", http: srv.Client()}
		bound, user, tok, err := c.bindingStatusWithToken("tok-1")
		if err != nil {
			t.Fatalf("expected recovery on retry, got err: %v", err)
		}
		if !bound || user != "fixture-user" || tok != "tok-1" {
			t.Fatalf("unexpected result: bound=%v user=%q tok=%q", bound, user, tok)
		}
		if bindCalls.Load() != 2 || euiCalls.Load() != 0 {
			t.Fatalf("expected 2 bind calls and 0 eui refresh calls, got bind=%d eui=%d", bindCalls.Load(), euiCalls.Load())
		}
	})

	t.Run("refreshes_token_after_second_401", func(t *testing.T) {
		var euiCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/auth/huawei/eui-session":
				euiCalls.Add(1)
				_, _ = w.Write([]byte(`{"code":"OK","data":{"access_token":"tok-fresh"}}`))
			case "/api/v1/growth/gitcode/binding":
				if r.Header.Get("Authorization") != "Bearer tok-fresh" {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"code":"UNAUTHORIZED","message":"Authentication required"}`))
					return
				}
				_, _ = w.Write([]byte(`{"code":"OK","data":{"bound":false,"binding":null}}`))
			}
		}))
		defer srv.Close()
		aidevEndpointBase = srv.URL

		c := &aidevClient{cookie: "_fr_ssid=test-refresh", ua: "test", http: srv.Client()}
		bound, _, tok, err := c.bindingStatusWithToken("tok-stale")
		if err != nil {
			t.Fatalf("expected token refresh recovery, got err: %v", err)
		}
		if bound || tok != "tok-fresh" || euiCalls.Load() != 1 {
			t.Fatalf("unexpected refresh result: bound=%v tok=%q eui=%d", bound, tok, euiCalls.Load())
		}
	})

	t.Run("reuses_cached_access_token", func(t *testing.T) {
		var euiCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/auth/huawei/eui-session" {
				euiCalls.Add(1)
				_, _ = w.Write([]byte(`{"code":"OK","data":{"access_token":"tok-cached-1"}}`))
			}
		}))
		defer srv.Close()
		aidevEndpointBase = srv.URL

		c := &aidevClient{cookie: "_fr_ssid=test-cache-reuse", ua: "test", http: srv.Client()}
		tok1, err := c.accessToken()
		if err != nil || tok1 != "tok-cached-1" {
			t.Fatalf("first accessToken failed: tok=%q err=%v", tok1, err)
		}
		tok2, err := c.accessToken()
		if err != nil || tok2 != "tok-cached-1" {
			t.Fatalf("second accessToken failed: tok=%q err=%v", tok2, err)
		}
		if euiCalls.Load() != 1 {
			t.Fatalf("expected 1 eui-session call due to cache, got %d", euiCalls.Load())
		}
	})
}
