package web

import (
	"errors"
	"strings"
	"testing"
)

func TestEvaluateGitCodeBindSites(t *testing.T) {
	// 1. All 3 sites bound & matching
	e := evaluateGitCodeBindSites("fixture-user", []siteBindInput{
		{Label: "Agent 实践中心", Bound: true, User: "fixture-user"},
		{Label: "AI 云原生实践中心", Bound: true, User: "fixture-user"},
		{Label: "鸿蒙实践中心", Bound: true, User: "fixture-user"},
	})
	if e.State != "bound" {
		t.Fatalf("expected bound, got %+v", e)
	}

	// 2. 2 bound, Agent unbound -> partial listing Agent 实践中心
	e = evaluateGitCodeBindSites("fixture-user", []siteBindInput{
		{Label: "Agent 实践中心", Bound: false},
		{Label: "AI 云原生实践中心", Bound: true, User: "fixture-user"},
		{Label: "鸿蒙实践中心", Bound: true, User: "fixture-user"},
	})
	if e.State != "partial" || !strings.Contains(e.Msg, "Agent 实践中心") {
		t.Fatalf("expected partial Agent hint, got %+v", e)
	}

	// 3. None bound -> unbound
	e = evaluateGitCodeBindSites("fixture-user", []siteBindInput{
		{Label: "Agent 实践中心", Bound: false},
		{Label: "AI 云原生实践中心", Bound: false},
		{Label: "鸿蒙实践中心", Bound: false},
	})
	if e.State != "unbound" {
		t.Fatalf("expected unbound, got %+v", e)
	}

	// 4. Username mismatch on any site -> mismatch
	e = evaluateGitCodeBindSites("fixture-user", []siteBindInput{
		{Label: "Agent 实践中心", Bound: true, User: "other_user"},
		{Label: "AI 云原生实践中心", Bound: true, User: "fixture-user"},
		{Label: "鸿蒙实践中心", Bound: true, User: "fixture-user"},
	})
	if e.State != "mismatch" || !strings.Contains(e.Msg, "other_user") {
		t.Fatalf("expected mismatch, got %+v", e)
	}

	// 5. All query errors -> error (never silent unbound)
	e = evaluateGitCodeBindSites("fixture-user", []siteBindInput{
		{Label: "Agent 实践中心", Err: errors.New("HTTP 401")},
		{Label: "AI 云原生实践中心", Err: errors.New("HTTP 401")},
		{Label: "鸿蒙实践中心", Err: errors.New("timeout")},
	})
	if e.State != "error" || !strings.Contains(e.Msg, "目标站点认证失败") {
		t.Fatalf("expected error on all failures, got %+v", e)
	}

	// 6. One bound, another errored -> partial (preserves positive binding knowledge)
	e = evaluateGitCodeBindSites("fixture-user", []siteBindInput{
		{Label: "Agent 实践中心", Err: errors.New("HTTP 502")},
		{Label: "AI 云原生实践中心", Bound: true, User: "fixture-user"},
		{Label: "鸿蒙实践中心", Bound: false},
	})
	if e.State != "partial" || !strings.Contains(e.Msg, "AI 云原生实践中心") {
		t.Fatalf("expected partial preserving positive binding, got %+v", e)
	}
}

func TestBindQueryErrorsDoNotSuggestOAuth(t *testing.T) {
	for _, bound := range []bool{false, true} {
		e := evaluateGitCodeBindSites("fixture-user", []siteBindInput{
			{Label: "Agent 实践中心", Bound: bound, User: "fixture-user", Err: func() error {
				if bound {
					return nil
				}
				return errors.New("HTTP 503")
			}()},
			{Label: "AI 云原生实践中心", Err: errors.New("AI 云原生会话接口返回 HTTP 504")},
		})
		if strings.Contains(e.Msg, "OAuth") || !strings.Contains(e.Msg, "重试查询") {
			t.Fatalf("query error must request retry, not OAuth: %+v", e)
		}
	}
	e := evaluateGitCodeBindSites("fixture-user", []siteBindInput{
		{Label: "Agent 实践中心", Bound: true, User: "fixture-user"},
		{Label: "AI 云原生实践中心", Err: errors.New("HTTP 504")},
		{Label: "鸿蒙实践中心"},
	})
	if !strings.Contains(e.Msg, "未绑定：鸿蒙实践中心（仅这些站点需点对应「OAuth 绑定」补齐）") ||
		!strings.Contains(e.Msg, "查询异常：AI 云原生实践中心（状态暂未知，请重试查询") {
		t.Fatalf("OAuth hint must apply only to confirmed unbound sites: %+v", e)
	}
}

func TestFormatBindErrMsgEvidence(t *testing.T) {
	cases := []struct{ name, msg, want string }{
		{"session504", "AI 云原生会话接口返回 HTTP 504", "HTTP 504"},
		{"login503", "登录接口 HTTP 503", "HTTP 503"},
		{"server500", "认证会话 HTTP 500", "HTTP 500"},
		{"sessionTimeout", "建立会话失败: context deadline exceeded", "响应超时"},
		{"plainSession", "建立 AI 云原生会话失败", "建立 AI 云原生会话失败"},
		{"plainCookie", "读取 cookie 失败", "读取 cookie 失败"},
		{"notStatus", "会话请求编号 40123", "会话请求编号 40123"},
		{"auth401", "AI 云原生 HTTP 401", "目标站点认证失败"},
		{"tokenExpired", "token expired", "目标站点认证失败"},
		{"forbiddenNotExpired", "HTTP 403 forbidden", "HTTP 403 forbidden"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := formatBindErrMsg(errors.New(tc.msg))
			if !strings.Contains(got, tc.want) || strings.HasPrefix(got, "华为云会话失效") {
				t.Fatalf("formatBindErrMsg(%q) = %q, want %q without main-site expiry claim", tc.msg, got, tc.want)
			}
			if tc.name != "auth401" && tc.name != "tokenExpired" && strings.Contains(got, "目标站点认证失败") {
				t.Fatalf("no explicit authentication evidence: %q", got)
			}
		})
	}
	if got := formatBindErrMsg(nil); got != "" {
		t.Fatalf("nil error = %q", got)
	}
}

func TestPendingBindChecksNeverClaimAllBound(t *testing.T) {
	for count := 0; count < 3; count++ {
		sites := make([]siteBindInput, count)
		for i := range sites {
			sites[i] = siteBindInput{Label: "已完成站点", Bound: true, User: "fixture-user"}
		}
		e := evaluateGitCodeBindSites("fixture-user", sites)
		if e.State != "info" || strings.Contains(e.Msg, "均已绑定") || !strings.Contains(e.Msg, "正在核对") {
			t.Fatalf("%d completed sites must remain pending: %+v", count, e)
		}
	}
}

func TestFormatBindErrMsgIsIdempotent(t *testing.T) {
	for _, raw := range []string{"AI 云原生会话接口返回 HTTP 504", "context deadline exceeded", "HTTP 401 unauthorized"} {
		once := formatBindErrMsg(errors.New(raw))
		twice := formatBindErrMsg(errors.New(once))
		if twice != once {
			t.Fatalf("formatting must not add nested prefixes: once=%q twice=%q", once, twice)
		}
	}
}

func TestFormatBindErrMsg(t *testing.T) {
	if got := formatBindErrMsg(errors.New(`Post "https://aidevbp.developer.huaweicloud.com/...": context deadline exceeded`)); !strings.Contains(got, "超时") {
		t.Fatalf("expected friendly timeout message, got %q", got)
	}
	if got := formatBindErrMsg(errors.New(`获取授权地址 HTTP 502: <html>502 Bad Gateway</html>`)); !strings.Contains(got, "502") {
		t.Fatalf("expected friendly 502 message, got %q", got)
	}
	if got := formatBindErrMsg(errors.New("unauthorized 401")); !strings.Contains(got, "目标站点认证失败") {
		t.Fatalf("expected site authentication hint, got %q", got)
	}
}
