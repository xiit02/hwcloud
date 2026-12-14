package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cloudgrow/internal/account"
	"cloudgrow/internal/config"
)

func newPolicyTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	t.Setenv("CLOUDGROW_HOME", t.TempDir())
	s, err := NewServer("")
	if err != nil {
		t.Fatal(err)
	}
	acc, err := s.store.Add("policy-fixture", "")
	if err != nil {
		t.Fatal(err)
	}
	return s, acc.ID
}
func policyRequest(t *testing.T, s *Server, method, url string, body any, origin string) (int, map[string]any) {
	t.Helper()
	var raw []byte
	if body != nil {
		var err error
		raw, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, url, bytes.NewReader(raw))
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	rec := httptest.NewRecorder()
	s.handleTaskPolicy(rec, req)
	var result map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(rec.Body.String(), err)
	}
	return rec.Code, result
}
func TestTaskPolicyGetLegacyAndSaveComplete(t *testing.T) {
	s, id := newPolicyTestServer(t)
	_, out := policyRequest(t, s, http.MethodGet, "/api/accounts/task-policy?id="+id, nil, "")
	enabled := out["enabled"].(map[string]any)
	if out["id"] != id || len(out["tasks"].([]any)) != 11 || len(enabled) != 11 {
		t.Fatalf("invalid response: %+v", out)
	}
	for key, value := range enabled {
		if value != (key != "codearts_daily_sign") {
			t.Fatalf("incorrect legacy default: %s", key)
		}
	}
	policy := map[string]bool{}
	for _, task := range account.TaskDefinitions() {
		policy[task.Key] = task.Key == "daily_login"
	}
	_, out = policyRequest(t, s, http.MethodPost, "/api/accounts/task-policy", map[string]any{"id": id, "enabled": policy}, "")
	if out["ok"] != true {
		t.Fatal(out)
	}
	_, out = policyRequest(t, s, http.MethodGet, "/api/accounts/task-policy?id="+id, nil, "")
	enabled = out["enabled"].(map[string]any)
	if enabled["daily_login"] != true || enabled["ai_devspace_try"] != false {
		t.Fatal(enabled)
	}
	raw, err := os.ReadFile(filepath.Join(s.store.AccountDir(id), "account.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved account.Account
	if err = json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved.TaskPolicy) != 11 || saved.TaskEnabled("ai_devspace_try") {
		t.Fatal("complete policy not saved")
	}
}
func TestTaskPolicyRejectsIncompleteOrNonBoolean(t *testing.T) {
	s, id := newPolicyTestServer(t)
	base := func() map[string]any {
		m := map[string]any{}
		for _, task := range account.TaskDefinitions() {
			m[task.Key] = true
		}
		return m
	}
	for _, name := range []string{"missing", "unknown", "string", "number", "null", "extra"} {
		t.Run(name, func(t *testing.T) {
			m := base()
			switch name {
			case "missing":
				delete(m, "daily_login")
			case "unknown":
				delete(m, "daily_login")
				m["unknown"] = true
			case "string":
				m["daily_login"] = "false"
			case "number":
				m["daily_login"] = 0
			case "null":
				m["daily_login"] = nil
			case "extra":
				m["unknown"] = true
			}
			_, out := policyRequest(t, s, http.MethodPost, "/api/accounts/task-policy", map[string]any{"id": id, "enabled": m}, "")
			if out["error"] == nil || out["ok"] == true {
				t.Fatal("invalid policy accepted", out)
			}
			current, _ := s.store.Get(id)
			if current.TaskPolicy != nil {
				t.Fatal("rejected policy changed account")
			}
		})
	}
}
func TestTaskPolicyBusyOriginMethodsAndLimits(t *testing.T) {
	s, id := newPolicyTestServer(t)
	policy := map[string]bool{}
	for _, task := range account.TaskDefinitions() {
		policy[task.Key] = true
	}
	body := map[string]any{"id": id, "enabled": policy}
	s.mu.Lock()
	_, out := policyRequest(t, s, http.MethodPost, "/api/accounts/task-policy", body, "")
	s.mu.Unlock()
	if out["error"] == nil || !strings.Contains(out["error"].(string), "任务正在执行") {
		t.Fatal(out)
	}
	status, out := policyRequest(t, s, http.MethodPost, "/api/accounts/task-policy", body, "https://other.example")
	if status != http.StatusForbidden || out["error"] == nil {
		t.Fatal(status, out)
	}
	status, _ = policyRequest(t, s, http.MethodDelete, "/api/accounts/task-policy", nil, "")
	if status != http.StatusMethodNotAllowed {
		t.Fatal(status)
	}
	for _, url := range []string{"/api/accounts/task-policy", "/api/accounts/task-policy?id=missing"} {
		_, out = policyRequest(t, s, http.MethodGet, url, nil, "")
		if out["error"] == nil {
			t.Fatal(url, out)
		}
	}
	for _, raw := range []string{`{"id":"` + strings.Repeat("x", 17000) + `"}`, `{"id":"` + id + `","enabled":{}} {}`, `not-json`} {
		req := httptest.NewRequest(http.MethodPost, "/api/accounts/task-policy", strings.NewReader(raw))
		rec := httptest.NewRecorder()
		s.handleTaskPolicy(rec, req)
		if !strings.Contains(rec.Body.String(), `"error"`) {
			t.Fatal("invalid body accepted")
		}
	}
}
func TestSamePhoneManualLoginIsolation(t *testing.T) {
	s, _ := newPolicyTestServer(t)
	oldLogin := loginHuaweiUser
	t.Cleanup(func() { loginHuaweiUser = oldLogin })
	current := "tenant-a"
	loginHuaweiUser = func(int) (string, error) {
		dir := config.StateDir()
		if err := os.MkdirAll(dir, 0700); err != nil {
			return "", err
		}
		return current, os.WriteFile(filepath.Join(dir, "cookies.json"), []byte(current), 0600)
	}
	request := func(body string) map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		s.handleManualLogin(rec, httptest.NewRequest("POST", "/api/accounts/manual-login", strings.NewReader(body)))
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out["ok"] != true {
			t.Fatal(out)
		}
		return out
	}
	a := request(`{"phone":"13800138000","login_account":"tenant-a","password":"pass-a"}`)
	current = "tenant-b"
	b := request(`{"phone":"13800138000","login_account":"tenant-b","password":"pass-b"}`)
	if a["id"] == b["id"] {
		t.Fatal("same phone merged two accounts")
	}
	for _, row := range []struct{ id, login string }{{a["id"].(string), "tenant-a"}, {b["id"].(string), "tenant-b"}} {
		data, err := os.ReadFile(filepath.Join(s.store.AccountDir(row.id), "state", "cookies.json"))
		if err != nil || string(data) != row.login {
			t.Fatalf("session crossed accounts: %s %v", data, err)
		}
		acc, _ := s.store.Get(row.id)
		if resolveLoginTarget(*acc) != row.login {
			t.Fatal("automatic login uses phone instead of unique login")
		}
	}
	id := a["id"].(string)
	rec := httptest.NewRecorder()
	s.handleSetPassword(rec, httptest.NewRequest("POST", "/api/accounts/set-password", strings.NewReader(`{"id":"`+id+`","login_account":"new-login-a","password":"new-pass"}`)))
	acc, _ := s.store.Get(id)
	if acc.Phone != "13800138000" || acc.LoginAccount != "new-login-a" {
		t.Fatal("saving login overwrote phone")
	}
}

func TestTaskPolicySaveErrorDoesNotLeakFilesystem(t *testing.T) {
	s, id := newPolicyTestServer(t)
	policy := map[string]bool{}
	for _, task := range account.TaskDefinitions() {
		policy[task.Key] = true
	}
	file := filepath.Join(s.store.AccountDir(id), "account.json")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(file, 0700); err != nil {
		t.Fatal(err)
	}
	_, out := policyRequest(t, s, http.MethodPost, "/api/accounts/task-policy", map[string]any{"id": id, "enabled": policy}, "")
	if out["error"] != "任务策略保存失败，请稍后重试" {
		t.Fatal(out)
	}
	if strings.Contains(out["error"].(string), file) {
		t.Fatal("leaked file path")
	}
}

func TestTaskPolicyApplyAllAccounts(t *testing.T) {
	s, idA := newPolicyTestServer(t)
	accB, err := s.store.Add("policy-fixture-b", "")
	if err != nil {
		t.Fatal(err)
	}
	idB := accB.ID

	policy := map[string]bool{}
	for _, task := range account.TaskDefinitions() {
		policy[task.Key] = task.Key == "daily_login" || task.Key == "ai_native_daily_case" || task.Key == "codearts_daily_sign"
	}

	s.jobMu.Lock()
	s.jobs["running-b"] = &jobState{ID: "running-b", Account: idB, Running: true}
	s.jobMu.Unlock()
	_, busyOut := policyRequest(t, s, http.MethodPost, "/api/accounts/task-policy", map[string]any{
		"id":        idA,
		"apply_all": true,
		"enabled":   policy,
	}, "")
	if busyOut["error"] == nil || !strings.Contains(busyOut["error"].(string), "批量应用") {
		t.Fatalf("expected busy rejection during apply_all, got: %+v", busyOut)
	}
	s.jobMu.Lock()
	delete(s.jobs, "running-b")
	s.jobMu.Unlock()

	_, out := policyRequest(t, s, http.MethodPost, "/api/accounts/task-policy", map[string]any{
		"id":        idA,
		"apply_all": true,
		"enabled":   policy,
	}, "")
	if out["ok"] != true || out["apply_all"] != true || int(out["applied_count"].(float64)) != 2 {
		t.Fatalf("unexpected apply_all response: %+v", out)
	}

	for _, id := range []string{idA, idB} {
		_, getOut := policyRequest(t, s, http.MethodGet, "/api/accounts/task-policy?id="+id, nil, "")
		enabled := getOut["enabled"].(map[string]any)
		if enabled["daily_login"] != true || enabled["ai_native_daily_case"] != true || enabled["codearts_daily_sign"] != true || enabled["ai_devspace_try"] != false {
			t.Fatalf("account %s policy not synced: %+v", id, enabled)
		}
	}
}

func TestManualLoginPassesPrefillCredentials(t *testing.T) {
	s, _ := newPolicyTestServer(t)
	oldLegacy := loginHuaweiUser
	oldPrefill := loginHuaweiUserPrefill
	t.Cleanup(func() {
		loginHuaweiUser = oldLegacy
		loginHuaweiUserPrefill = oldPrefill
	})
	loginHuaweiUser = nil
	var gotLogin, gotPass string
	loginHuaweiUserPrefill = func(_ int, loginID, password string) (string, error) {
		gotLogin = loginID
		gotPass = password
		dir := config.StateDir()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", err
		}
		return "hw_prefill_user", os.WriteFile(filepath.Join(dir, "cookies.json"), []byte("ok"), 0o600)
	}

	rec := httptest.NewRecorder()
	s.handleManualLogin(rec, httptest.NewRequest(http.MethodPost, "/api/accounts/manual-login", strings.NewReader(`{"phone":"13800138000","login_account":"hw_prefill_user","password":"secret-123"}`)))
	if !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("manual login failed: %s", rec.Body.String())
	}
	if gotLogin != "hw_prefill_user" || gotPass != "secret-123" {
		t.Fatalf("expected prefill (hw_prefill_user, secret-123), got (%q, %q)", gotLogin, gotPass)
	}

	// Verify wrong_password error surfaces stage=wrong_password and cleans staging dir
	loginHuaweiUserPrefill = func(_ int, _, _ string) (string, error) {
		return "", errors.New("华为云账号或密码错误，请核对后重试")
	}
	rec2 := httptest.NewRecorder()
	s.handleManualLogin(rec2, httptest.NewRequest(http.MethodPost, "/api/accounts/manual-login", strings.NewReader(`{"login_account":"bad@example.com","password":"wrong"}`)))
	if !strings.Contains(rec2.Body.String(), `"stage":"wrong_password"`) || !strings.Contains(rec2.Body.String(), "账号或密码错误") {
		t.Fatalf("expected wrong_password stage and error, got: %s", rec2.Body.String())
	}
}
