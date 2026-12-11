package web

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"cloudgrow/internal/account"
)

// handleTaskPolicy stores complete account policies; execution enforcement is separate.
func (s *Server) handleTaskPolicy(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		if id == "" {
			writeJSON(w, map[string]any{"error": "缺少账号 ID"})
			return
		}
		acc, ok := s.store.Get(id)
		if !ok {
			writeJSON(w, map[string]any{"error": "账号不存在"})
			return
		}
		writeJSON(w, map[string]any{"id": id, "tasks": account.TaskDefinitions(), "enabled": acc.TaskEnabledMap()})
	case http.MethodPost:
		if !sameOrigin(r) {
			writeJSONStatus(w, http.StatusForbidden, map[string]any{"error": "跨站请求被拒绝"})
			return
		}
		var req struct {
			ID      string                     `json:"id"`
			Enabled map[string]json.RawMessage `json:"enabled"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil {
			writeJSON(w, map[string]any{"error": "任务策略请求格式无效"})
			return
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			writeJSON(w, map[string]any{"error": "任务策略请求格式无效"})
			return
		}
		req.ID = strings.TrimSpace(req.ID)
		if req.ID == "" {
			writeJSON(w, map[string]any{"error": "缺少账号 ID"})
			return
		}
		definitions := account.TaskDefinitions()
		if len(req.Enabled) != len(definitions) {
			writeJSON(w, map[string]any{"error": "必须提供全部 10 项任务的布尔开关"})
			return
		}
		policy := make(map[string]bool, len(definitions))
		for _, task := range definitions {
			raw, exists := req.Enabled[task.Key]
			value := bytes.TrimSpace(raw)
			if !exists || (!bytes.Equal(value, []byte("true")) && !bytes.Equal(value, []byte("false"))) {
				writeJSON(w, map[string]any{"error": "必须提供全部 10 项已知任务的布尔开关"})
				return
			}
			policy[task.Key] = bytes.Equal(value, []byte("true"))
		}
		// Account task execution holds the same context lock. Never change policy
		// while a browser task is using its account snapshot.
		if !s.mu.TryLock() {
			writeJSON(w, map[string]any{"error": "有任务正在执行，暂时无法修改任务策略，请稍后重试"})
			return
		}
		defer s.mu.Unlock()
		s.jobMu.Lock()
		busy := false
		for _, job := range s.jobs {
			if job.Running && (job.Account == req.ID || job.Account == batchAllID) {
				busy = true
				break
			}
		}
		s.jobMu.Unlock()
		if busy {
			writeJSON(w, map[string]any{"error": "该账号有任务正在运行或排队，请完成后再保存配置"})
			return
		}
		current, exists := s.store.Get(req.ID)
		if !exists {
			writeJSON(w, map[string]any{"error": "账号不存在"})
			return
		}
		guard := loadCycleGuard(cycleGuardPath(s, req.ID))
		changed := false
		for _, definition := range definitions {
			if current.TaskEnabled(definition.Key) != policy[definition.Key] {
				if definition.Cycle == "weekly" {
					guard.WeeklyAttemptDay = ""
					guard.WeeklyDoneISOWeek = ""
					changed = true
				}
				if definition.Cycle == "monthly" {
					guard.MonthlyAttemptDay = ""
					changed = true
				}
			}
		}
		if changed && saveCycleGuard(cycleGuardPath(s, req.ID), guard) != nil {
			writeJSON(w, map[string]any{"error": "任务策略保存失败，请稍后重试"})
			return
		}
		if err := s.store.SetTaskPolicy(req.ID, policy); err != nil {
			writeJSON(w, map[string]any{"error": "任务策略保存失败，请稍后重试"})
			return
		}
		s.teleMu.Lock()
		delete(s.stepCache, req.ID)
		s.teleMu.Unlock()
		writeJSON(w, map[string]any{"ok": true, "id": req.ID, "tasks": definitions, "enabled": policy})
	default:
		w.Header().Set("Allow", "GET, POST")
		writeJSONStatus(w, http.StatusMethodNotAllowed, map[string]any{"error": "该接口只接受 GET 或 POST"})
	}
}
