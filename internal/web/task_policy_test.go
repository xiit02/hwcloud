package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cloudgrow/internal/account"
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
