package task

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cloudgrow/internal/config"
)

func TestDetectRealNameAuthPrompt(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{
			name: "devspace modal",
			text: "AI 开发者空间\n请完成实名认证\n使用AI 开发者空间需要先进行实名认证，请使用手机微信或华为云APP扫描二维码，通过人脸识别方式完成个人实名认证。",
			want: true,
		},
		{
			name: "short prompt",
			text: "请先完成实名认证后再进入工作区",
			want: true,
		},
		{
			name: "normal workspace",
			text: "AI 开发者空间 新建项目 进入开发环境 剩余核时 60 分钟",
			want: false,
		},
		{
			name: "empty",
			text: "   ",
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := detectRealNameAuthPrompt(tc.text); got != tc.want {
				t.Fatalf("detectRealNameAuthPrompt() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestIsGitCodeNonRetryableErr(t *testing.T) {
	if !isGitCodeNonRetryableErr(errors.New("未找到 GitCode 会话，请在 Web 控制台先登录 GitCode")) {
		t.Fatal("missing session should not be retried")
	}
	if !isGitCodeNonRetryableErr(errors.New("GitCode 未绑定到鸿蒙实践中心")) {
		t.Fatal("unbound error should not be retried")
	}
	if !isGitCodeNonRetryableErr(errors.New("未进入 Issue 编辑页，会话可能失效")) {
		t.Fatal("expired session should not be retried")
	}
	if isGitCodeNonRetryableErr(errors.New("模板卡片未加载，超时")) {
		t.Fatal("transient template error should remain retryable")
	}
}

func TestCreateIssueAtFailsFastWithoutGitCodeSession(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("CLOUDGROW_HOME", tmp)
	config.SetAccount("fastfail-acct")
	t.Cleanup(func() { config.SetAccount("") })

	start := time.Now()
	_, err := CreateIssueAt("https://gitcode.com/Lingxi-HandsOn/PracticeHub/issues/create", "title", "body", "feature", true, true)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected error when gitcode_state.json is missing")
	}
	if strings.Contains(err.Error(), "连续 3 轮都失败") {
		t.Fatalf("should fail fast without 3-round wrapper, got: %v", err)
	}
	if !strings.Contains(err.Error(), "未找到 GitCode 会话") {
		t.Fatalf("unexpected error: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("expected fast fail, took %v", elapsed)
	}
}

func TestRunGalleryPublishFailsFastWithoutGitCodeCreds(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("CLOUDGROW_HOME", tmp)
	acctDir := filepath.Join(tmp, "accounts", "no-gitcode")
	if err := os.MkdirAll(acctDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(acctDir, "account.json"), []byte(`{"id":"no-gitcode"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	config.SetAccount("no-gitcode")
	t.Cleanup(func() { config.SetAccount("") })

	start := time.Now()
	_, err := RunGalleryPublish(GalleryOptions{})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected error when account has no GitCode credentials")
	}
	if !strings.Contains(err.Error(), "GitCode") {
		t.Fatalf("expected GitCode credential message, got: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("expected immediate fail before browser launch, took %v", elapsed)
	}
}
