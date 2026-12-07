package web

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"cloudgrow/internal/fsutil"
)

// cycleGuardState records per-account auto-catchup execution history so daily
// sync never spams weekly/monthly submissions across consecutive runs.
type cycleGuardState struct {
	WeeklyAttemptDay      string `json:"weekly_attempt_day,omitempty"`       // YYYY-MM-DD
	WeeklyDoneISOWeek     string `json:"weekly_done_iso_week,omitempty"`     // YYYY-Www
	MonthlyAttemptDay     string `json:"monthly_attempt_day,omitempty"`      // YYYY-MM-DD
	MonthlySubmittedMonth string `json:"monthly_submitted_month,omitempty"`  // YYYY-MM
}

func isoWeekKey(t time.Time) string {
	y, w := t.ISOWeek()
	return fmt.Sprintf("%04d-W%02d", y, w)
}

func cycleGuardPath(s *Server, acctID string) string {
	return filepath.Join(s.store.AccountDir(acctID), "state", "cycle_guard.json")
}

func loadCycleGuard(path string) cycleGuardState {
	var g cycleGuardState
	data, err := os.ReadFile(path)
	if err != nil {
		return g
	}
	_ = json.Unmarshal(data, &g)
	return g
}

func saveCycleGuard(path string, g cycleGuardState) error {
	data, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(path, data, 0o600)
}

func shouldAutoRunWeekly(g cycleGuardState, now time.Time) (bool, string) {
	if g.WeeklyDoneISOWeek == isoWeekKey(now) {
		return false, "本周自动项已处理过，跳过重复执行"
	}
	if g.WeeklyAttemptDay == now.Format("2006-01-02") {
		return false, "今日已尝试补跑过周常，明日再检"
	}
	return true, ""
}

func shouldAutoRunMonthly(g cycleGuardState, now time.Time) (bool, string) {
	if g.MonthlySubmittedMonth == now.Format("2006-01") {
		return false, "本月展览馆作品已提交，等待审核（防重复投稿）"
	}
	if g.MonthlyAttemptDay == now.Format("2006-01-02") {
		return false, "今日已尝试过月度发布，明日再检"
	}
	return true, ""
}
