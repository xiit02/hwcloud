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
