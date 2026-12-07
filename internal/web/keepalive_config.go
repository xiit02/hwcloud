package web

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"cloudgrow/internal/config"
	"cloudgrow/internal/fsutil"
)

const defaultKeepAliveMinutes = 15

var allowedKeepAliveMinutes = map[int]bool{
	15: true,
	20: true,
	30: true,
	60: true,
}

type keepAliveDiskConfig struct {
	IntervalMinutes int `json:"interval_minutes"`
}

func keepAliveConfigPath() string {
	return filepath.Join(config.Root(), "state", "keepalive_config.json")
}

func loadKeepAliveMinutes() int {
	raw, err := os.ReadFile(keepAliveConfigPath())
	if err != nil {
		return defaultKeepAliveMinutes
	}
	var cfg keepAliveDiskConfig
	if json.Unmarshal(raw, &cfg) != nil || !allowedKeepAliveMinutes[cfg.IntervalMinutes] {
		return defaultKeepAliveMinutes
	}
	return cfg.IntervalMinutes
}

func saveKeepAliveMinutes(min int) error {
	b, err := json.MarshalIndent(keepAliveDiskConfig{IntervalMinutes: min}, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(keepAliveConfigPath(), b, 0o600)
}

func (s *Server) keepAliveMinutes() int {
	s.teleMu.RLock()
	m := s.kaIntervalMin
	s.teleMu.RUnlock()
	if allowedKeepAliveMinutes[m] {
		return m
	}
	return loadKeepAliveMinutes()
}

func (s *Server) keepAliveInterval() time.Duration {
	return time.Duration(s.keepAliveMinutes()) * time.Minute
}

func (s *Server) setKeepAliveMinutes(min int) error {
	if !allowedKeepAliveMinutes[min] {
		return os.ErrInvalid
	}
	if err := saveKeepAliveMinutes(min); err != nil {
		return err
	}
	now := time.Now()
	s.teleMu.Lock()
	s.kaIntervalMin = min
	if !s.nextKeepAliveAt.IsZero() {
		s.nextKeepAliveAt = now.Add(time.Duration(min) * time.Minute)
	}
	s.teleMu.Unlock()

	if s.kaResetCh != nil {
		select {
		case s.kaResetCh <- struct{}{}:
		default:
		}
	}
	return nil
}

func (s *Server) handleKeepAliveConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		writeJSON(w, map[string]any{
			"interval_minutes": s.keepAliveMinutes(),
			"allowed":          []int{15, 20, 30, 60},
		})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		IntervalMinutes int `json:"interval_minutes"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !allowedKeepAliveMinutes[req.IntervalMinutes] {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{
			"error": "保活间隔仅支持 15 / 20 / 30 / 60 分钟",
		})
		return
	}
	if err := s.setKeepAliveMinutes(req.IntervalMinutes); err != nil {
		writeJSON(w, map[string]any{"error": "保存保活配置失败: " + err.Error()})
		return
	}
	svcLog("[keepalive-bg] 保活间隔已调整为每 %d 分钟", req.IntervalMinutes)
	writeJSON(w, map[string]any{
		"ok":               true,
		"interval_minutes": req.IntervalMinutes,
	})
}
