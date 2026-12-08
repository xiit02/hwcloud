package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBatchWithoutAccountsDoesNotCreateJob(t *testing.T) {
	t.Setenv("CLOUDGROW_HOME", t.TempDir())
	s, err := NewServer("")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"daily", "weekly", "gallery-publish", "keepalive"} {
		t.Run(name, func(t *testing.T) {
			job, err := s.startBatchJob(name)
			if job != nil || err == nil || !strings.Contains(err.Error(), "暂无华为云账号") {
				t.Fatalf("unexpected empty batch: job=%v err=%v", job, err)
			}
			s.jobMu.Lock()
			n := len(s.jobs)
			s.jobMu.Unlock()
			if n != 0 {
				t.Fatalf("empty batch created %d jobs", n)
			}
			rec := httptest.NewRecorder()
			s.handleRunTask(rec, httptest.NewRequest(http.MethodPost, "/api/accounts/run?id=all&name="+name, nil))
			var response map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			msg, _ := response["error"].(string)
			if !strings.Contains(msg, "暂无华为云账号") || response["async"] != nil || response["job"] != nil {
				t.Fatalf("empty API must reject synchronously: %+v", response)
			}
			s.jobMu.Lock()
			n = len(s.jobs)
			s.jobMu.Unlock()
			if n != 0 {
				t.Fatalf("handler created %d jobs", n)
			}
		})
	}
}
