package web

import (
	"bytes"
	"encoding/json"
	"fmt"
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
			ID       string                     `json:"id"`
			ApplyAll bool                       `json:"apply_all"`
			Enabled  map[string]json.RawMessage `json:"enabled"`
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
		if !req.ApplyAll && req.ID == "" {
			writeJSON(w, map[string]any{"error": "缺少账号 ID"})
			return
		}
		definitions := account.TaskDefinitions()
		if len(req.Enabled) != len(definitions) {
			writeJSON(w, map[string]any{"error": fmt.Sprintf("必须提供全部 %d 项任务的布尔开关", len(definitions))})
			return
		}
		policy := make(map[string]bool, len(definitions))
		for _, task := range definitions {
			raw, exists := req.Enabled[task.Key]
			value := bytes.TrimSpace(raw)
			if !exists || (!bytes.Equal(value, []byte("true")) && !bytes.Equal(value, []byte("false"))) {
				writeJSON(w, map[string]any{"error": fmt.Sprintf("必须提供全部 %d 项已知任务的布尔开关", len(definitions))})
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
			if !job.Running {
				continue
			}
			if req.ApplyAll || job.Account == req.ID || job.Account == batchAllID {
				busy = true
				break
			}
		}
		s.jobMu.Unlock()
		if busy {
			if req.ApplyAll {
				writeJSON(w, map[string]any{"error": "当前有任务正在运行或排队，请完成后再批量应用配置"})
			} else {
				writeJSON(w, map[string]any{"error": "该账号有任务正在运行或排队，请完成后再保存配置"})
			}
			return
		}
		var targets []account.Account
		if req.ApplyAll {
			targets = s.store.List()
			if len(targets) == 0 {
				writeJSON(w, map[string]any{"error": "暂无账号可应用配置"})
				return
			}
		} else {
			current, exists := s.store.Get(req.ID)
			if !exists {
				writeJSON(w, map[string]any{"error": "账号不存在"})
				return
			}
			targets = []account.Account{*current}
		}
		appliedIDs := make([]string, 0, len(targets))
		for _, current := range targets {
			guard := loadCycleGuard(cycleGuardPath(s, current.ID))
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
			if changed && saveCycleGuard(cycleGuardPath(s, current.ID), guard) != nil {
				writeJSON(w, map[string]any{"error": "任务策略保存失败，请稍后重试"})
				return
			}
			if err := s.store.SetTaskPolicy(current.ID, policy); err != nil {
				writeJSON(w, map[string]any{"error": "任务策略保存失败，请稍后重试"})
				return
			}
			s.teleMu.Lock()
			delete(s.stepCache, current.ID)
			s.teleMu.Unlock()
			appliedIDs = append(appliedIDs, current.ID)
		}
		if req.ApplyAll {
			writeJSON(w, map[string]any{
				"ok":            true,
				"id":            req.ID,
				"apply_all":     true,
				"applied_count": len(appliedIDs),
				"applied_ids":   appliedIDs,
				"tasks":         definitions,
				"enabled":       policy,
			})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "id": req.ID, "tasks": definitions, "enabled": policy})
	default:
		w.Header().Set("Allow", "GET, POST")
		writeJSONStatus(w, http.StatusMethodNotAllowed, map[string]any{"error": "该接口只接受 GET 或 POST"})
	}
}
