package huawei

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
)

func TestCookieHeaderForURLIsScoped(t *testing.T) {
	jar, _ := cookiejar.New(nil)
	shared, _ := url.Parse("https://huaweicloud.com/")
	jar.SetCookies(shared, []*http.Cookie{{Name: "shared", Value: "yes", Domain: ".huaweicloud.com", Path: "/"}})
	ai, _ := url.Parse("https://aidevbp.developer.huaweicloud.com/")
	jar.SetCookies(ai, []*http.Cookie{{Name: "ai", Value: "yes", Path: "/"}, {Name: "private", Value: "no", Path: "/private"}})
	hm, _ := url.Parse("https://harmonybp.developer.huaweicloud.com/")
	jar.SetCookies(hm, []*http.Cookie{{Name: "harmony", Value: "no", Path: "/"}})
	s := &Session{jar: jar}
	got := s.CookieHeaderForURL(ai.String() + "api/v1/auth/huawei/eui-session")
	if !strings.Contains(got, "shared=yes") || !strings.Contains(got, "ai=yes") || strings.Contains(got, "harmony=") || strings.Contains(got, "private=") || strings.Count(got, "shared=") != 1 {
		t.Fatalf("incorrect scope: %s", got)
	}
	if s.CookieHeaderForURL("https://huaweicloud.com.evil.example/") != "" {
		t.Fatal("must reject unrelated domain")
	}
}
