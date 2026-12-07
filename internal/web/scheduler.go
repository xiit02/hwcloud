package web

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// SchedulerConfig 调度器配置
type SchedulerConfig struct {
	Tasks []ScheduledTask `json:"tasks"`
}

// ScheduledTask 单个定时任务配置
type ScheduledTask struct {
	Name        string `json:"name"`        // 任务名称（唯一标识）
	Description string `json:"description"` // 任务描述
	Cron        string `json:"cron"`        // cron表达式（简化版：分 时 日 月 周）
	Enabled     bool   `json:"enabled"`     // 是否启用
	Action      string `json:"action"`      // 执行的操作：daily, weekly, monthly
}

// Scheduler 内置调度器
type Scheduler struct {
	mu         sync.RWMutex
	config     *SchedulerConfig
	configPath string
	server     *Server
	ticker     *time.Ticker
	stopCh     chan struct{}
	lastRun    map[string]time.Time // 记录每个任务最后执行时间
	running    bool
}

// NewScheduler 创建调度器
func NewScheduler(server *Server, configPath string) *Scheduler {
	return &Scheduler{
		server:     server,
		configPath: configPath,
		lastRun:    make(map[string]time.Time),
		stopCh:     make(chan struct{}),
	}
}

// LoadConfig 加载配置
func (s *Scheduler) LoadConfig() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// 如果配置文件不存在，使用默认配置
	if _, err := os.Stat(s.configPath); os.IsNotExist(err) {
		s.config = s.defaultConfig()
		return s.saveConfigLocked()
	}

	data, err := os.ReadFile(s.configPath)
	if err != nil {
		return fmt.Errorf("读取配置文件失败: %w", err)
	}

	var config SchedulerConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return fmt.Errorf("解析配置文件失败: %w", err)
	}

	s.config = &config
	return nil
}

// SaveConfig 保存配置
func (s *Scheduler) SaveConfig() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveConfigLocked()
}

func (s *Scheduler) saveConfigLocked() error {
	data, err := json.MarshalIndent(s.config, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化配置失败: %w", err)
	}

	// 确保目录存在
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
func (s *Scheduler) defaultConfig() *SchedulerConfig {
	return &SchedulerConfig{
		Tasks: []ScheduledTask{
			{
				Name:        "daily",
				Description: "每日任务（签到、浏览案例等）",
				Cron:        "0 9 * * *", // 每天09:00
				Enabled:     false,       // 默认禁用，让用户手动启用
				Action:      "daily",
			},
			{
				Name:        "weekly",
				Description: "每周任务（云实验、提Issue等）",
				Cron:        "0 10 * * 1", // 每周一10:00
				Enabled:     false,
				Action:      "weekly",
			},
			{
				Name:        "monthly",
				Description: "每月任务（作品展览馆发布）",
				Cron:        "0 11 1 * *", // 每月1号11:00
				Enabled:     false,
				Action:      "monthly",
			},
		},
	}
}

// Start 启动调度器
func (s *Scheduler) Start() error {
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

	log.Printf("[scheduler] 调度器已启动，共 %d 个任务", len(s.config.Tasks))
	return nil
}

// Stop 停止调度器
func (s *Scheduler) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.running {
		return
	}

	close(s.stopCh)
	s.ticker.Stop()
	s.running = false
	log.Println("[scheduler] 调度器已停止")
}

// run 调度器主循环
func (s *Scheduler) run() {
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

// checkAndRun 检查并运行到期的任务
func (s *Scheduler) checkAndRun() {
	s.mu.RLock()
	tasks := make([]ScheduledTask, len(s.config.Tasks))
	copy(tasks, s.config.Tasks)
	s.mu.RUnlock()

	now := time.Now()
	for _, task := range tasks {
		if !task.Enabled {
			continue
		}

		if s.shouldRun(task, now) {
			go s.executeTask(task, now)
		}
	}
}

// shouldRun 判断任务是否应该运行
func (s *Scheduler) shouldRun(task ScheduledTask, now time.Time) bool {
	s.mu.RLock()
	lastRun, exists := s.lastRun[task.Name]
	s.mu.RUnlock()

	// 如果从未运行过，或者上次运行时间不在同一分钟，则检查cron
	if !exists || now.Sub(lastRun) >= 1*time.Minute {
		return s.cronMatches(task.Cron, now)
	}

	return false
}

// cronMatches 简化的cron匹配（格式：分 时 日 月 周）
// 例如：0 9 * * * 表示每天09:00
//      0 10 * * 1 表示每周一10:00
//      0 11 1 * * 表示每月1号11:00
func (s *Scheduler) cronMatches(cronExpr string, t time.Time) bool {
	var minute, hour, day, month, weekday int
	_, err := fmt.Sscanf(cronExpr, "%d %d %d %d %d", &minute, &hour, &day, &month, &weekday)
	if err != nil {
		// 尝试使用 * 作为通配符
		var minStr, hourStr, dayStr, monthStr, weekdayStr string
		_, err := fmt.Sscanf(cronExpr, "%s %s %s %s %s", &minStr, &hourStr, &dayStr, &monthStr, &weekdayStr)
		if err != nil {
			log.Printf("[scheduler] 无效的cron表达式: %s", cronExpr)
			return false
		}

		// 解析各个字段
		if minStr != "*" {
			fmt.Sscanf(minStr, "%d", &minute)
			if t.Minute() != minute {
				return false
			}
		}

		if hourStr != "*" {
			fmt.Sscanf(hourStr, "%d", &hour)
			if t.Hour() != hour {
				return false
			}
		} else {
			return false // 小时必须指定
		}

		if dayStr != "*" {
			fmt.Sscanf(dayStr, "%d", &day)
			if t.Day() != day {
				return false
			}
		}

		if monthStr != "*" {
			fmt.Sscanf(monthStr, "%d", &month)
			if int(t.Month()) != month {
				return false
			}
		}

		if weekdayStr != "*" {
			fmt.Sscanf(weekdayStr, "%d", &weekday)
			// 0=Sunday, 1=Monday, ...
			if int(t.Weekday()) != weekday {
				return false
			}
		}

		return true
	}

	// 全是数字的情况
	if t.Minute() != minute {
		return false
	}
	if t.Hour() != hour {
		return false
	}
	if day != 0 && t.Day() != day {
		return false
	}
	if month != 0 && int(t.Month()) != month {
		return false
	}
	if weekday != 0 && int(t.Weekday()) != weekday {
		return false
	}

	return true
}

// executeTask 执行任务
func (s *Scheduler) executeTask(task ScheduledTask, now time.Time) {
	log.Printf("[scheduler] 开始执行任务: %s (%s)", task.Name, task.Description)

	// 记录执行时间
	s.mu.Lock()
	s.lastRun[task.Name] = now
	s.mu.Unlock()

	// 根据action执行对应的任务
	var err error
	switch task.Action {
	case "daily":
		err = s.server.runDailyBatch()
	case "weekly":
		err = s.server.runWeeklyBatch()
	case "monthly":
		err = s.server.runMonthlyBatch()
	default:
		log.Printf("[scheduler] 未知的任务类型: %s", task.Action)
		return
	}

	if err != nil {
		log.Printf("[scheduler] 任务执行失败: %s, 错误: %v", task.Name, err)
	} else {
		log.Printf("[scheduler] 任务执行完成: %s", task.Name)
	}
}

// runDailyBatch 执行每日任务批处理
func (s *Server) runDailyBatch() error {
	log.Println("[scheduler] 触发每日任务批处理")
	_, err := s.startBatchJob("daily")
	return err
}

// runWeeklyBatch 执行每周任务批处理
func (s *Server) runWeeklyBatch() error {
	log.Println("[scheduler] 触发每周任务批处理")
	_, err := s.startBatchJob("weekly")
	return err
}

// runMonthlyBatch 执行每月任务批处理
func (s *Server) runMonthlyBatch() error {
	log.Println("[scheduler] 触发每月任务批处理")
	_, err := s.startBatchJob("gallery-publish")
	return err
}

// GetConfig 获取配置（线程安全）
func (s *Scheduler) GetConfig() *SchedulerConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()

	// 返回副本
	config := &SchedulerConfig{
		Tasks: make([]ScheduledTask, len(s.config.Tasks)),
	}
	copy(config.Tasks, s.config.Tasks)
	return config
}

// UpdateConfig 更新配置
func (s *Scheduler) UpdateConfig(config *SchedulerConfig) error {
	s.mu.Lock()
	s.config = config
	s.mu.Unlock()

	return s.SaveConfig()
}

// ToggleTask 切换任务启用状态
func (s *Scheduler) ToggleTask(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.config.Tasks {
		if s.config.Tasks[i].Name == name {
			s.config.Tasks[i].Enabled = !s.config.Tasks[i].Enabled
			return s.saveConfigLocked()
		}
	}

	return fmt.Errorf("任务不存在: %s", name)
}

// GetStatus 获取调度器状态
func (s *Scheduler) GetStatus() map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()

	tasks := make([]map[string]any, 0, len(s.config.Tasks))
	for _, task := range s.config.Tasks {
		lastRun, exists := s.lastRun[task.Name]
		taskInfo := map[string]any{
			"name":        task.Name,
			"description": task.Description,
			"cron":        task.Cron,
			"enabled":     task.Enabled,
			"action":      task.Action,
		}
		if exists {
			taskInfo["last_run"] = lastRun.Format("2006-01-02 15:04:05")
		} else {
			taskInfo["last_run"] = "从未运行"
		}
		tasks = append(tasks, taskInfo)
	}

	return map[string]any{
		"running": s.running,
		"tasks":   tasks,
	}
}
