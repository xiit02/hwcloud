package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"cloudgrow/internal/config"
	"cloudgrow/internal/history"
	"cloudgrow/internal/huawei"
	"cloudgrow/internal/task"
	"cloudgrow/internal/tray"
)

// SSOState captures the latest authentication/keepalive telemetry for one account.
type SSOState struct {
	SSOAlive  bool   `json:"sso_alive"`
	AuthCode  int    `json:"auth_code"`
	GrowAlive bool   `json:"grow_alive"`
	Message   string `json:"message"`
	UpdatedAt string `json:"updated_at"`
}

// StepStatus describes one step of the daily task pipeline for dashboard rendering.
type StepStatus struct {
	Key        string `json:"key"`
	Name       string `json:"name"`
	Tag        string `json:"tag"`
	Reward     string `json:"reward"`
	Mode       string `json:"mode"`
	Enabled    bool   `json:"enabled"`
	Disabled   bool   `json:"disabled"`
	Done       bool   `json:"done"`
	Status     string `json:"status"` // done | pending | failed | conditional
	Message    string `json:"message"`
	Duration   string `json:"duration,omitempty"`
	recordedAt time.Time
}

type growSnapshot struct {
	At    time.Time
	State growTaskState
}

const defaultKeepAliveInterval = 15 * time.Minute

// SetTrayMode toggles whether tray telemetry reports true.
func (s *Server) SetTrayMode(on bool) {
	s.teleMu.Lock()
	s.trayMode = on
	s.teleMu.Unlock()
}

// Shutdown signals Start() to gracefully stop HTTP server and scheduler.
func (s *Server) Shutdown() {
	s.quitOnce.Do(func() {
		if s.quitCh != nil {
			close(s.quitCh)
		}
	})
}

func (s *Server) recordKeepAliveTelemetry(id string, res *task.KeepAliveResult, err error) {
	now := time.Now()
	s.teleMu.Lock()
	if s.ssoStates == nil {
		s.ssoStates = map[string]SSOState{}
	}
	if err != nil || res == nil {
		msg := "保活失败"
		if err != nil {
			msg = err.Error()
		}
		s.ssoStates[id] = SSOState{
			SSOAlive:  false,
			AuthCode:  0,
			GrowAlive: false,
			Message:   msg,
			UpdatedAt: now.Format("15:04:05"),
		}
	} else {
		code := 0
		if res.SSOAlive {
			code = 201
		}
		s.ssoStates[id] = SSOState{
			SSOAlive:  res.SSOAlive,
			AuthCode:  code,
			GrowAlive: res.After == "alive",
			Message:   res.Message,
			UpdatedAt: now.Format("15:04:05"),
		}
	}
	s.teleMu.Unlock()
}

// markAccountLiveCache 立即同步探测缓存、SSO 状态与（异步）积分缓存，
// 确保登录或重登成功后前端立刻显示「在线」而不会被登录前的旧离线快照覆盖。
func (s *Server) markAccountLiveCache(id, username, msg string, remainDays float64) {
	now := time.Now()
	beans := -1
	if e, ok := cachedPointsEntry(id); ok {
		beans = e.Points
	}
	s.probeMu.Lock()
	if s.probeCache == nil {
		s.probeCache = map[string]probeSnapshot{}
	}
	s.probeCache[id] = probeSnapshot{
		Alive:    true,
		Username: username,
		Remain:   remainDays,
		Beans:    beans,
		At:       now,
	}
	s.probeMu.Unlock()

	s.teleMu.Lock()
	if s.ssoStates == nil {
		s.ssoStates = map[string]SSOState{}
	}
	if msg == "" {
		msg = "登录成功 · 会话已就绪"
	}
	s.ssoStates[id] = SSOState{
		SSOAlive:  true,
		AuthCode:  201,
		GrowAlive: true,
		Message:   msg,
		UpdatedAt: now.Format("15:04:05"),
	}
	s.teleMu.Unlock()

	go func(accID string) {
		if n, ok := refreshAccountBeans(accID); ok {
			s.probeMu.Lock()
			if cur, exists := s.probeCache[accID]; exists && cur.Alive {
				cur.Beans = n
				s.probeCache[accID] = cur
			}
			s.probeMu.Unlock()
		}
	}(id)
}

func (s *Server) setKeepAliveCycle(last, next time.Time) {
	s.teleMu.Lock()
	s.lastKeepAliveAt = last
	s.nextKeepAliveAt = next
	s.teleMu.Unlock()
}

func (s *Server) cachedSystemMetrics() (int, bool) {
	s.sysMu.Lock()
	defer s.sysMu.Unlock()
	if !s.sysCacheAt.IsZero() && time.Since(s.sysCacheAt) < 30*time.Second {
		return s.cachedMemMB, s.cachedAutoStart
	}
	memMB := processMemoryMB()
	autoStart := tray.IsAutoStartEnabled()
	s.cachedMemMB = memMB
	s.cachedAutoStart = autoStart
	s.sysCacheAt = time.Now()
	return memMB, autoStart
}

func (s *Server) recordDailySteps(id string, steps []map[string]any) {
	if id == "" {
		return
	}
	s.teleMu.Lock()
	defer s.teleMu.Unlock()
	if s.stepCache == nil {
		s.stepCache = map[string]map[string]StepStatus{}
	}
	m := map[string]StepStatus{}
	for _, st := range steps {
		if boolOf(st["disabled"]) {
			continue
		}
		nm, _ := st["name"].(string)
		msg, _ := st["msg"].(string)
		okv, _ := st["ok"].(bool)
		key := dailyStepKeyByName(nm)
		if key != "" {
			status := "failed"
			if okv {
				status = "done"
			}
			m[key] = StepStatus{
				Key:        key,
				Name:       nm,
				Done:       okv,
				Status:     status,
				Message:    msg,
				recordedAt: time.Now(),
			}
		}
	}
	s.stepCache[id] = m
}

func dailyStepKeyByName(name string) string {
	switch name {
	case "签到", "每日签到":
		return "sign"
	case "码道签到":
		return "codearts_sign"
	case "DevSpace", "体验 AI DevSpace", "AI DevSpace 体验":
		return "devspace"
	case "发文章":
		return "blog"
	case "鸿蒙浏览案例":
		return "harmony_daily"
	case "鸿蒙Star", "鸿蒙代码仓 Star":
		return "harmony_star"
	case "AI云原生浏览案例", "AI 云原生浏览案例", "AI 云原生实践":
		return "aidev_case"
	default:
		return ""
	}
}

func (s *Server) refreshGrowSnapshotAsync(id string) {
	if id == "" {
		return
	}
	s.teleMu.Lock()
	if snap, ok := s.growCache[id]; ok && time.Since(snap.At) < 90*time.Second {
		s.teleMu.Unlock()
		return
	}
	if s.growLoading[id] {
		s.teleMu.Unlock()
		return
	}
	if s.growLoading == nil {
		s.growLoading = map[string]bool{}
	}
	s.growLoading[id] = true
	s.teleMu.Unlock()

	go func() {
		defer func() {
			s.teleMu.Lock()
			delete(s.growLoading, id)
			s.teleMu.Unlock()
		}()
		stateDir := filepath.Join(config.Root(), "accounts", id, "state")
		gs, err := huawei.NewGrowSessionForAccount(stateDir)
		if err != nil {
			return
		}
		tasks, err := gs.Tasks()
		if err != nil {
			return
		}
		m := make(map[string]huawei.GrowTask, len(tasks))
		for _, t := range tasks {
			if t.TaskTag != "" {
				m[t.TaskTag] = t
			}
		}
		// Opportunistically record latest points as well without spawning browsers.
		if pts, perr := gs.Points(); perr == nil && pts >= 0 {
			storePointsEntry(id, pts)
		}
		s.teleMu.Lock()
		if s.growCache == nil {
			s.growCache = map[string]growSnapshot{}
		}
		s.growCache[id] = growSnapshot{
			At:    time.Now(),
			State: growTaskState{OK: true, Tasks: m},
		}
		s.teleMu.Unlock()
	}()
}

func (s *Server) invalidateGrowSnapshot(id string) {
	s.teleMu.Lock()
	delete(s.growCache, id)
	s.teleMu.Unlock()
	if id != "" {
		s.refreshGrowSnapshotAsync(id)
	}
}

func (s *Server) buildPipelineForAccount(id string) []StepStatus {
	type def struct {
		Key, Name, Tag, Reward, Mode string
	}
	defs := []def{
		{Key: "sign", Name: "每日签到", Tag: huawei.TagDailyLogin, Reward: "签到积分", Mode: "API"},
		{Key: "devspace", Name: "AI DevSpace 体验", Tag: huawei.TagDevSpace, Reward: "+30", Mode: "Chrome"},
		{Key: "blog", Name: "博客清单扫描", Tag: "blog", Reward: "按需触发", Mode: "智能判断"},
		{Key: "harmony_daily", Name: "鸿蒙浏览案例", Tag: huawei.TagHMDailyCaseView, Reward: "+10", Mode: "Chrome"},
		{Key: "harmony_star", Name: "鸿蒙代码仓 Star", Tag: huawei.TagHMStarCaseRepo, Reward: "+30", Mode: "Chrome"},
		{Key: "aidev_case", Name: "AI 云原生实践", Tag: huawei.TagAIDevDailyCaseView, Reward: "+30", Mode: "Chrome"},
		{Key: "codearts_sign", Name: "码道签到", Tag: task.CodeArtsDailySign, Reward: "码道积分 · 按活动", Mode: "API"},
	}

	s.teleMu.RLock()
	snap, hasSnap := s.growCache[id]
	lastMap := s.stepCache[id]
	s.teleMu.RUnlock()

	if id != "" {
		s.refreshGrowSnapshotAsync(id)
	}

	acc, _ := s.store.Get(id)
	out := make([]StepStatus, 0, len(defs))
	for _, d := range defs {
		item := StepStatus{
			Key:     d.Key,
			Name:    d.Name,
			Tag:     d.Tag,
			Reward:  d.Reward,
			Mode:    d.Mode,
			Status:  "pending",
			Enabled: true,
		}
		disabled := (!acc.TaskEnabled(d.Tag) && d.Key != "blog") || (acc != nil && d.Key == "blog" && acc.TaskPolicy != nil)
		if disabled {
			item.Enabled, item.Disabled = false, true
			item.Status, item.Message = "disabled", "已关闭，自动跳过"
			out = append(out, item)
			continue
		}
		if d.Key != "codearts_sign" && hasSnap && snap.State.OK {
			if d.Key == "blog" {
				needBlog := false
				for tag, t := range snap.State.Tasks {
					if (strings.Contains(strings.ToLower(tag), "blog") || strings.Contains(t.Title, "发布文章")) && !t.Finished() {
						needBlog = true
					}
				}
				if !needBlog {
					item.Done = true
					item.Status = "done"
					item.Message = "当前周期无需发文，自动跳过"
				}
			} else if d.Key == "aidev_case" {
				if snap.State.growDone(huawei.TagAIDevDailyCaseView) || snap.State.growDone("ai_native_daily_case") {
					item.Done = true
					item.Status = "done"
					item.Message = "成长中心已确认完成"
				}
			} else if snap.State.growDone(d.Tag) {
				item.Done = true
				item.Status = "done"
				item.Message = "成长中心已确认完成"
			}
		}
		if lastMap != nil {
			if st, ok := lastMap[d.Key]; ok && (d.Key != "codearts_sign" || st.recordedAt.In(time.Local).Format("2006-01-02") == time.Now().Format("2006-01-02")) {
				if d.Key == "codearts_sign" || !hasSnap || !snap.State.OK {
					item.Done = st.Done
					item.Status = st.Status
				}
				if st.Message != "" {
					item.Message = st.Message
				}
			}
		}
		if item.Message == "" {
			if item.Done {
				item.Message = "已完成"
			} else {
				item.Message = "待执行"
			}
		}
		out = append(out, item)
	}
	return out
}

// handleOverview serves the unified non-blocking dashboard telemetry API.
func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	selectedID := strings.TrimSpace(r.URL.Query().Get("id"))
	list := s.store.List()

	livePoints := make(map[string]int, len(list))
	accountsOut := make([]map[string]any, 0, len(list))

	s.teleMu.RLock()
	ssoCopy := make(map[string]SSOState, len(s.ssoStates))
	for k, v := range s.ssoStates {
		ssoCopy[k] = v
	}
	lastKA := s.lastKeepAliveAt
	nextKA := s.nextKeepAliveAt
	trayOn := s.trayMode
	started := s.startedAt
	s.teleMu.RUnlock()

	for _, a := range list {
		alive := a.Alive
		uname := a.Username
		remain := a.RemainDays
		lastCheck := a.LastCheck
		if snap, ok := s.cachedProbe(a.ID); ok {
			alive = snap.Alive
			if snap.Username != "" {
				uname = snap.Username
			}
			remain = snap.Remain
			lastCheck = snap.At.Format("2006-01-02 15:04:05")
		}
		beans := -1
		if e, ok := cachedPointsEntry(a.ID); ok {
			beans = e.Points
			livePoints[a.ID] = e.Points
		} else {
			livePoints[a.ID] = -1
		}
		sso, hasSSO := ssoCopy[a.ID]
		if !hasSSO {
			sso = SSOState{
				SSOAlive:  alive,
				GrowAlive: alive,
				Message:   "等待首个主动触活周期",
			}
			if alive {
				sso.AuthCode = 201
			}
		}
		accountsOut = append(accountsOut, map[string]any{
			"id":                  a.ID,
			"phone":               a.Phone,
			"login_account":       resolveLoginTarget(a),
			"remark":              a.Remark,
			"trusted":             a.Trusted,
			"alive":               alive,
			"username":            uname,
			"remain_days":         remain,
			"last_check":          lastCheck,
			"last_error":          a.LastError,
			"last_sign":           a.LastSign,
			"password_saved":      a.Password != "",
			"auto_keep_alive":     a.AutoKeepAliveOn(),
			"gitcode_user":        a.GitCodeUser,
			"gitcode_pass_saved":  a.GitCodePass != "",
			"gitcode_bind_state":  a.GitCodeBindState,
			"gitcode_bind_msg":    a.GitCodeBindMsg,
			"gitcode_bind_at":     a.GitCodeBindAt,
			"gitcode_bind_detail": s.snapshotGitCodeDetail(a.ID),
			"beans":               beans,
			"sso":                 sso,
		})
	}
	s.refreshProbesAsync()

	if selectedID == "" && len(list) > 0 {
		selectedID = list[0].ID
	}
	totalPoints := -1
	if e, ok := cachedPointsEntry(selectedID); ok {
		totalPoints = e.Points
	}

	trendTarget := "all"
	if selectedID != "" {
		trendTarget = selectedID
	}
	trend, todayDelta := history.Trend7Days(trendTarget, livePoints)
	pipeline := s.buildPipelineForAccount(selectedID)

	pushCfg := currentPushConfig()
	pushKind := "none"
	barkOn := pushCfg != nil && pushCfg.barkOn()
	ppOn := pushCfg != nil && pushCfg.pushPlusOn()
	pushTok := ""
	pushEnabled := pushCfg != nil && pushCfg.anyChannelOn()
	pushEv := pushPlusEvents{}
	var activeChannels []string
	if pushCfg != nil {
		pushEv = pushCfg.Events
		activeChannels = pushCfg.activeChannelNames()
		if barkOn {
			pushTok = strings.TrimSpace(pushCfg.BarkKey)
			if pushTok == "" && isBarkURL(pushCfg.Token) {
				_, pushTok, _ = parseBarkInput(pushCfg.Token, pushCfg.BarkServer)
			}
		} else {
			pushTok = pushCfg.effectivePushPlusToken()
		}
	}
	if activeChannels == nil {
		activeChannels = []string{}
	}
	hasPush := pushCfg != nil && pushCfg.anyChannelConfigured()
	switch {
	case len(activeChannels) > 1:
		if barkOn && ppOn && len(activeChannels) == 2 {
			pushKind = "both"
		} else {
			pushKind = "multi"
		}
	case pushCfg != nil && pushCfg.feishuOn():
		pushKind = "feishu"
	case pushCfg != nil && pushCfg.emailOn():
		pushKind = "email"
	case pushCfg != nil && pushCfg.dingTalkOn():
		pushKind = "dingtalk"
	case pushCfg != nil && pushCfg.weComOn():
		pushKind = "wecom"
	case pushCfg != nil && pushCfg.telegramOn():
		pushKind = "telegram"
	case pushCfg != nil && pushCfg.serverChanOn():
		pushKind = "serverchan"
	case pushCfg != nil && pushCfg.webhookOn():
		pushKind = "webhook"
	case barkOn || (pushCfg != nil && pushCfg.effectiveBarkURL() != ""):
		pushKind = "bark"
	case ppOn || (pushCfg != nil && pushCfg.effectivePushPlusToken() != ""):
		pushKind = "pushplus"
	}

	memMB, autoStart := s.cachedSystemMetrics()

	nextKASec := 0
	if !nextKA.IsZero() {
		rem := int(time.Until(nextKA).Seconds())
		if rem > 0 {
			nextKASec = rem
		}
	}
	lastKAStr := ""
	if !lastKA.IsZero() {
		lastKAStr = lastKA.Format("15:04:05")
	}

	schedSt := s.schedulerV2.GetStatus()
	schedCfg := s.schedulerV2.GetConfig()
	enabledSched := 0
	if schedCfg != nil {
		for _, t := range schedCfg.Tasks {
			for _, sc := range t.Schedules {
				if sc.Enabled {
					enabledSched++
				}
			}
		}
	}

	s.jobMu.Lock()
	activeJobs := make([]*jobState, 0, len(s.jobs))
	for _, j := range s.jobs {
		cp := *j
		activeJobs = append(activeJobs, &cp)
	}
	s.jobMu.Unlock()

	codeArtsPoints := map[string]any{"balance": nil}
	if selectedID != "" {
		stateDir := filepath.Join(config.Root(), "accounts", selectedID, "state")
		if balance, at, ok := task.CachedCodeArtsBalance(stateDir); ok {
			codeArtsPoints["balance"] = balance
			codeArtsPoints["updated_at"] = at.Local().Format("2006-01-02 15:04")
		}
	}

	kaDur := s.keepAliveInterval()
	kaMin := int(kaDur / time.Minute)
	if kaMin <= 0 {
		kaMin = int(defaultKeepAliveInterval / time.Minute)
	}

	periodic := map[string]any{"ready": false}
	s.teleMu.RLock()
	snap, ready := s.growCache[selectedID]
	for _, cycle := range []string{"daily", "weekly", "monthly"} {
		tags := s.selectedTags(selectedID, cycle)
		hit := 0
		for _, tag := range tags {
			if ready && snap.State.OK && snap.State.growDone(tag) {
				hit++
			}
		}
		total := len(tags)
		if cycle == "daily" {
			for _, step := range pipeline {
				if step.Key == "codearts_sign" && step.Enabled && !step.Disabled {
					total++
					if step.Done {
						hit++
					}
				}
			}
		}
		periodic[cycle+"_total"] = total
		periodic[cycle+"_done"] = hit
	}
	periodic["ready"] = ready && snap.State.OK
	s.teleMu.RUnlock()

	writeJSON(w, map[string]any{
		"app": map[string]any{
			"name":                   "CloudGrow",
			"version":                "3.2.6",
			"platform":               runtime.GOOS + "/" + runtime.GOARCH,
			"home":                   config.Root(),
			"tray_mode":              trayOn,
			"autostart":              autoStart,
			"memory_mb":              memMB,
			"uptime_sec":             int(time.Since(started).Seconds()),
			"keepalive_interval_min": kaMin,
			"keepalive_interval_sec": int(kaDur.Seconds()),
			"last_keepalive_at":      lastKAStr,
			"next_keepalive_sec":     nextKASec,
		},
		"push": map[string]any{
			"enabled":         pushEnabled,
			"configured":      hasPush,
			"kind":            pushKind,
			"active_channels": activeChannels,
			"active_count":    len(activeChannels),
			"token_masked":    maskToken(pushTok),
			"events":          pushEv,
		},
		"selected_account": selectedID,
		"total_points":     totalPoints,
		"codearts_points":  codeArtsPoints,
		"today_delta":      todayDelta,
		"trend_7d":         trend,
		"accounts":         accountsOut,
		"pipeline":         pipeline,
		"periodic":         periodic,
		"scheduler": map[string]any{
			"running":           schedSt["running"],
			"enabled_schedules": enabledSched,
			"recent_runs":       schedSt["recent_runs"],
		},
		"jobs": activeJobs,
		"logs": recentStructuredLogs(40),
	})
}

// TriggerKeepAliveNow performs an immediate active SSO + Grow Center keepalive pass
// for a single account (if id != "") or all auto-keepalive accounts.
func (s *Server) TriggerKeepAliveNow(targetID string) map[string]any {
	if !s.loginMu.TryLock() {
		return map[string]any{"ok": false, "busy": true, "message": "已有登录或保活任务正在执行，请稍后再试"}
	}
	defer s.loginMu.Unlock()

	list := s.store.List()
	if len(list) == 0 {
		return map[string]any{"ok": false, "message": "暂无账号"}
	}

	results := make([]map[string]any, 0, len(list))
	allOK := true
	for _, a := range list {
		if targetID != "" && targetID != batchAllID && a.ID != targetID {
			continue
		}
		var res *task.KeepAliveResult
		var err error
		ran := s.withAccountTry(a.ID, func() any {
			res, err = task.KeepAliveActive(true, true, 0)
			return nil
		})
		if !ran {
			allOK = false
			results = append(results, map[string]any{"id": a.ID, "ok": false, "message": "账号上下文正被占用"})
			continue
		}
		s.recordKeepAliveTelemetry(a.ID, res, err)
		if err != nil || res == nil || res.After != "alive" {
			msg := "会话已过期，需人工登录"
			if err != nil {
				msg = err.Error()
			} else if res != nil && res.Message != "" {
				msg = res.Message
			}
			if a.Password != "" && a.AutoKeepAliveOn() {
				svcLog("[保活] %s 会话已离线（%s），尝试使用已存账密自动重登…", a.ID, msg)
				if ok, autoMsg := s.recoverExpiredAccount(a.ID, "手动保活发现会话失效", false); ok {
					svcLog("[保活] %s 已通过账密自动重登恢复", a.ID)
					results = append(results, map[string]any{
						"id":        a.ID,
						"ok":        true,
						"sso_alive": true,
						"username":  a.Username,
						"message":   "会话已过期，已通过账密自动重登恢复",
					})
					continue
				} else {
					msg = "已尝试账密重登仍失败：" + autoMsg
				}
			}

			allOK = false
			s.store.MarkChecked(a.ID, false, a.Username, 0, msg)
			svcLog("[保活] 手动触发 · %s 保活未恢复：%s", a.ID, msg)
			if !s.isOfflineAlerted(a.ID) {
				s.setOfflineAlerted(a.ID, true)
				s.notify("login_expired",
					"⚠️ 华为云 · 会话已过期（需手动登录）",
					fmt.Sprintf("账号：%s%s原因：%s%s请打开控制台点「Chrome 重登」恢复。%s🕒 %s",
						a.ID, LF, msg, LF, LF, time.Now().Format("01-02 15:04")))
			}
			results = append(results, map[string]any{"id": a.ID, "ok": false, "message": msg})
			continue
		}
		s.setOfflineAlerted(a.ID, false)
		uname := res.Username
		if uname == "" {
			uname = a.Username
		}
		s.store.MarkChecked(a.ID, true, uname, 0, "")
		svcLog("[保活] 手动触发 · %s %s", a.ID, res.Message)
		results = append(results, map[string]any{
			"id":        a.ID,
			"ok":        true,
			"sso_alive": res.SSOAlive,
			"username":  uname,
			"message":   res.Message,
		})
	}
	now := time.Now()
	s.setKeepAliveCycle(now, now.Add(s.keepAliveInterval()))
	msg := "全部账号保活触活完成"
	if !allOK {
		msg = "部分或全部账号需手动登录"
	} else if len(results) == 1 {
		msg, _ = results[0]["message"].(string)
	}
	return map[string]any{"ok": allOK, "message": msg, "results": results}
}

func (s *Server) TriggerKeepAliveFromTray() string {
	out := s.TriggerKeepAliveNow("")
	m, _ := out["message"].(string)
	return m
}

func (s *Server) TriggerDailyFromTray() string {
	job, err := s.startBatchJob("daily")
	if err != nil {
		return err.Error()
	}
	return fmt.Sprintf("已启动全部账号日常任务 (%s)", job.ID)
}

func (s *Server) handleKeepAliveTrigger(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req)
	out := s.TriggerKeepAliveNow(strings.TrimSpace(req.ID))
	writeJSON(w, out)
}

func (s *Server) handleTrayAutostart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048)).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := tray.SetAutoStart(req.Enabled); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "enabled": tray.IsAutoStartEnabled()})
		return
	}
	enabled := tray.IsAutoStartEnabled()
	s.sysMu.Lock()
	s.cachedAutoStart = enabled
	s.sysCacheAt = time.Now()
	s.sysMu.Unlock()
	svcLog("[tray] 开机自动启动 -> %v", req.Enabled)
	writeJSON(w, map[string]any{"ok": true, "enabled": enabled})
}

// handleRunStep runs one isolated daily pipeline step asynchronously cleanly inside a job.
func (s *Server) handleRunStep(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !sameOrigin(r) {
		writeJSONStatus(w, http.StatusForbidden, map[string]any{"error": "跨站请求被拒绝"})
		return
	}
	var req struct {
		ID   string `json:"id"`
		Step string `json:"step"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	id := strings.TrimSpace(req.ID)
	step := strings.TrimSpace(req.Step)
	if id == "" || step == "" {
		writeJSON(w, map[string]any{"error": "缺少 id 或 step"})
		return
	}
	if _, ok := s.store.Get(id); !ok {
		writeJSON(w, map[string]any{"error": "账号不存在"})
		return
	}

	stepName := "step-" + step
	if tag := taskTagForAction(stepName); tag != "" && !s.taskAllowed(id, tag) {
		writeJSON(w, map[string]any{"error": "该任务已关闭，请先在任务选择中开启"})
		return
	}
	switch step {
	case "sign", "devspace", "harmony_daily", "harmony_star", "aidev_case", "codearts_sign":
	default:
		writeJSON(w, map[string]any{"error": "不支持的单步任务: " + step})
		return
	}

	s.jobMu.Lock()
	for _, j := range s.jobs {
		if j.Account == id && j.Name == stepName && j.Running {
			cp := *j
			s.jobMu.Unlock()
			writeJSON(w, map[string]any{"async": true, "job": &cp, "msg": "该单步任务已在执行中"})
			return
		}
	}
	jobID := fmt.Sprintf("%s-%d", stepName, time.Now().UnixNano())
	j := &jobState{
		ID:      jobID,
		Account: id,
		Name:    stepName,
		Label:   "单步 · " + step,
		Running: true,
		Step:    "准备中",
		Started: time.Now(),
		doneCh:  make(chan struct{}),
	}
	s.jobs[jobID] = j
	cp := *j
	s.jobMu.Unlock()

	go func() {
		svcLog("[单步] %s 启动单步「%s」", id, step)
		if ok, msg := s.ensureAlive(id, "执行单步「"+step+"」"); !ok {
			s.finishJob(jobID, map[string]any{"ok": false, "msg": "账号离线: " + msg}, "账号离线："+msg)
			return
		}
		s.setJobStep(jobID, "执行中")
		res := s.withAccount(id, func() any {
			stateDir := filepath.Join(config.Root(), "accounts", id, "state")
			switch step {
			case "sign":
				out, err := s.growSign()
				if err != nil {
					return map[string]any{"ok": false, "msg": err.Error()}
				}
				return map[string]any{"ok": true, "msg": out["msg"], "detail": out}
			case "codearts_sign":
				sess, err := huawei.NewForAccount(stateDir)
				if err != nil {
					return map[string]any{"ok": false, "msg": err.Error()}
				}
				out, err := task.RunCodeArtsSign(sess)
				if err != nil {
					return map[string]any{"ok": false, "msg": err.Error()}
				}
				return map[string]any{"ok": boolOf(out["ok"]), "done": out["done"], "already": out["already"], "msg": out["msg"], "detail": out}
			case "devspace":
				out, err := task.RunDevSpaceBrowser(nil, false)
				if err != nil {
					return map[string]any{"ok": false, "msg": err.Error()}
				}
				return map[string]any{"ok": true, "msg": "AI DevSpace 已体验", "detail": out}
			case "harmony_daily":
				sess, err := huawei.NewForAccount(stateDir)
				if err != nil {
					return map[string]any{"ok": false, "msg": err.Error()}
				}
				out, err := task.RunHarmonyDwellBrowser(sess, false, 60)
				if err != nil {
					return map[string]any{"ok": false, "msg": err.Error()}
				}
				done, _ := out["done"].(bool)
				already, _ := out["already"].(bool)
				return map[string]any{"ok": done || already, "msg": out["msg"], "detail": out}
			case "harmony_star":
				sess, err := huawei.NewForAccount(stateDir)
				if err != nil {
					return map[string]any{"ok": false, "msg": err.Error()}
				}
				out, err := s.runHarmonyStarBrowserWithRelogin(sess, stateDir)
				if err != nil {
					return map[string]any{"ok": false, "msg": err.Error()}
				}
				comp, _ := out["completed"].(bool)
				already, _ := out["already"].(bool)
				pending := boolOf(out["pending_sync"]) || boolOf(out["pending_check"])
				msg := strOf(out["msg"])
				if pending && msg == "" {
					msg = "已点击 Star，等待华为云同步（5~15 分钟）"
				}
				return map[string]any{"ok": comp || already || pending, "pending_sync": pending, "msg": msg, "detail": out}
			case "aidev_case":
				sess, err := huawei.NewForAccount(stateDir)
				if err != nil {
					return map[string]any{"ok": false, "msg": err.Error()}
				}
				out, err := task.RunAidevCaseView(sess, false, 60)
				if err != nil {
					return map[string]any{"ok": false, "msg": err.Error()}
				}
				done, _ := out["done"].(bool)
				already, _ := out["already"].(bool)
				return map[string]any{"ok": done || already || boolOf(out["pending_sync"]), "pending_sync": boolOf(out["pending_sync"]), "msg": out["msg"], "detail": out}
			}
			return map[string]any{"ok": false, "msg": "未知步骤"}
		}).(map[string]any)

		errMsg := ""
		if okv, _ := res["ok"].(bool); !okv {
			if m, _ := res["msg"].(string); m != "" {
				errMsg = m
			} else {
				errMsg = "执行未完成"
			}
		}
		if step == "codearts_sign" {
			status := "done"
			if !boolOf(res["ok"]) {
				status = "failed"
			}
			s.teleMu.Lock()
			last := s.stepCache[id]
			updated := make(map[string]StepStatus, len(last)+1)
			for key, value := range last {
				updated[key] = value
			}
			updated[step] = StepStatus{Key: step, Name: "码道签到", Done: boolOf(res["ok"]), Status: status, Message: strOf(res["msg"]), recordedAt: time.Now()}
			s.stepCache[id] = updated
			s.teleMu.Unlock()
		}
		s.invalidateGrowSnapshot(id)
		s.finishJob(jobID, res, errMsg)
	}()

	writeJSON(w, map[string]any{
		"async": true,
		"job":   &cp,
		"msg":   "单步任务已在后台执行",
	})
}

func init() {
	// Keep unused os import lint-free if trimmed
	_ = os.ErrNotExist
}
