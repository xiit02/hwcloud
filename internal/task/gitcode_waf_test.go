package task

import (
	"strings"
	"testing"
)

func TestFormatGitCodeWAFError(t *testing.T) {
	body := "418\nSorry, your request has been intercepted because it appears to be an attack.\nEvent ID:30-dect-107-20261217132602-6b50c302\nIf you are the webmaster, configure related parameters on the WAF console to allow your requests."

	err := formatGitCodeWAFError(418, "The access is blocked.", body)
	if err == nil {
		t.Fatal("expected WAF 418 error, got nil")
	}
	msg := err.Error()
	if !strings.Contains(msg, "HTTP 418") || !strings.Contains(msg, "30-dect-107-20261217132602-6b50c302") {
		t.Fatalf("unexpected WAF error message: %s", msg)
	}

	// Page-body fallback detection even without HTTP status
	err2 := formatGitCodeWAFError(0, "The access is blocked.", body)
	if err2 == nil || !strings.Contains(err2.Error(), "30-dect-107-20261217132602-6b50c302") {
		t.Fatalf("expected fallback WAF detection, got %v", err2)
	}

	// Normal GitCode login page must not false-positive
	if normalErr := formatGitCodeWAFError(200, "登录 - GitCode", "手机号登录 密码登录 扫码登录"); normalErr != nil {
		t.Fatalf("normal login page falsely flagged as WAF block: %v", normalErr)
	}
}
