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
)

func TestGitCodeCredentialsVerifyBeforeSave(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(map[bool]string{false: "first_bad_password", true: "preserve_existing"}[existing], func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("CLOUDGROW_HOME", home)
			s, err := NewServer("")
			if err != nil {
				t.Fatal(err)
			}
			a, err := s.store.Add("test-account", "")
			if err != nil {
				t.Fatal(err)
			}
			if existing {
				if err := s.store.Update(a.ID, func(a *account.Account) {
					a.GitCodeUser = "old-user"
					a.GitCodePass = "known-good"
					a.GitCodeBindState = "bound"
					a.GitCodeBindMsg = "previous-bound"
				}); err != nil {
					t.Fatal(err)
				}
			}
			accFile := filepath.Join(home, "accounts", a.ID, "account.json")
			before, err := os.ReadFile(accFile)
			if err != nil {
				t.Fatal(err)
			}
			stateFile := filepath.Join(home, "accounts", a.ID, "state", "gitcode_state.json")
			oldState := []byte(`{"cookies":[],"origins":[],"marker":"previous"}`)
			if err = os.WriteFile(stateFile, oldState, 0600); err != nil {
				t.Fatal(err)
			}
			oldVerify := verifyGitCodeCredentials
			t.Cleanup(func() { verifyGitCodeCredentials = oldVerify })
			calls := 0
			verifyGitCodeCredentials = func(user, password string, timeout int) (map[string]any, error) {
				calls++
				if password != "deliberately-wrong" {
					t.Fatal("candidate password not used")
				}
				during, _ := os.ReadFile(accFile)
				if !bytes.Equal(before, during) {
					t.Fatal("credentials changed before verification")
				}
				return nil, errors.New("GitCode 登录失败：用户名或密码错误，请检查后重试")
			}
			body, _ := json.Marshal(map[string]string{"id": a.ID, "user": "candidate-user", "password": "deliberately-wrong"})
			rec := httptest.NewRecorder()
			s.handleGitCodeCreds(rec, httptest.NewRequest(http.MethodPost, "/api/accounts/gitcode", bytes.NewReader(body)))
			if calls != 1 || !strings.Contains(rec.Body.String(), "用户名或密码错误") || strings.Contains(rec.Body.String(), `"ok":true`) {
				t.Fatalf("unexpected response %s", rec.Body.String())
			}
			after, _ := os.ReadFile(accFile)
			if !bytes.Equal(before, after) {
				t.Fatal("failed login overwrote account file")
			}
			stateAfter, _ := os.ReadFile(stateFile)
			if !bytes.Equal(oldState, stateAfter) {
				t.Fatal("failed login overwrote active session")
			}
		})
	}
}

func TestGitCodeCredentialsCommitOnlySuccessfulState(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLOUDGROW_HOME", home)
	s, err := NewServer("")
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.store.Add("test-account", "")
	if err != nil {
		t.Fatal(err)
	}
	oldVerify := verifyGitCodeCredentials
	t.Cleanup(func() { verifyGitCodeCredentials = oldVerify })
	verifiedState := []byte(`{"cookies":[],"origins":[]}`)
	verifyGitCodeCredentials = func(user, password string, timeout int) (map[string]any, error) {
		return map[string]any{"username": "canonical-user", "verified_storage_state": verifiedState}, nil
	}
	req := `{"id":"test-account","user":"test@example.com","password":"good-test-value"}`
	rec := httptest.NewRecorder()
	s.handleGitCodeCreds(rec, httptest.NewRequest(http.MethodPost, "/api/accounts/gitcode", strings.NewReader(req)))
	var response map[string]any
	if err = json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response["credentials_verified"] != true || response["gitcode_username"] != "canonical-user" {
		t.Fatalf("bad success: %v", response)
	}
	if strings.Contains(rec.Body.String(), "good-test-value") || strings.Contains(rec.Body.String(), "verified_storage_state") {
		t.Fatal("private data exposed")
	}
	saved, _ := s.store.Get(a.ID)
	if saved.GitCodeUser != "canonical-user" || saved.GitCodePass != "good-test-value" {
		t.Fatal("verified credentials not committed")
	}
	raw, err := os.ReadFile(filepath.Join(home, "accounts", a.ID, "state", "gitcode_state.json"))
	if err != nil || !bytes.Equal(raw, verifiedState) {
		t.Fatal("verified state not committed")
	}
	calls := 0
	verifyGitCodeCredentials = func(string, string, int) (map[string]any, error) { calls++; return nil, nil }
	rec = httptest.NewRecorder()
	s.handleGitCodeCreds(rec, httptest.NewRequest(http.MethodPost, "/api/accounts/gitcode", strings.NewReader(`{"id":"test-account","user":"other-user","password":""}`)))
	if calls != 0 || !strings.Contains(rec.Body.String(), "同时输入密码") {
		t.Fatal("blank password paired with different user")
	}
}
