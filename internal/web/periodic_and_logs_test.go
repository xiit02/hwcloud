package web

import (
	"path/filepath"
	"testing"
	"time"

	"cloudgrow/internal/huawei"
)

func TestClassifyLogLevels(t *testing.T) {
	cases := []struct {
		tag  string
		msg  string
		want string
	}{
		{"任务", "结束：账号统计：成功 1 个，失败 0 个（耗时 1s）", "ok"},
		{"任务", "「每日任务」结束：账号统计：成功 0 个，失败 1 个（耗时 5s）", "error"},
		{"任务", "「每日任务」已完成（1/1 账号全部成功，耗时 1s）", "ok"},
		{"任务", "hw_01 每日任务已全部完成（5/5），跳过", "ok"},
		{"keepalive-bg", "hw_01 会话失效，已通过账密自动重登恢复", "ok"},
		{"keepalive-bg", "hw_01 自动重登失败：触发滑块验证", "error"},
		{"keepalive-bg", "hw_01 保活未恢复：SSO 会话已失效(auth code=0)", "error"},
		{"月度", "hw_01 本月展览馆作品已提交，等待审核（防重复投稿）", "warn"},
		{"日常", "  ⏳ 鸿蒙代码仓 Star：已点击 Star，等待华为云同步（48s）", "ok"},
		{"推送", "Bark 已发送（任务完成）：✅ 华为云 · 每日任务成功", "ok"},
		{"任务", "「每月任务」hw_01 状态查询失败，继续执行：任务状态查询超时（45s）", "error"},
		{"定时", "已开启「每日顺带检查周/月任务」，跳过同时间重复触发的「每周任务」", "warn"},
	}
	for _, tc := range cases {
		if got := classifyLog(tc.tag, tc.msg); got != tc.want {
			t.Fatalf("classifyLog(%q, %q) = %q, want %q", tc.tag, tc.msg, got, tc.want)
		}
	}
}

func TestCycleGuardWeeklyAndMonthly(t *testing.T) {
	mon := time.Date(2026, 12, 7, 9, 0, 0, 0, time.Local)
	tue := mon.AddDate(0, 0, 1)
	nextMon := mon.AddDate(0, 0, 7)
	nextMonth := time.Date(2027, 1, 2, 9, 0, 0, 0, time.Local)

	g := cycleGuardState{}
	if ok, _ := shouldAutoRunWeekly(g, mon); !ok {
		t.Fatal("fresh guard should allow weekly run")
	}

	g.WeeklyAttemptDay = mon.Format("2006-01-02")
	if ok, _ := shouldAutoRunWeekly(g, mon); ok {
		t.Fatal("same-day retry should be blocked")
	}
	if ok, _ := shouldAutoRunWeekly(g, tue); !ok {
		t.Fatal("failed attempt should retry on next day")
	}

	g.WeeklyDoneISOWeek = isoWeekKey(mon)
	if ok, _ := shouldAutoRunWeekly(g, tue); ok {
		t.Fatal("completed ISO week should skip same week")
	}
	if ok, _ := shouldAutoRunWeekly(g, nextMon); !ok {
		t.Fatal("next ISO week should allow weekly run again")
	}

	g.MonthlyAttemptDay = mon.Format("2006-01-02")
	if ok, _ := shouldAutoRunMonthly(g, mon); ok {
		t.Fatal("same-day monthly retry should be blocked")
	}
	if ok, _ := shouldAutoRunMonthly(g, tue); !ok {
		t.Fatal("unsubmitted monthly failure should retry next day")
	}

	g.MonthlySubmittedMonth = mon.Format("2006-01")
	if ok, _ := shouldAutoRunMonthly(g, tue); ok {
		t.Fatal("submitted month must prevent duplicate gallery submission")
	}
	if ok, _ := shouldAutoRunMonthly(g, nextMonth); !ok {
		t.Fatal("new calendar month should allow monthly run")
	}

	tmp := filepath.Join(t.TempDir(), "cycle_guard.json")
	if err := saveCycleGuard(tmp, g); err != nil {
		t.Fatalf("saveCycleGuard: %v", err)
	}
	reloaded := loadCycleGuard(tmp)
	if reloaded != g {
		t.Fatalf("roundtrip mismatch: got %+v want %+v", reloaded, g)
	}
}

func TestMonthlyWiredInBatchAndPush(t *testing.T) {
	mTags := batchMustDo["monthly"]
	if len(mTags) != 1 || mTags[0] != huawei.TagPublishGallery {
		t.Fatalf("unexpected batchMustDo[monthly]: %+v", mTags)
	}
	if !pushWorthyTask("monthly") {
		t.Fatal("monthly should trigger push notifications")
	}
	if taskLabel("monthly") == "monthly" {
		t.Fatal("taskLabel(monthly) should return Chinese label")
	}
}

func TestSchedulerV2AutoSyncPeriodic(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "scheduler_v2_config.json")
	s := NewSchedulerV2(nil, cfgPath)
	if err := s.LoadConfig(); err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if !s.IsAutoSyncPeriodic() {
		t.Fatal("AutoSyncPeriodic should default to true")
	}
	if err := s.SetAutoSyncPeriodic(false); err != nil {
		t.Fatalf("SetAutoSyncPeriodic(false): %v", err)
	}

	reloaded := NewSchedulerV2(nil, cfgPath)
	if err := reloaded.LoadConfig(); err != nil {
		t.Fatalf("reload LoadConfig: %v", err)
	}
	if reloaded.IsAutoSyncPeriodic() {
		t.Fatal("reloaded AutoSyncPeriodic should be false")
	}

	// 独立开关持久化测试（周常开、月度关、全跳过静默关）
	wOn, mOff, sOff := true, false, false
	if err := reloaded.SetCruiseOptions(&wOn, &mOff, &sOff); err != nil {
		t.Fatalf("SetCruiseOptions: %v", err)
	}
	reloaded2 := NewSchedulerV2(nil, cfgPath)
	if err := reloaded2.LoadConfig(); err != nil {
		t.Fatalf("reload2 LoadConfig: %v", err)
	}
	if !reloaded2.IsAutoSyncWeekly() || reloaded2.IsAutoSyncMonthly() || reloaded2.IsSilentOnAllSkipped() || !reloaded2.IsAutoSyncPeriodic() {
		t.Fatalf("unexpected cruise options after reload: weekly=%v monthly=%v silent=%v periodic=%v",
			reloaded2.IsAutoSyncWeekly(), reloaded2.IsAutoSyncMonthly(), reloaded2.IsSilentOnAllSkipped(), reloaded2.IsAutoSyncPeriodic())
	}
}

func TestSummarizeStepsPendingSyncAndFailureFormat(t *testing.T) {
	steps := []map[string]any{
		{"name": "签到", "ok": true, "msg": "签到成功 +10"},
		{"name": "DevSpace", "ok": true, "msg": "已体验 +30"},
		{"name": "鸿蒙浏览案例", "ok": true, "msg": "已完成 +10"},
		{"name": "鸿蒙Star", "ok": true, "pending_sync": true, "msg": "已点击 Star，等待华为云同步（5~15 分钟）"},
		{"name": "AI云原生浏览案例", "ok": true, "msg": "已完成 +30"},
	}
	res := summarizeSteps("日常", steps)
	if ok, _ := res["ok"].(bool); !ok {
		t.Fatalf("pending_sync step should not fail daily run: %+v", res)
	}
	if got := res["msg"]; got != "日常：成功 5（含 1 项待同步）" {
		t.Fatalf("unexpected pending_sync summary: %v", got)
	}
	// Format failure reason must never leak Go <nil> placeholders
	reason := formatStarFailureReason(map[string]any{
		"reason": nil,
		"msg":    "GitCode 登录已过期",
		"failed": nil,
	})
	if reason != "GitCode 登录已过期" {
		t.Fatalf("unexpected formatted reason: %q", reason)
	}
}

func TestSchedulerV2SequentialAndSameMinuteDedup(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "scheduler_v2_config.json")
	s := NewSchedulerV2(nil, cfgPath)
	if err := s.LoadConfig(); err != nil {
		t.Fatal(err)
	}
	// 模拟用户三个规则都设在 09:00 且顺序乱序（monthly 在前）
	s.config.Tasks = []TaskConfigV2{
		{Name: "monthly", Schedules: []ScheduleConfig{{ID: "m1", Time: "09:00", Accounts: []string{"all"}, Enabled: true}}},
		{Name: "weekly", Schedules: []ScheduleConfig{{ID: "w1", Time: "09:00", Accounts: []string{"all"}, Enabled: true}}},
		{Name: "daily", Schedules: []ScheduleConfig{{ID: "d1", Time: "09:00", Accounts: []string{"all"}, Enabled: true}}},
	}

	at9 := time.Date(2026, 12, 6, 9, 0, 0, 0, time.Local)

	// 1. 开启 AutoSyncPeriodic 时，同分钟触发 daily + weekly + monthly 只保留 daily，避免冲突和重复推送
	dueAuto := s.collectDueItems(s.config.Tasks, at9, true)
	if len(dueAuto) != 1 || dueAuto[0].taskName != "daily" {
		t.Fatalf("expected only daily when autoSync=true, got %+v", dueAuto)
	}

	// 2. 关闭 AutoSyncPeriodic 时，严格按 daily -> weekly -> monthly 顺序排队串行执行
	s.lastRun = map[string]time.Time{}
	dueAll := s.collectDueItems(s.config.Tasks, at9, false)
	if len(dueAll) != 3 || dueAll[0].taskName != "daily" || dueAll[1].taskName != "weekly" || dueAll[2].taskName != "monthly" {
		t.Fatalf("expected ordered [daily weekly monthly], got %+v", dueAll)
	}

	var ranOrder []string
	s.runHook = func(taskName string, schedule ScheduleConfig) {
		ranOrder = append(ranOrder, taskName)
	}
	s.executeDueBatch(dueAll)
	if len(ranOrder) != 3 || ranOrder[0] != "daily" || ranOrder[1] != "weekly" || ranOrder[2] != "monthly" {
		t.Fatalf("unexpected sequential run order: %v", ranOrder)
	}
}
