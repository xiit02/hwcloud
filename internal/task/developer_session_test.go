package task

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"cloudgrow/internal/huawei"
)

func TestRefreshDeveloperSessionPersistsServerCookie(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "cookies.json")
	if err := os.WriteFile(file, []byte(`[{"name":"_fr_ssid","value":"old","domain":".huaweicloud.com","path":"/","expires":1},{"name":"koocdp_sid","value":"grow","domain":"grow.developer.huaweicloud.com","path":"/","expires":-1}]`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := huawei.NewForAccount(dir)
	if err != nil {
		t.Fatal(err)
	}
	seenCAS := false
	s.HTTPClient().Transport = aidevRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "auth.huaweicloud.com" {
			seenCAS = true
			if r.URL.Query().Get("service") != "https://developer.huaweicloud.com/" {
				t.Fatal("wrong CAS service")
			}
			resp := aidevMockResponse(302, "")
			resp.Header.Set("Location", "https://developer.huaweicloud.com/")
			resp.Header.Add("Set-Cookie", "_fr_ssid=fresh; Domain=.huaweicloud.com; Path=/; Max-Age=3600; Secure; HttpOnly")
			return resp, nil
		}
		resp := aidevMockResponse(200, "developer home")
		resp.Request = r
		return resp, nil
	})
	if err = refreshDeveloperSession(s); err != nil {
		t.Fatal(err)
	}
	if !seenCAS {
		t.Fatal("developer CAS not visited")
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var cs []storedCookie
	if err = json.Unmarshal(raw, &cs); err != nil {
		t.Fatal(err)
	}
	found := false
	grow := false
	for _, c := range cs {
		if c.Name == "_fr_ssid" {
			found = c.Value == "fresh" && c.Domain == ".huaweicloud.com" && c.Expires > float64(time.Now().Unix())
		}
		if c.Name == "koocdp_sid" {
			grow = c.Value == "grow"
		}
	}
	if !found || !grow {
		t.Fatal("fresh developer credential or existing Grow session missing")
	}
}

func TestRefreshDeveloperSessionDoesNotPersistLoginPage(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "cookies.json")
	original := []byte(`[]`)
	if err := os.WriteFile(file, original, 0600); err != nil {
		t.Fatal(err)
	}
	s, err := huawei.NewForAccount(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.HTTPClient().Transport = aidevRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp := aidevMockResponse(200, "login required")
		resp.Request = r
		resp.Header.Add("Set-Cookie", "_fr_ssid=invalid; Domain=.huaweicloud.com; Path=/")
		return resp, nil
	})
	if err = refreshDeveloperSession(s); err == nil {
		t.Fatal("login page must not count as renewed identity")
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != string(original) {
		t.Fatal("failed login must not overwrite stored cookies")
	}
}

func TestRefreshDeveloperSessionAllowsValidCASWithoutFrSsid(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "cookies.json")
	if err := os.WriteFile(file, []byte(`[{"name":"_fr_ssid","value":"expired","domain":".huaweicloud.com","path":"/","expires":1},{"name":"cbc-sid","value":"valid-sso","domain":".huaweicloud.com","path":"/","expires":-1}]`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := huawei.NewForAccount(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.HTTPClient().Transport = aidevRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "auth.huaweicloud.com" {
			resp := aidevMockResponse(302, "")
			resp.Header.Set("Location", "https://developer.huaweicloud.com/?ticket=ST-12345-sso&locale=zh-cn")
			return resp, nil
		}
		resp := aidevMockResponse(200, "developer spa")
		resp.Request = r
		return resp, nil
	})
	if err := refreshDeveloperSession(s); err != nil {
		t.Fatalf("valid CAS redirect with cbc-sid should not fail when _fr_ssid is expired: %v", err)
	}
}
