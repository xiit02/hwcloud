package task

import (
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSaveJarCookiesPreservesAuthuiSessionAndFlags(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HWCLOUD_HOME", dir)
	_ = os.MkdirAll(filepath.Join(dir, "state"), 0o755)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	jar.SetCookies(&url.URL{Scheme: "https", Host: "auth.huaweicloud.com", Path: "/authui/"}, []*http.Cookie{
		{Name: "SSOTGC", Value: "TGT-test-123", Path: "/authui/", Domain: "auth.huaweicloud.com", Secure: true, HttpOnly: true},
	})
	orig := []storedCookie{
		{Name: "SSOTGC", Value: "TGT-old", Domain: "auth.huaweicloud.com", Path: "/authui/", Expires: -1, HttpOnly: true, Secure: true},
		{Name: "koocdp_sid", Value: "sid-abc", Domain: ".huaweicloud.com", Path: "/", Expires: -1, HttpOnly: true, Secure: true},
	}
	if err := saveJarCookies(jar, orig); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "state", "cookies.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved []storedCookie
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved) != 2 {
		t.Fatalf("expected exactly 2 clean cookies without subdomain duplication, got %d: %+v", len(saved), saved)
	}
	found := map[string]storedCookie{}
	for _, c := range saved {
		found[c.Name] = c
	}
	ssotgc, ok := found["SSOTGC"]
	if !ok || ssotgc.Value != "TGT-test-123" || ssotgc.Path != "/authui/" || !ssotgc.HttpOnly || !ssotgc.Secure {
		t.Fatalf("unexpected saved SSOTGC: %+v", ssotgc)
	}
	if sid, ok := found["koocdp_sid"]; !ok || sid.Domain != ".huaweicloud.com" || sid.Path != "/" {
		t.Fatalf("session cookie koocdp_sid corrupted: %+v", saved)
	}
}

func TestMergeCapturedCookiesUpdatesExpiryWithoutPollution(t *testing.T) {
	now := time.Now()
	oldExp := float64(now.Add(10 * time.Minute).Unix())
	newExp := now.Add(24 * time.Hour).Truncate(time.Second)

	orig := []storedCookie{
		{Name: "SSOTGC", Value: "TGT-1", Domain: "auth.huaweicloud.com", Path: "/authui/", Expires: -1, HttpOnly: true, Secure: true},
		{Name: "HW_refts_1", Value: "v1", Domain: ".huaweicloud.com", Path: "/", Expires: oldExp, HttpOnly: true, Secure: true, SameSite: "None"},
		{Name: "dead_tok", Value: "old", Domain: ".huaweicloud.com", Path: "/", Expires: float64(now.Add(-1 * time.Hour).Unix())},
		{Name: "to_delete", Value: "bye", Domain: "console.huaweicloud.com", Path: "/", Expires: -1},
	}

	captured := []capturedCookie{
		{
			reqHost: "console.huaweicloud.com",
			reqPath: "/console/",
			at:      now,
			cookie: &http.Cookie{
				Name: "HW_refts_1", Value: "v2", Domain: "huaweicloud.com", Path: "/",
				Expires: newExp, HttpOnly: true, Secure: true, SameSite: http.SameSiteNoneMode,
			},
		},
		{
			reqHost: "console.huaweicloud.com",
			reqPath: "/console/",
			at:      now,
			cookie: &http.Cookie{
				Name: "to_delete", Value: "", Path: "/", MaxAge: -1,
			},
		},
		{
			reqHost: "auth.huaweicloud.com",
			reqPath: "/authui/login",
			at:      now,
			cookie: &http.Cookie{
				Name: "SSOTGC", Value: "TGT-2", Path: "/authui/", HttpOnly: true, Secure: true,
			},
		},
	}

	merged := mergeCapturedCookies(orig, captured)
	if len(merged) != 2 {
		t.Fatalf("expected 2 live cookies (dead_tok expired + to_delete removed), got %d: %+v", len(merged), merged)
	}
	byKey := map[string]storedCookie{}
	for _, c := range merged {
		byKey[storedCookieKey(c.Name, c.Domain, c.Path)] = c
	}
	refts, ok := byKey[storedCookieKey("HW_refts_1", ".huaweicloud.com", "/")]
	if !ok || refts.Value != "v2" || int64(refts.Expires) != newExp.Unix() || refts.SameSite != "None" {
		t.Fatalf("HW_refts_1 should have updated value & 24h expiry without freezing: %+v", refts)
	}
	tgc, ok := byKey[storedCookieKey("SSOTGC", "auth.huaweicloud.com", "/authui/")]
	if !ok || tgc.Value != "TGT-2" || tgc.Expires != -1 || !tgc.HttpOnly || !tgc.Secure {
		t.Fatalf("SSOTGC should preserve host-only domain and /authui/ path: %+v", tgc)
	}
}

func TestClassifyGitCodeLoginError(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		{"欢迎登录你的AtomGit账号\n密码登录\ndemo_gitcode_user\n用户名密码错误\n忘记密码?", true},
		{"Incorrect username or password", true},
		{"账号不存在，请先注册", true},
		{"密码错误次数过多，账号已被锁定", true},
		{"欢迎登录你的AtomGit账号\n小程序登录\n短信登录\n密码登录\n忘记密码?\n登录\n注册新账号", false},
	}
	for _, tc := range cases {
		got := classifyGitCodeLoginError(tc.text)
		if (got != "") != tc.want {
			t.Fatalf("classifyGitCodeLoginError(%q) = %q, wantHit=%v", tc.text, got, tc.want)
		}
	}
}
