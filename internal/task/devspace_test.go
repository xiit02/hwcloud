package task

import "testing"

func TestDevSpaceURLMatched(t *testing.T) {
	for _, tc := range []struct {
		url  string
		want bool
	}{
		{"https://devstation.developer.huaweicloud.com/workspace", true},
		{"https://devspace.huaweicloud.com/home", true},
		{"https://aidevspace.developer.huaweicloud.com/", true},
		{"https://console.huaweicloud.com/aishell/", true},
		{"https://hands-on-agent.developer.huaweicloud.com/#tasks", false},
		{"https://auth.huaweicloud.com/authui/login", false},
	} {
		if got := devSpaceURLMatched(tc.url); got != tc.want {
			t.Fatalf("devSpaceURLMatched(%q) = %v, want %v", tc.url, got, tc.want)
		}
	}
}

func TestDevSpaceLoginRedirected(t *testing.T) {
	for _, tc := range []struct {
		url  string
		want bool
	}{
		{"https://auth.huaweicloud.com/authui/login?service=x", true},
		{"https://id1.cloud.huawei.com/CAS/portal/loginAuth.html", true},
		{"https://hands-on-agent.developer.huaweicloud.com/#tasks", false},
	} {
		if got := devSpaceLoginRedirected(tc.url); got != tc.want {
			t.Fatalf("devSpaceLoginRedirected(%q) = %v, want %v", tc.url, got, tc.want)
		}
	}
}

func TestDevSpaceTextMatches(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"前往AI DevSpace实践", true},
		{"前往 AI DevSpace 实践", true},
		{"  体验\nAI DevSpace  ", true},
		{"进入开发者空间", true},
		{"开始实践", false},
		{"GitHub 绑定", false},
	} {
		if got := devSpaceTextMatches(tc.text); got != tc.want {
			t.Fatalf("devSpaceTextMatches(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}
