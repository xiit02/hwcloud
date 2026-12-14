package task

import (
	"cloudgrow/internal/huawei"
	"strings"
	"testing"
)

func TestAidevCaseResponseKind(t *testing.T) {
	for _, tc := range []struct{ url, method, want string }{
		{aidevBase + "/api/v1/practices/case-a/start", "POST", "start"},
		{aidevBase + "/api/v1/practices/case-b/start", "POST", ""},
		{aidevBase + "/api/v1/analytics/practice-starts", "POST", "analytics"},
		{aidevBase + "/api/v1/analytics/practice-starts", "GET", ""},
		{"https://other.example/api/v1/analytics/practice-starts", "POST", ""},
	} {
		if got := aidevCaseResponseKind(tc.url, tc.method, "case-a"); got != tc.want {
			t.Fatalf("%s: got %q", tc.url, got)
		}
	}
}
func TestAidevAnalyticsRequiresAcceptedJSON(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   bool
	}{
		{200, `{"code":"OK","data":{}}`, true},
		{200, `{"code":0,"data":{}}`, true},
		{200, `{"code":"UNAUTHORIZED"}`, false},
		{200, `<html>gateway</html>`, false},
		{200, `{}`, false}, {504, `{"code":"OK"}`, false},
	} {
		if got := aidevAcceptedResponse(tc.status, []byte(tc.body)); got != tc.want {
			t.Fatalf("%d %s => %v", tc.status, tc.body, got)
		}
	}
}
func TestAidevSafeErrorCode(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   string
	}{
		{401, `{"error_code_name":"TOKEN_EXPIRED","message":"do not expose token"}`, "TOKEN_EXPIRED"},
		{403, `{"error_code":420}`, "420"},
		{401, `{"message":"sensitive response detail"}`, ""},
		{200, `{"code":"NOT_AUTHORIZED"}`, ""},
		{401, `{"error_code_name":"token expired: secret"}`, ""},
	} {
		if got := aidevSafeErrorCode(tc.status, []byte(tc.body)); got != tc.want {
			t.Fatalf("%d %s => %q, want %q", tc.status, tc.body, got, tc.want)
		}
	}
}

func TestAidevRequestDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		status    int
		requested bool
		failure   string
		want      string
	}{
		{0, false, "", "未触发"},
		{0, true, "", "未收到响应"},
		{0, true, aidevRequestFailureLabel("net::ERR_ABORTED"), "请求已取消或超时（ERR_ABORTED）"},
		{0, true, aidevRequestFailureLabel("net::ERR_TIMED_OUT"), "请求失败（ERR_TIMED_OUT）"},
		{0, true, aidevRequestFailureLabel("secret https://example.com/token"), "请求失败"},
		{200, true, "请求失败", "HTTP 200"},
	} {
		if got := aidevRequestResultLabel(tc.status, tc.requested, tc.failure); got != tc.want {
			t.Fatalf("got %q, want %q", got, tc.want)
		}
	}
}

func TestAidevCaseUsesPersonalTaskEvidence(t *testing.T) {
	done := true
	if got, err := aidevCaseCompleted([]huawei.GrowTask{{TaskTag: huawei.TagAIDevDailyCaseView, IsFinish: &done}}); !got || err != nil {
		t.Fatal(got, err)
	}
	if got, err := aidevCaseCompleted(nil); got || err == nil {
		t.Fatal("missing task must not mean completed")
	}
	if got, err := aidevCaseCompleted([]huawei.GrowTask{{TaskTag: huawei.TagAIDevDailyCaseView}}); got || err != nil {
		t.Fatal(got, err)
	}
	if strings.Contains(aidevHTTPLabel(0), "HTTP 0") {
		t.Fatal("absence is not HTTP status")
	}
}

func TestAidevPickCandidatesFromJSON(t *testing.T) {
	raw := []byte(`{"data":{"items":[
		{"id":"draft-1","title":"Draft","start_button_enabled":true,"status":"draft"},
		{"id":"pub-1","title":"First Published","start_button_enabled":true,"status":"published"},
		{"id":"pub-1","title":"Duplicate","start_button_enabled":true,"status":"published"},
		{"id":"pub-2","title":"Second Published","start_button_enabled":true,"status":""},
		{"id":"disabled-1","title":"Disabled","start_button_enabled":false,"status":"published"}
	]}}`)
	got := aidevPickCandidatesFromJSON(raw, 2)
	if len(got) != 2 || got[0].ID != "pub-1" || got[1].ID != "pub-2" {
		t.Fatalf("unexpected candidates: %+v", got)
	}
	if len(aidevPickCandidatesFromJSON([]byte(`not-json`), 2)) != 0 {
		t.Fatal("invalid json must return empty")
	}
}

func TestAidevShouldRetryAnalytics(t *testing.T) {
	for _, tc := range []struct {
		accepted bool
		status   int
		failure  string
		want     bool
	}{
		{true, 200, "", false},
		{false, 200, "", false},
		{false, 0, "", true},
		{false, 0, "请求已取消或超时（ERR_ABORTED）", true},
		{false, 504, "", true},
		{false, 401, "", true},
		{false, 403, "", true},
		{false, 400, "", false},
	} {
		if got := aidevShouldRetryAnalytics(tc.accepted, tc.status, tc.failure); got != tc.want {
			t.Fatalf("(%v, %d, %q) => %v, want %v", tc.accepted, tc.status, tc.failure, got, tc.want)
		}
	}
}

func TestAidevEnsurePageSessionPreservesValidToken(t *testing.T) {
	if !strings.Contains(aidevEnsurePageSessionJS, "if (!forceReset && app.h() === true && hasToken())") {
		t.Fatal("must preserve existing valid page session without wiping practicehub.access_token")
	}
	if !strings.Contains(aidevRelaxTimeoutInitJS, "AbortSignal.timeout") || !strings.Contains(aidevRelaxTimeoutInitJS, "50000") {
		t.Fatal("must relax short frontend AbortSignal.timeout budgets")
	}
}
