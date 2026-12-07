package web

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// SchedulerConfigV2 新版调度器配置，支持多账号独立调度与统一巡航开关
type SchedulerConfigV2 struct {
	Tasks              []TaskConfigV2 `json:"tasks"`
	AutoSyncPeriodic   *bool          `json:"auto_sync_periodic,omitempty"`    // 兼容旧总开关（默认 true）
	AutoSyncWeekly     *bool          `json:"auto_sync_weekly,omitempty"`      // 巡航自动补齐周常（默认跟随 AutoSyncPeriodic）
	AutoSyncMonthly    *bool          `json:"auto_sync_monthly,omitempty"`     // 巡航自动投稿月度展览馆（默认跟随 AutoSyncPeriodic）
	SilentOnAllSkipped *bool          `json:"silent_on_all_skipped,omitempty"` // 巡航全跳过时静默不推送（默认 true）
}

// TaskConfigV2 任务配置（daily/weekly/monthly）
type TaskConfigV2 struct {
	Name        string           `json:"name"`        // daily, weekly, monthly
	Description string           `json:"description"` // 任务描述
	Schedules   []ScheduleConfig `json:"schedules"`   // 多个调度时间段
}

// ScheduleConfig 单个调度配置
type ScheduleConfig struct {
	ID       string   `json:"id"`       // 唯一标识
	Time     string   `json:"time"`     // 执行时间 HH:MM
	Weekday  int      `json:"weekday"`  // 周几（1-7，1=Monday），0表示不限
	Day      int      `json:"day"`      // 日期（1-31），0表示不限
	Accounts []string `json:"accounts"` // 账号列表，["all"]表示所有账号
	Enabled  bool     `json:"enabled"`  // 是否启用
}

type dueScheduleItem struct {
	taskName string
	schedule ScheduleConfig
}

// SchedulerV2 新版调度器
type SchedulerV2 struct {
	mu         sync.RWMutex
	execMu     sync.Mutex // 严格串行化到期任务，避免并发争抢浏览器和状态锁
	config     *SchedulerConfigV2
	configPath string
	server     *Server
	ticker     *time.Ticker
	stopCh     chan struct{}
	lastRun    map[string]time.Time // 记录每个schedule最后执行时间
	running    bool
	runHook    func(taskName string, schedule ScheduleConfig) // 供单元测试拦截执行顺序
}

// NewSchedulerV2 创建新版调度器
func NewSchedulerV2(server *Server, configPath string) *SchedulerV2 {
	return &SchedulerV2{
		server:     server,
		configPath: configPath,
		lastRun:    make(map[string]time.Time),
		stopCh:     make(chan struct{}),
	}
}

// LoadConfig 加载配置
func (s *SchedulerV2) LoadConfig() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := os.Stat(s.configPath); os.IsNotExist(err) {
		s.config = s.defaultConfig()
		return s.saveConfigLocked()
	}

	data, err := os.ReadFile(s.configPath)
	if err != nil {
		return fmt.Errorf("读取配置文件失败: %w", err)
	}

	var config SchedulerConfigV2
	if err := json.Unmarshal(data, &config); err != nil {
		return fmt.Errorf("解析配置文件失败: %w", err)
	}

	s.config = &config
	return nil
}

// SaveConfig 保存配置
func (s *SchedulerV2) SaveConfig() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveConfigLocked()
}

func (s *SchedulerV2) saveConfigLocked() error {
	data, err := json.MarshalIndent(s.config, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化配置失败: %w", err)
	}

	dir := filepath.Dir(s.configPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("创建配置目录失败: %w", err)
	}

	if err := os.WriteFile(s.configPath, data, 0644); err != nil {
		return fmt.Errorf("写入配置文件失败: %w", err)
	}

	return nil
}

// defaultConfig 返回默认配置
func (s *SchedulerV2) defaultConfig() *SchedulerConfigV2 {
	on := true
	wOn := true
	mOn := true
	silent := true
	return &SchedulerConfigV2{
		AutoSyncPeriodic:   &on,
		AutoSyncWeekly:     &wOn,
		AutoSyncMonthly:    &mOn,
		SilentOnAllSkipped: &silent,
		Tasks: []TaskConfigV2{
			{
				Name:        "daily",
				Description: "每日任务",
				Schedules:   []ScheduleConfig{},
			},
			{
				Name:        "weekly",
				Description: "每周任务",
				Schedules:   []ScheduleConfig{},
			},
			{
				Name:        "monthly",
				Description: "每月任务",
				Schedules:   []ScheduleConfig{},
			},
		},
	}
}

// Start 启动调度器
func (s *SchedulerV2) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.running {
		return fmt.Errorf("调度器已在运行")
	}

	if s.config == nil {
		return fmt.Errorf("配置未加载")
	}

	// 每分钟检查一次
	s.ticker = time.NewTicker(1 * time.Minute)
	s.running = true

	go s.run()

	totalSchedules := 0
	for _, task := range s.config.Tasks {
		totalSchedules += len(task.Schedules)
	}
	svcLog("[定时] 内置调度器已启动（共 %d 条规则）", totalSchedules)
	return nil
}

// Stop 停止调度器
func (s *SchedulerV2) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.running {
		return
	}

	close(s.stopCh)
	s.ticker.Stop()
	s.running = false
	svcLog("[定时] 内置调度器已停止")
}

// run 调度器主循环
func (s *SchedulerV2) run() {
	// 立即检查一次
	s.checkAndRun()

	for {
		select {
		case <-s.ticker.C:
			s.checkAndRun()
		case <-s.stopCh:
			return
		}
	}
}

func scheduleTaskPriority(taskName string) int {
	switch taskName {
	case "daily":
		return 0
	case "weekly":
		return 1
	case "monthly":
		return 2
	default:
		return 3
	}
}

func isAllAccountsSchedule(sch ScheduleConfig) bool {
	return len(sch.Accounts) == 1 && sch.Accounts[0] == "all"
}

// checkAndRun 检查并按序串行运行到期的任务
func (s *SchedulerV2) checkAndRun() {
	s.checkAndRunAt(time.Now())
}

func (s *SchedulerV2) checkAndRunAt(now time.Time) {
	s.mu.RLock()
	if s.config == nil {
		s.mu.RUnlock()
		return
	}
	tasks := make([]TaskConfigV2, len(s.config.Tasks))
	copy(tasks, s.config.Tasks)
	autoSync := s.config.AutoSyncPeriodic == nil || *s.config.AutoSyncPeriodic
	s.mu.RUnlock()

	due := s.collectDueItems(tasks, now, autoSync)
	if len(due) == 0 {
		return
	}
	go s.executeDueBatch(due)
}

func (s *SchedulerV2) collectDueItems(tasks []TaskConfigV2, now time.Time, autoSync bool) []dueScheduleItem {
	var matched []dueScheduleItem
	for _, task := range tasks {
		for _, schedule := range task.Schedules {
			if !schedule.Enabled {
				continue
			}
			if s.shouldRun(schedule, now) {
				matched = append(matched, dueScheduleItem{taskName: task.Name, schedule: schedule})
			}
		}
	}
	if len(matched) == 0 {
		return nil
	}

	// 固定按 daily -> weekly -> monthly 顺序排队
	sort.SliceStable(matched, func(i, j int) bool {
		return scheduleTaskPriority(matched[i].taskName) < scheduleTaskPriority(matched[j].taskName)
	})

	// 立即记录本次触发时间，避免前一个任务耗时超过 1 分钟时被下一轮 ticker 重复触发
	s.mu.Lock()
	for _, item := range matched {
		s.lastRun[item.schedule.ID] = now
	}
	s.mu.Unlock()

	hasDailyAll := false
	for _, item := range matched {
		if item.taskName == "daily" && isAllAccountsSchedule(item.schedule) {
			hasDailyAll = true
			break
		}
	}

	filtered := make([]dueScheduleItem, 0, len(matched))
	for _, item := range matched {
		if autoSync && hasDailyAll && isAllAccountsSchedule(item.schedule) && (item.taskName == "weekly" || item.taskName == "monthly") {
			svcLog("[定时] 已开启「每日顺带检查周/月任务」，跳过同时间重复触发的「%s」", taskLabel(item.taskName))
			continue
		}
		filtered = append(filtered, item)
	}
	return filtered
}

func (s *SchedulerV2) executeDueBatch(items []dueScheduleItem) {
	s.execMu.Lock()
	defer s.execMu.Unlock()
	for _, item := range items {
		s.executeSchedule(item.taskName, item.schedule)
	}
}

// shouldRun 判断调度是否应该运行
func (s *SchedulerV2) shouldRun(schedule ScheduleConfig, now time.Time) bool {
	s.mu.RLock()
	lastRun, exists := s.lastRun[schedule.ID]
	s.mu.RUnlock()

	// 如果从未运行过，或者上次运行时间不在同一分钟，则检查时间
	if !exists || now.Sub(lastRun) >= 1*time.Minute {
		return s.timeMatches(schedule, now)
	}

	return false
}

// timeMatches 检查时间是否匹配
func (s *SchedulerV2) timeMatches(schedule ScheduleConfig, t time.Time) bool {
	// 解析时间 HH:MM
	var hour, minute int
	if _, err := fmt.Sscanf(schedule.Time, "%d:%d", &hour, &minute); err != nil {
		svcLog("[定时] 无效的时间格式：%s", schedule.Time)
		return false
	}

	// 检查时分是否匹配
	if t.Hour() != hour || t.Minute() != minute {
		return false
	}

	// 检查星期几（如果指定）
	if schedule.Weekday > 0 {
		// Go的Weekday: 0=Sunday, 1=Monday, ...
		// 我们的配置: 1=Monday, 7=Sunday
		weekday := int(t.Weekday())
		if weekday == 0 {
			weekday = 7
		}
		if weekday != schedule.Weekday {
			return false
		}
	}

	// 检查日期（如果指定）
	if schedule.Day > 0 && t.Day() != schedule.Day {
		return false
	}

	return true
}

// executeSchedule 串行执行单条调度并等待其完成
func (s *SchedulerV2) executeSchedule(taskName string, schedule ScheduleConfig) {
	if s.runHook != nil {
		s.runHook(taskName, schedule)
		return
	}
	if s.server == nil {
		return
	}
	if isAllAccountsSchedule(schedule) {
		svcLog("[定时] 触发规则「%s」（%s · 全部账号）", taskLabel(taskName), schedule.Time)
		s.executeTaskForAllAccounts(taskName, schedule.ID)
	} else {
		svcLog("[定时] 触发规则「%s」（%s · 指定 %d 个账号）", taskLabel(taskName), schedule.Time, len(schedule.Accounts))
		s.executeTaskForAccounts(taskName, schedule.Accounts, schedule.ID)
	}
}

// executeTaskForAllAccounts 对所有账号执行任务并等待完成
func (s *SchedulerV2) executeTaskForAllAccounts(taskName string, scheduleID string) {
	job, err := s.server.startBatchJob(taskName)
	if err != nil {
		svcLog("[定时]「%s」启动失败：%v", taskLabel(taskName), err)
		return
	}
	if job != nil {
		s.server.waitJobDone(job.ID, 95*time.Minute)
	}
}

// executeTaskForAccounts 对指定账号逐个串行执行任务
func (s *SchedulerV2) executeTaskForAccounts(taskName string, accountIDs []string, scheduleID string) {
	for _, accountID := range accountIDs {
		acc, exists := s.server.store.Get(accountID)
		if !exists {
			svcLog("[定时] 账号 %s 不存在，跳过「%s」", accountID, taskLabel(taskName))
			continue
		}
		s.executeTaskForAccount(taskName, acc.ID, scheduleID)
	}
}

// executeTaskForAccount 对单个账号执行任务并等待完成
func (s *SchedulerV2) executeTaskForAccount(taskName string, accountID string, scheduleID string) {
	job, err := s.server.startJob(accountID, taskName)
	if err != nil {
		svcLog("[定时] 账号 %s「%s」启动失败：%v", accountID, taskLabel(taskName), err)
		return
	}
	if job != nil {
		s.server.waitJobDone(job.ID, 95*time.Minute)
	}
}

// GetConfig 获取配置（线程安全）
func (s *SchedulerV2) GetConfig() *SchedulerConfigV2 {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.config == nil {
		return s.defaultConfig()
	}

	// 返回副本，并补齐默认开关值以便前端直接渲染
	autoSync := s.config.AutoSyncPeriodic == nil || *s.config.AutoSyncPeriodic
	weeklyOn := autoSync
	if s.config.AutoSyncWeekly != nil {
		weeklyOn = *s.config.AutoSyncWeekly
	}
	monthlyOn := autoSync
	if s.config.AutoSyncMonthly != nil {
		monthlyOn = *s.config.AutoSyncMonthly
	}
	silentOn := s.config.SilentOnAllSkipped == nil || *s.config.SilentOnAllSkipped
	effectiveAuto := weeklyOn || monthlyOn
	config := &SchedulerConfigV2{
		Tasks:              make([]TaskConfigV2, len(s.config.Tasks)),
		AutoSyncPeriodic:   &effectiveAuto,
		AutoSyncWeekly:     &weeklyOn,
		AutoSyncMonthly:    &monthlyOn,
		SilentOnAllSkipped: &silentOn,
	}
	for i, task := range s.config.Tasks {
		config.Tasks[i] = TaskConfigV2{
			Name:        task.Name,
			Description: task.Description,
			Schedules:   make([]ScheduleConfig, len(task.Schedules)),
		}
		copy(config.Tasks[i].Schedules, task.Schedules)
	}
	return config
}

// IsAutoSyncPeriodic returns whether daily runs check and catch up weekly/monthly tasks.
func (s *SchedulerV2) IsAutoSyncPeriodic() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.isAutoSyncWeeklyLocked() || s.isAutoSyncMonthlyLocked()
}

func (s *SchedulerV2) isAutoSyncWeeklyLocked() bool {
	if s.config == nil {
		return true
	}
	if s.config.AutoSyncWeekly != nil {
		return *s.config.AutoSyncWeekly
	}
	return s.config.AutoSyncPeriodic == nil || *s.config.AutoSyncPeriodic
}

func (s *SchedulerV2) isAutoSyncMonthlyLocked() bool {
	if s.config == nil {
		return true
	}
	if s.config.AutoSyncMonthly != nil {
		return *s.config.AutoSyncMonthly
	}
	return s.config.AutoSyncPeriodic == nil || *s.config.AutoSyncPeriodic
}

// IsAutoSyncWeekly returns whether daily cruise checks and catches up weekly tasks.
func (s *SchedulerV2) IsAutoSyncWeekly() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.isAutoSyncWeeklyLocked()
}

// IsAutoSyncMonthly returns whether daily cruise checks and catches up monthly gallery publish.
func (s *SchedulerV2) IsAutoSyncMonthly() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.isAutoSyncMonthlyLocked()
}

// IsSilentOnAllSkipped returns whether all-skipped scheduled runs suppress push notifications.
func (s *SchedulerV2) IsSilentOnAllSkipped() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.config == nil || s.config.SilentOnAllSkipped == nil {
		return true
	}
	return *s.config.SilentOnAllSkipped
}

// SetAutoSyncPeriodic persists whether daily runs auto-check weekly/monthly tasks.
func (s *SchedulerV2) SetAutoSyncPeriodic(enabled bool) error {
	w, m := enabled, enabled
	return s.SetCruiseOptions(&w, &m, nil)
}

// SetCruiseOptions updates granular weekly/monthly auto-sync and silent-skip switches.
func (s *SchedulerV2) SetCruiseOptions(weekly, monthly, silentOnAllSkipped *bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.config == nil {
		s.config = s.defaultConfig()
	}
	if weekly != nil {
		v := *weekly
		s.config.AutoSyncWeekly = &v
	}
	if monthly != nil {
		v := *monthly
		s.config.AutoSyncMonthly = &v
	}
	if silentOnAllSkipped != nil {
		v := *silentOnAllSkipped
		s.config.SilentOnAllSkipped = &v
	}
	eff := s.isAutoSyncWeeklyLocked() || s.isAutoSyncMonthlyLocked()
	s.config.AutoSyncPeriodic = &eff
	return s.saveConfigLocked()
}

// UpdateConfig 更新配置
func (s *SchedulerV2) UpdateConfig(config *SchedulerConfigV2) error {
	s.mu.Lock()
	s.config = config
	s.mu.Unlock()

	return s.SaveConfig()
}

// AddSchedule 添加调度
func (s *SchedulerV2) AddSchedule(taskName string, schedule ScheduleConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// 生成ID
	if schedule.ID == "" {
		schedule.ID = fmt.Sprintf("%s-%d", taskName, time.Now().UnixNano())
	}

	// 找到对应的任务
	for i := range s.config.Tasks {
		if s.config.Tasks[i].Name == taskName {
			s.config.Tasks[i].Schedules = append(s.config.Tasks[i].Schedules, schedule)
			return s.saveConfigLocked()
		}
	}

	return fmt.Errorf("任务不存在: %s", taskName)
}

// UpdateSchedule 更新调度
func (s *SchedulerV2) UpdateSchedule(taskName string, scheduleID string, newSchedule ScheduleConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.config.Tasks {
		if s.config.Tasks[i].Name == taskName {
			for j := range s.config.Tasks[i].Schedules {
				if s.config.Tasks[i].Schedules[j].ID == scheduleID {
					newSchedule.ID = scheduleID // 保持ID不变
					s.config.Tasks[i].Schedules[j] = newSchedule
					return s.saveConfigLocked()
				}
			}
		}
	}

	return fmt.Errorf("调度不存在: %s/%s", taskName, scheduleID)
}

// DeleteSchedule 删除调度
func (s *SchedulerV2) DeleteSchedule(taskName string, scheduleID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.config.Tasks {
		if s.config.Tasks[i].Name == taskName {
			for j := range s.config.Tasks[i].Schedules {
				if s.config.Tasks[i].Schedules[j].ID == scheduleID {
					// 删除该调度
					s.config.Tasks[i].Schedules = append(
						s.config.Tasks[i].Schedules[:j],
						s.config.Tasks[i].Schedules[j+1:]...,
					)
					return s.saveConfigLocked()
				}
			}
		}
	}

	return fmt.Errorf("调度不存在: %s/%s", taskName, scheduleID)
}

// ToggleSchedule 切换调度启用状态
func (s *SchedulerV2) ToggleSchedule(taskName string, scheduleID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.config.Tasks {
		if s.config.Tasks[i].Name == taskName {
			for j := range s.config.Tasks[i].Schedules {
				if s.config.Tasks[i].Schedules[j].ID == scheduleID {
					s.config.Tasks[i].Schedules[j].Enabled = !s.config.Tasks[i].Schedules[j].Enabled
					return s.saveConfigLocked()
				}
			}
		}
	}

	return fmt.Errorf("调度不存在: %s/%s", taskName, scheduleID)
}

// GetStatus 获取调度器状态
func (s *SchedulerV2) GetStatus() map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.config == nil {
		return map[string]any{
			"running": s.running,
			"tasks":   []map[string]any{},
		}
	}

	tasks := make([]map[string]any, 0, len(s.config.Tasks))
	for _, task := range s.config.Tasks {
		schedules := make([]map[string]any, 0, len(task.Schedules))
		for _, sch := range task.Schedules {
			lastRun, exists := s.lastRun[sch.ID]
			schInfo := map[string]any{
				"id":       sch.ID,
				"time":     sch.Time,
				"weekday":  sch.Weekday,
				"day":      sch.Day,
				"accounts": sch.Accounts,
				"enabled":  sch.Enabled,
			}
			if exists {
				schInfo["last_run"] = lastRun.Format("2006-01-02 15:04:05")
			} else {
				schInfo["last_run"] = "从未运行"
			}
			schedules = append(schedules, schInfo)
		}

		tasks = append(tasks, map[string]any{
			"name":        task.Name,
			"description": task.Description,
			"schedules":   schedules,
		})
	}

	return map[string]any{
		"running": s.running,
		"tasks":   tasks,
	}
}
