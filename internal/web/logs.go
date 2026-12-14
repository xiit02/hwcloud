package web

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"cloudgrow/internal/config"
	"cloudgrow/internal/fsutil"
)

// LogEntry represents one structured log entry served to the dark terminal UI.
type LogEntry struct {
	Seq     int64  `json:"seq"`
	Time    string `json:"time"`
	Tag     string `json:"tag"`
	Level   string `json:"level"`
	Message string `json:"message"`
	Raw     string `json:"raw"`
}

const maxLogRing = 800

var (
	logMu        sync.RWMutex
	svcLogFileMu sync.Mutex
	logRing      []LogEntry
	logSeq       int64

	logTagRe  = regexp.MustCompile(`^\[([^\]]+)\]\s*(.*)$`)
	rawTsRe   = regexp.MustCompile(`^\[(\d{4}-\d{2}-\d{2}\s+\d{2}:\d{2}:\d{2})\]\s*(.*)$`)
	zeroFailR = regexp.MustCompile(`(?:失败\s*[:：]?\s*0|失败账号\s*0)($|[^0-9])`)
)

func classifyLog(tag, msg string) string {
	low := strings.ToLower(tag + " " + msg)
	errCheck := zeroFailR.ReplaceAllString(low, "")
	switch {
	case !strings.Contains(errCheck, "失败") &&
		(strings.Contains(low, "重登恢复") || strings.Contains(low, "重登成功") || strings.Contains(low, "续期恢复成功")):
		return "ok"
	case strings.Contains(low, "待人工"), strings.Contains(low, "⚠"):
		return "warn"
	case strings.Contains(errCheck, "失败"), strings.Contains(low, "未完成"),
		strings.Contains(low, "过期"), strings.Contains(low, "失效"),
		strings.Contains(low, "超时"), strings.Contains(low, "异常"),
		strings.Contains(low, "error"), strings.Contains(low, "panic"),
		strings.Contains(low, "refused"), strings.Contains(low, "✗"):
		return "error"
	case strings.Contains(low, "警告"), strings.Contains(low, "warn"),
		strings.Contains(low, "离线"), strings.Contains(low, "未恢复"),
		strings.Contains(low, "占用"), strings.Contains(low, "跳过本轮"),
		strings.Contains(low, "跳过同时间"), strings.Contains(low, "跳过「"),
		strings.Contains(low, "防重复"), strings.Contains(low, "等待审核"),
		strings.Contains(low, "明日再检"):
		return "warn"
	case strings.Contains(low, "成功"), strings.Contains(low, "auth=201"),
		strings.Contains(low, "已主动触活"), strings.Contains(low, "巡检正常"),
		strings.Contains(low, "已完成"), strings.Contains(low, "已全部完成"),
		strings.Contains(low, "已保存"), strings.Contains(low, "已接受"),
		strings.Contains(low, "已发送"), strings.Contains(low, "等待华为云同步"),
		strings.Contains(low, "待同步"), strings.Contains(low, "+30"),
		strings.Contains(low, "+10"), strings.Contains(low, "✓"),
		strings.Contains(low, "⏳"):
		return "ok"
	default:
		return "info"
	}
}

func appendStructuredLog(ts, msg string) {
	tag := "system"
	body := msg
	if m := logTagRe.FindStringSubmatch(msg); len(m) == 3 {
		tag = m[1]
		body = m[2]
	}
	entry := LogEntry{
		Time:    ts,
		Tag:     tag,
		Level:   classifyLog(tag, msg),
		Message: body,
		Raw:     fmt.Sprintf("[%s] %s", ts, msg),
	}

	logMu.Lock()
	logSeq++
	entry.Seq = logSeq
	logRing = append(logRing, entry)
	if len(logRing) > maxLogRing {
		logRing = logRing[len(logRing)-maxLogRing:]
	}
	logMu.Unlock()
}

func recentStructuredLogs(limit int) []LogEntry {
	if limit <= 0 || limit > maxLogRing {
		limit = 300
	}
	logMu.RLock()
	if len(logRing) > 0 {
		start := 0
		if len(logRing) > limit {
			start = len(logRing) - limit
		}
		cp := make([]LogEntry, len(logRing)-start)
		copy(cp, logRing[start:])
		logMu.RUnlock()
		return cp
	}
	logMu.RUnlock()

	// Fallback: parse from service.log on disk when first queried.
	p := filepath.Join(config.Root(), "logs", "service.log")
	data, err := os.ReadFile(p)
	if err != nil {
		return []LogEntry{}
	}
	lines := strings.Split(strings.TrimRight(string(data), "\r\n"), "\n")
	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	out := make([]LogEntry, 0, len(lines))
	var seq int64 = 1
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		ts := ""
		rest := ln
		if m := rawTsRe.FindStringSubmatch(ln); len(m) == 3 {
			ts = m[1]
			rest = m[2]
		}
		tag := "system"
		body := rest
		if m := logTagRe.FindStringSubmatch(rest); len(m) == 3 {
			tag = m[1]
			body = m[2]
		}
		out = append(out, LogEntry{
			Seq:     seq,
			Time:    ts,
			Tag:     tag,
			Level:   classifyLog(tag, rest),
			Message: body,
			Raw:     ln,
		})
		seq++
	}
	return out
}

// svcLog appends one timestamped log line to memory ring buffer, stderr, and logs/service.log.
func svcLog(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	ts := time.Now().Format("2006-01-02 15:04:05")
	line := fmt.Sprintf("[%s] %s\n", ts, msg)

	appendStructuredLog(ts, msg)
	fmt.Fprint(os.Stderr, line)

	svcLogFileMu.Lock()
	defer svcLogFileMu.Unlock()

	dir := filepath.Join(config.Root(), "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	p := filepath.Join(dir, "service.log")
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(line)

	if st, err := f.Stat(); err == nil && st.Size() > 512*1024 {
		if data, err := os.ReadFile(p); err == nil {
			lines := strings.Split(string(data), "\n")
			if len(lines) > 2000 {
				trimmed := strings.Join(lines[len(lines)-2000:], "\n")
				_ = fsutil.WriteFileAtomic(p, []byte(trimmed), 0o644)
			}
		}
	}
}
