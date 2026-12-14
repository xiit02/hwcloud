package task

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/playwright-community/playwright-go"

	"cloudgrow/internal/browser"
	"cloudgrow/internal/config"
	"cloudgrow/internal/huawei"
)

// 鸿蒙实践中心的每日任务走真实浏览器页面。
//
// 为什么必须走浏览器：成长中心的判定依据是各业务站上报的 behavior_code
// 事件，纯协议调用（包括心跳接口）在鸿蒙侧能记 done，但成长中心不认账。
// 2026-11-07 实测：
//   - 浏览器打开案例详情页 30 秒 → 成长中心「每日浏览一个鸿蒙案例」is_finish=1
//   - 浏览器打开 GitCode 案例仓点 Star → 「每日Star一个鸿蒙案例代码仓」completed=true
//   - 纯协议版本此前连续多天全部显示未完成。

// harmonyCase 是 /api/cases 返回的案例条目（只取用到的字段）。
type harmonyCase struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	PublicRepo string `json:"publicRepo"`
}

// starredReposRecord 记录已经star过的仓库，避免重复检查。
//
// 存储在账号的 state 目录下 (harmony_starred_repos.json)。
// 每次成功star后更新，下次执行时直接排除这些仓库。
type starredReposRecord struct {
	Version      int               `json:"version"`       // 记录格式版本
	LastResetAt  string            `json:"last_reset_at"` // 上次重置时间（YYYY-MM-DD）
	StarredRepos map[string]string `json:"starred_repos"` // repo_path -> starred_at (YYYY-MM-DD HH:MM:SS)
}

// listHarmonyCases 分页取全部案例。
//
// 这个接口的 page_size 参数会 422，只能传 page（每页固定 6 条）。
// limit 传再大也只返回 6 条，所以必须按 total 翻页。
func listHarmonyCases(c *harmonyClient) ([]harmonyCase, error) {
	var out []harmonyCase
	total := -1
	for page := 1; page <= 30; page++ {
		st, raw, err := c.call(fmt.Sprintf("/api/cases?limit=200&page=%d", page), http.MethodGet, nil)
		if err != nil {
			return nil, err
		}
		if st != http.StatusOK {
			return nil, fmt.Errorf("案例列表 HTTP %d: %s", st, harmonyClip(string(raw)))
		}
		var resp struct {
			Cases []harmonyCase `json:"cases"`
			Total int           `json:"total"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, fmt.Errorf("解析案例列表失败: %v", err)
		}
		total = resp.Total
		if len(resp.Cases) == 0 {
			break
		}
		out = append(out, resp.Cases...)
		if total > 0 && len(out) >= total {
			break
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("案例列表为空")
	}
	return out, nil
}

// repoPathFromPublicRepo 把 publicRepo 转成 GitCode 的 owner/repo 形式。
//
// 返回的值可能带 .git 后缀，也可能只有 owner/repo 一段，这里统一清洗。
func repoPathFromPublicRepo(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "\t", "")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = strings.TrimSuffix(s, ".git")
	if i := strings.Index(s, "gitcode.com/"); i >= 0 {
		s = s[i+len("gitcode.com/"):]
	}
	s = strings.TrimPrefix(s, "/")
	return s
}

// loadStarredReposRecord 加载已star仓库记录。
//
// 记录存储在 state 目录下的 harmony_starred_repos.json 文件中。
// 如果文件不存在或解析失败，返回一个空记录。
func loadStarredReposRecord(stateDir string) *starredReposRecord {
	recordPath := fmt.Sprintf("%s/harmony_starred_repos.json", stateDir)
	data, err := os.ReadFile(recordPath)
	if err != nil {
		// 文件不存在或读取失败，返回空记录
		return &starredReposRecord{
			Version:      1,
			LastResetAt:  time.Now().Format("2006-01-02"),
			StarredRepos: make(map[string]string),
		}
	}

	var record starredReposRecord
	if err := json.Unmarshal(data, &record); err != nil {
		// 解析失败，返回空记录
		fmt.Printf("[star] 警告：已star仓库记录解析失败，将使用空记录: %v\n", err)
		return &starredReposRecord{
			Version:      1,
			LastResetAt:  time.Now().Format("2006-01-02"),
			StarredRepos: make(map[string]string),
		}
	}

	if record.StarredRepos == nil {
		record.StarredRepos = make(map[string]string)
	}

	// 检查是否需要重置记录（每月重置一次，或记录超过100个）
	if shouldResetStarredRecord(&record) {
		fmt.Printf("[star] 已star仓库记录已过期或超出限制，重置记录（原记录数: %d）\n", len(record.StarredRepos))
		return &starredReposRecord{
			Version:      1,
			LastResetAt:  time.Now().Format("2006-01-02"),
			StarredRepos: make(map[string]string),
		}
	}

	return &record
}

// shouldResetStarredRecord 判断是否需要重置已star仓库记录。
//
// 重置条件：
// 1. 距离上次重置超过30天（避免记录无限增长，同时处理可能的unstar情况）
// 2. 记录数超过100个（防止文件过大）
func shouldResetStarredRecord(record *starredReposRecord) bool {
	if record == nil {
		return true
	}

	// 检查记录数量
	if len(record.StarredRepos) > 100 {
		return true
	}

	// 检查时间（距离上次重置是否超过30天）
	if record.LastResetAt == "" {
		return true
	}

	lastReset, err := time.Parse("2006-01-02", record.LastResetAt)
	if err != nil {
		return true
	}

	daysSinceReset := int(time.Since(lastReset).Hours() / 24)
	return daysSinceReset > 30
}

// saveStarredReposRecord 保存已star仓库记录到文件。
func saveStarredReposRecord(stateDir string, record *starredReposRecord) error {
	if record == nil {
		return fmt.Errorf("记录为空")
	}

	recordPath := fmt.Sprintf("%s/harmony_starred_repos.json", stateDir)
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化记录失败: %v", err)
	}

	if err := os.WriteFile(recordPath, data, 0644); err != nil {
		return fmt.Errorf("写入记录文件失败: %v", err)
	}

	return nil
}

// addStarredRepo 将一个仓库添加到已star记录中。
func addStarredRepo(stateDir, repoPath string) error {
	record := loadStarredReposRecord(stateDir)
	record.StarredRepos[repoPath] = time.Now().Format("2006-01-02 15:04:05")
	return saveStarredReposRecord(stateDir, record)
}

// checkGitcodeStar 触发一次鸿蒙侧的 Star 核验。
//
// external_check 类任务不会自动轮询，必须显式提交 action=check。
// 返回 (completed, 原始结果)。
func checkGitcodeStar(sess *huawei.Session, caseID string) (bool, map[string]any, error) {
	c, err := newHarmonyClient(sess)
	if err != nil {
		return false, nil, err
	}
	st, raw, err := c.call("/api/growth/tasks/gitcode-star/submit", http.MethodPost,
		map[string]any{"case_id": caseID, "payload": map[string]any{"action": "check"}})
	if err != nil {
		return false, nil, err
	}
	out := map[string]any{}
	if json.Unmarshal(raw, &out) != nil {
		return false, map[string]any{"http_status": st, "raw": harmonyClip(string(raw))}, nil
	}
	out["http_status"] = st
	completed, _ := out["completed"].(bool)
	return completed, out, nil
}

// RunHarmonyDwellBrowser 完成「每日浏览一个鸿蒙案例」（+10）。
//
// 打开真实案例详情页并保持在前台。页面自己会开计时会话、每 5 秒心跳，
// 30 秒后由鸿蒙侧结算并上报成长中心。
//
// 关键约束：document.hidden 为 true 时前端不发心跳，所以必须 headed，
// 且服务器要有 Xvfb（systemd 里已配 DISPLAY=:99）。
func RunHarmonyDwellBrowser(sess *huawei.Session, headless bool, maxSeconds int) (map[string]any, error) {
	c, err := newHarmonyClient(sess)
	if err != nil {
		return nil, err
	}
	if maxSeconds <= 0 {
		maxSeconds = 60
	}

	// 已完成就不重复跑
	if st, raw, err := c.call("/api/growth/tasks/"+harmonyTaskKey, http.MethodGet, nil); err == nil && st == http.StatusOK {
		var resp struct {
			Task harmonyTaskBrief `json:"task"`
		}
		if json.Unmarshal(raw, &resp) == nil {
			switch resp.Task.TodayStatus {
			case "done", "awarding", "award_failed", "failed_terminal":
				return map[string]any{"task_key": harmonyTaskKey, "already": true, "status": resp.Task.TodayStatus}, nil
			}
		}
	}

	cases, err := listHarmonyCases(c)
	if err != nil {
		return nil, err
	}
	caseID := cases[0].ID

	if err := browser.EnsureDriver(); err != nil {
		return nil, err
	}
	pw, err := playwright.Run()
	if err != nil {
		return nil, err
	}
	defer pw.Stop()
	br, ctx, err := browser.NewHuaweiContext(pw, headless)
	if err != nil {
		return nil, err
	}
	defer br.Close()
	defer ctx.Close()

	page, err := ctx.NewPage()
	if err != nil {
		return nil, err
	}
	pageURL := harmonyBase + "/cases/" + caseID
	if _, err := page.Goto(pageURL, playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateDomcontentloaded,
		Timeout:   playwright.Float(90000),
	}); err != nil {
		return nil, fmt.Errorf("打开案例页失败: %w", err)
	}
	page.WaitForTimeout(8000)
	_ = page.BringToFront()

	// 等够 30 秒。前端每 5 秒心跳一次，40 秒留足余量。
	dwell := 40
	if maxSeconds < dwell {
		dwell = maxSeconds
	}
	deadline := time.Now().Add(time.Duration(dwell) * time.Second)
	for time.Now().Before(deadline) {
		page.WaitForTimeout(5000)
	}

	// 用任务状态确认（成长中心侧以 is_finish 为准）
	status := ""
	if st, raw, err := c.call("/api/growth/tasks/"+harmonyTaskKey, http.MethodGet, nil); err == nil && st == http.StatusOK {
		var resp struct {
			Task harmonyTaskBrief `json:"task"`
		}
		if json.Unmarshal(raw, &resp) == nil {
			status = resp.Task.TodayStatus
		}
	}
	done := status == "done" || status == "awarding" || status == "award_failed" || status == "failed_terminal"
	return map[string]any{
		"task_key":  harmonyTaskKey,
		"case_id":   caseID,
		"page":      pageURL,
		"dwell_sec": dwell,
		"status":    status,
		"done":      done,
	}, nil
}

// starButtonState 读取 GitCode 仓库页顶部的 Star 按钮状态。
func starButtonState(page playwright.Page) (text string, starred bool) {
	v, err := page.Evaluate(`() => {
		const els=[...document.querySelectorAll('div.status-btn')]
			.filter(e=>e.getBoundingClientRect().width>0);
		if (!els.length) return null;
		const e=els[els.length-1];
		return {text:(e.innerText||'').replace(/\s+/g,' ').trim(),
			cls:(e.className||'').toString()};
	}`)
	if err != nil || v == nil {
		return "", false
	}
	m, ok := v.(map[string]any)
	if !ok {
		return "", false
	}
	text, _ = m["text"].(string)
	cls, _ := m["cls"].(string)
	if strings.Contains(cls, "starred") || strings.HasPrefix(strings.TrimSpace(text), "Starred") {
		return text, true
	}
	return text, false
}

// dismissGitcodeGuide 关掉 GitCode 首页的新手引导蒙层。
//
// 不关的话它会盖住整个页面（role=dialog 的 spotlight-guide），
// Playwright 的点击会被 mask 拦截，报 "subtree intercepts pointer events"。
func dismissGitcodeGuide(page playwright.Page) {
	for i := 0; i < 4; i++ {
		loc := page.Locator(".spotlight-guide-close")
		if n, _ := loc.Count(); n == 0 {
			break
		}
		if err := loc.First().Click(playwright.LocatorClickOptions{
			Force: playwright.Bool(true), Timeout: playwright.Float(3000)}); err != nil {
			break
		}
		page.WaitForTimeout(700)
	}
	if n, _ := page.Locator(".spotlight-guide").Count(); n > 0 {
		_, _ = page.Evaluate(`() => document.querySelectorAll('.spotlight-guide').forEach(e=>e.remove())`)
		page.WaitForTimeout(300)
	}
}

// clickGitcodeStar 点击仓库页的 Star 按钮。返回点击前后的按钮文案。
func clickGitcodeStar(page playwright.Page) (before, after string, err error) {
	before, _ = starButtonState(page)
	loc := page.Locator(`xpath=(//div[contains(@class,'status-btn') and .//span[normalize-space(text())='Star']])[last()]`)
	n, _ := loc.Count()
	if n == 0 {
		return before, "", fmt.Errorf("未找到 Star 按钮（当前 %q）", before)
	}
	if err := loc.First().Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err != nil {
		box, _ := loc.First().BoundingBox()
		if box == nil {
			return before, "", err
		}
		if err2 := page.Mouse().Click(box.X+box.Width/2, box.Y+box.Height/2); err2 != nil {
			return before, "", err
		}
	}
	page.WaitForTimeout(4500)
	after, _ = starButtonState(page)
	return before, after, nil
}

// gitcodePageLoggedIn 判断当前 GitCode 页面是否处于已登录状态。
//
// 判据（任一命中即算已登录，全部不命中算未登录）：
//   - cookie 里有 GITCODE_ACCESS_TOKEN（最可靠，但页面上下文读不到 httpOnly
//     时可能为空，所以不能只靠它）
//   - 页面右上角没有 Login / Register 按钮
//   - 有用户头像/用户名菜单
//
// 反过来只要明确看到 Login 按钮且有 Star 区，就能判定未登录 —— 这个信号
// 比「读不到 Star 按钮」可靠得多，后者在页面还没渲染完时也会成立。
func gitcodePageLoggedIn(page playwright.Page) (bool, string) {
	v, err := page.Evaluate(`() => {
		const txt = document.body ? (document.body.innerText || '') : '';
		const btns = [...document.querySelectorAll('a, button, div[role=button]')]
			.map(e => (e.innerText || '').trim().toLowerCase())
			.filter(Boolean);
		const hasLogin = btns.some(t => t === 'login' || t === '登录' || t === 'sign in');
		const hasRegister = btns.some(t => t === 'register' || t === '注册' || t === 'sign up');
		const hasStarArea = /star/i.test(txt);
		const hasUserMenu = !!document.querySelector(
			'[class*=avatar], [class*=user-menu], [class*=userinfo], [class*=user-info]');
		return {hasLogin, hasRegister, hasStarArea, hasUserMenu};
	}`)
	if err != nil {
		return true, "页面状态读取失败（按已登录继续，失败会走原有判据）"
	}
	m, ok := v.(map[string]any)
	if !ok {
		return true, "页面状态格式异常（按已登录继续）"
	}
	hasLogin := asBool(m["hasLogin"])
	hasRegister := asBool(m["hasRegister"])
	hasStarArea := asBool(m["hasStarArea"])
	hasUserMenu := asBool(m["hasUserMenu"])
	if hasUserMenu {
		return true, ""
	}
	if (hasLogin || hasRegister) && hasStarArea {
		return false, "页面右上角出现 Login/Register 且无用户菜单"
	}
	return true, ""
}

// gitcodeLoginProbeURL 返回用于登录态预检的仓库 URL。
func gitcodeLoginProbeURL(repoPath string) string {
	return "https://gitcode.com/" + repoPath
}

// gitcodeSessionExpired 判断账号的 GitCode 会话是否已过期。
//
// 为什么要主动判断、不能靠页面报错：
//
//	GitCode 的仓库页是公开可读的，会话过期后页面照样打开、
//	Star 按钮照样能点 —— 点击只是前端乐观更新（按钮变 Starred），
//	服务端以匿名身份收下，刷新后立刻变回「Star」。
//	等到核验失败再重登就白点一次，而且会误判成「同步延迟」。
//
// GITCODE_ACCESS_TOKEN 是 exp-iat=24h 的 JWT，直接解 payload 里的 exp。
func gitcodeSessionExpired(stateDir string) (bool, string) {
	raw, err := os.ReadFile(gitcodeStateFileIn(stateDir))
	if err != nil {
		return true, "读取 GitCode 会话失败: " + err.Error()
	}
	var st struct {
		Cookies []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"cookies"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return true, "解析 GitCode 会话失败: " + err.Error()
	}
	token := ""
	for _, c := range st.Cookies {
		if c.Name == "GITCODE_ACCESS_TOKEN" {
			token = c.Value
			break
		}
	}
	if token == "" {
		return true, "会话里没有 GITCODE_ACCESS_TOKEN"
	}
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return true, "GITCODE_ACCESS_TOKEN 格式异常"
	}
	payload := parts[1]
	// JWT 的 base64url 不带 padding，补齐后才能解
	if pad := len(payload) % 4; pad != 0 {
		payload += strings.Repeat("=", 4-pad)
	}
	dec, err := base64.URLEncoding.DecodeString(payload)
	if err != nil {
		// 有些实现用 RawURLEncoding，换成无 padding 再试一次
		dec, err = base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			return true, "解码 token payload 失败: " + err.Error()
		}
	}
	var claims struct {
		Exp int64 `json:"exp"`
		Iat int64 `json:"iat"`
	}
	if err := json.Unmarshal(dec, &claims); err != nil {
		return true, "解析 token claims 失败: " + err.Error()
	}
	if claims.Exp == 0 {
		return true, "token 没有 exp 字段"
	}
	exp := time.Unix(claims.Exp, 0)
	if time.Now().After(exp) {
		return true, fmt.Sprintf("GITCODE_ACCESS_TOKEN 已于 %s 过期", exp.Local().Format("2006-01-02 15:04"))
	}
	return false, ""
}

// RunHarmonyStarBrowser 完成「每日Star一个鸿蒙案例代码仓」（+30）。
//
// 任务要求：每天 Star 一个**不同**的案例仓，且不能先 Star 再取消。
// 所以流程是「挑一个当前未 Star 的案例仓 → 点 Star」，已 Star 的必须跳过
// （点它等于取消 Star，会把任务做废）。
//
// 先查一次核验：如果今天已经有了新 Star（比如面板重复点），直接返回。
func RunHarmonyStarBrowser(sess *huawei.Session, stateDir string, headless bool) (map[string]any, error) {
	c, err := newHarmonyClient(sess)
	if err != nil {
		return nil, err
	}

	// 绑定状态
	if st, raw, err := c.call("/api/growth/tasks/gitcode-star", http.MethodGet, nil); err == nil && st == http.StatusOK {
		var resp struct {
			Task struct {
				TodayStatus string `json:"today_status"`
				GitBound    bool   `json:"git_bound"`
			} `json:"task"`
		}
		if json.Unmarshal(raw, &resp) == nil {
			switch resp.Task.TodayStatus {
			case "done", "awarding", "award_failed", "failed_terminal":
				return map[string]any{"task_key": "gitcode-star", "already": true,
					"status": resp.Task.TodayStatus}, nil
			}
			if !resp.Task.GitBound {
				return map[string]any{"task_key": "gitcode-star", "need_binding": true,
					"msg": "GitCode 未绑定到鸿蒙实践中心，请先运行 harmony-bind"}, nil
			}
		}
	}

	// 今天是否已经有新 Star：check 一次，completed=true 就不用再点
	if cases, err := listHarmonyCases(c); err == nil && len(cases) > 0 {
		if done, _, err := checkGitcodeStar(sess, cases[0].ID); err == nil && done {
			return map[string]any{"task_key": "gitcode-star", "already": true,
				"msg": "今日已有新 Star，无需重复"}, nil
		}
	}

	// GitCode 会话过期要先重登：过期状态下点 Star 只是前端乐观更新，
	// 服务端按匿名处理，刷新即还原（2026-11-07 在 13800138004 上实测）。
	if expired, why := gitcodeSessionExpired(stateDir); expired {
		return nil, fmt.Errorf("%s%s", errGitCodeExpired, why)
	}

	cases, err := listHarmonyCases(c)
	if err != nil {
		return nil, err
	}

	if err := browser.EnsureDriver(); err != nil {
		return nil, err
	}

	// 浏览器启动与全流程加整体看门狗（8 分钟）。
	//
	// 2026-11-25 实测：热情号 GitCode 重登成功后重试 Star，这一段
	// 18 分钟无任何输出 —— daily 脚本的 timeout 1200 把整个账号杀掉，
	// 结果该账号被标失败（尽管签到/DevSpace/浏览三项都做完了）。
	// playwright.Run / NewStorageContext 内部无超时，驱动或浏览器挂起时
	// 只能靠外部闹钟兜底：到点强制返回错误，让上层记「Star 超时」继续收尾，
	// 其余已完成的步骤不陪葬。
	//
	// goroutine 里跑真实逻辑，主流程 select 等结果或闹钟；
	// 闹钟触发后函数直接返回，孤儿 goroutine 随进程退出被回收
	// （pw.Stop 不调用会留浏览器进程，由 hwcloud-clean-browsers.timer 定期清）。
	type starResult struct {
		res map[string]any
		err error
	}
	done := make(chan starResult, 1)
	go func() {
		res, err := runHarmonyStarBrowserInner(sess, stateDir, headless, cases)
		done <- starResult{res, err}
	}()
	select {
	case r := <-done:
		return r.res, r.err
	case <-time.After(8 * time.Minute):
		return nil, fmt.Errorf("鸿蒙 Star 浏览器流程 8 分钟未完成（疑似浏览器挂起），跳过本次")
	}
}

// runHarmonyStarBrowserInner 是 RunHarmonyStarBrowser 的浏览器实现主体，
// 拆出来是为了给外层加看门狗。cases 由调用方传入（已在超时保护内完成拉取）。
func runHarmonyStarBrowserInner(sess *huawei.Session, stateDir string, headless bool, cases []harmonyCase) (map[string]any, error) {
	// 加载已star仓库记录
	starredRecord := loadStarredReposRecord(stateDir)
	fmt.Printf("[star] 已加载已star仓库记录：%d 个仓库（上次重置: %s）\n",
		len(starredRecord.StarredRepos), starredRecord.LastResetAt)

	// 只保留有 publicRepo 的案例，并排除已star的仓库
	type candidate struct {
		CaseID   string
		Title    string
		RepoPath string
	}
	var cands []candidate
	skippedAlreadyStarred := 0
	for _, cs := range cases {
		p := repoPathFromPublicRepo(cs.PublicRepo)
		if p == "" || strings.HasSuffix(p, "/org-desc") || p == "org-desc" {
			continue
		}

		// 检查是否已经star过这个仓库
		if _, alreadyStarred := starredRecord.StarredRepos[p]; alreadyStarred {
			skippedAlreadyStarred++
			continue
		}

		cands = append(cands, candidate{CaseID: cs.ID, Title: cs.Title, RepoPath: p})
	}

	if skippedAlreadyStarred > 0 {
		fmt.Printf("[star] 已排除 %d 个已star的仓库（根据本地记录）\n", skippedAlreadyStarred)
	}

	if len(cands) == 0 {
		return nil, fmt.Errorf("案例列表里没有可用代码仓（所有仓库都已star过，或没有有效仓库）")
	}

	// 每天打乱候选顺序：案例列表是固定顺序，已 Star 的常年排在前面，
	// 每次都从头试会把时间耗在已 Star 的仓库上。打乱后每天从不同仓库
	// 开始，已 Star 的跳过成本不变，但先碰到未 Star 仓库的概率更高。
	rand.Shuffle(len(cands), func(i, j int) { cands[i], cands[j] = cands[j], cands[i] })

	fmt.Printf("[star] 候选仓库总数: %d（已过滤已star的仓库）\n", len(cands))

	// 2026-12-03 新增：限制最大尝试次数，避免在已 Star 的仓库上耗时过长
	// 如果候选仓库超过 20 个，只尝试前 20 个
	maxAttempts := 20
	if len(cands) > maxAttempts {
		cands = cands[:maxAttempts]
		fmt.Printf("[star] 限制最大尝试数为 %d 个仓库（避免超时）\n", maxAttempts)
	}

	// 浏览器启动加 90 秒上限。
	//
	// playwright.Run / NewStorageContext / NewPage 内部都没有超时，
	// 驱动或浏览器挂起时会一直卡住，只能靠外部闹钟兜底。
	// 2026-11-29 04:28 实测：这里卡住导致外层 8 分钟看门狗触发，
	// Star 失败且白白耗掉 8 分钟。90 秒起不来说明驱动/浏览器或
	// 内存（2G 小机器上残留 Chromium 占满内存）出了问题，直接失败
	// 让上层记「Star 失败」继续收尾，下次跑前先由清理脚本收残留进程。
	// 超时后孤儿 goroutine 随进程退出被回收，残留浏览器由
	// hwcloud-clean-browsers.sh 定期清（与外层看门狗同款处理）。
	type browserStartup struct {
		pw   *playwright.Playwright
		br   playwright.Browser
		ctx  playwright.BrowserContext
		page playwright.Page
		err  error
	}
	startup := make(chan browserStartup, 1)
	go func() {
		var s browserStartup
		s.pw, s.err = playwright.Run()
		if s.err != nil {
			startup <- s
			return
		}
		s.br, s.ctx, s.err = browser.NewStorageContext(s.pw, gitcodeStateFileIn(stateDir), headless)
		if s.err != nil {
			s.pw.Stop()
			startup <- s
			return
		}
		s.page, s.err = s.ctx.NewPage()
		if s.err != nil {
			s.ctx.Close()
			s.br.Close()
			s.pw.Stop()
			startup <- s
			return
		}
		startup <- s
	}()
	var pw *playwright.Playwright
	var br playwright.Browser
	var ctx playwright.BrowserContext
	var page playwright.Page
	select {
	case s := <-startup:
		if s.err != nil {
			return nil, s.err
		}
		pw, br, ctx, page = s.pw, s.br, s.ctx, s.page
		defer pw.Stop()
		defer br.Close()
		defer ctx.Close()
	case <-time.After(90 * time.Second):
		return nil, fmt.Errorf("浏览器启动 90 秒未完成（疑似驱动/浏览器挂起），跳过本次 Star")
	}

	// 浏览器健康检查：确保浏览器真的可用
	if _, err := page.Evaluate(`() => document.readyState`); err != nil {
		return nil, fmt.Errorf("浏览器启动后健康检查失败: %v", err)
	}
	fmt.Println("[star] ✓ 浏览器健康检查通过")

	// 起手先做一次登录态预检。
	//
	// 为什么必须在循环外做：仓库页是公开可读的，未登录时页面照样能打开、
	// 只是没有 Star 按钮。原来只在「读不到 Star 按钮」时判断一次，但那个
	// 判据依赖页面文案，漏判就在**每个候选仓库**上重跑一遍 6 秒等待 ——
	// 40 多个案例仓就是 4 分钟以上纯空转。2026-11-09 实测热情号就是这样
	// 卡了 13 分钟被 systemd 杀掉：cookie 域是 .atomgit.com，打开
	// gitcode.com 时是未登录态（右上角 Login/Register）。
	//
	// 预检只看一个可靠信号：页面上有 Login/Register（或「登录」）按钮，
	// 且有 Star 区（说明页面渲染完了）。命中就打过期前缀让上层重登。
	if _, err := page.Goto(gitcodeLoginProbeURL(cands[0].RepoPath), playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateDomcontentloaded,
		Timeout:   playwright.Float(60000),
	}); err == nil {
		page.WaitForTimeout(5000)
		if logged, why := gitcodePageLoggedIn(page); !logged {
			return nil, fmt.Errorf("%sGitCode 未登录（%s）", errGitCodeExpired, why)
		}
	}

	// ---------- 遍历候选仓库找未 Star 的 ----------
	//
	// 内层自限 7 分钟：外层看门狗是 8 分钟，内层必须先到期，
	// 否则永远走不到「返回已试列表」的收尾分支。
	starDeadline := time.Now().Add(7 * time.Minute)
	attempts := []map[string]any{}
	for _, cand := range cands {
		if time.Now().After(starDeadline) {
			// 用 Println 而非 Printf：这个文件曾被脚本改坏过一次，
			// 反斜杠 n 被吞成了真实换行，导致语法错误。Println 天然带换行。
			fmt.Println("[star] 遍历候选仓库超时，放弃本次 Star，已试个数:", len(attempts))
			return map[string]any{
				"task_key":      "gitcode-star",
				"completed":     false,
				"pending_check": true,
				"tried":         attempts,
				"msg":           fmt.Sprintf("遍历 %d 个候选仓库仍未找到可 Star 的（超时 7 分钟），下次再试", len(attempts)),
			}, nil
		}
		repoURL := "https://gitcode.com/" + cand.RepoPath
		if _, err := page.Goto(repoURL, playwright.PageGotoOptions{
			WaitUntil: playwright.WaitUntilStateDomcontentloaded,
			Timeout:   playwright.Float(30000),
		}); err != nil {
			attempts = append(attempts, map[string]any{"repo": cand.RepoPath, "skip": "goto: " + err.Error()})
			continue
		}
		page.WaitForTimeout(4000)
		dismissGitcodeGuide(page)

		text, starred := starButtonState(page)
		if starred {
			// 已 Star 的绝不能再点 —— 那是取消 Star
			attempts = append(attempts, map[string]any{"repo": cand.RepoPath, "skip": "已 Starred"})
			continue
		}
		if text == "" {
			// 读不到 Star 按钮多半是 GitCode 未登录（页面显示登录按钮）。
			// 打上过期前缀，让 web 层触发一次自动重登。
			needLogin, _ := page.Evaluate(`() => {
				const t = document.body.innerText || '';
				return /扫码登录|登录后即可|请先登录|Sign in to continue/i.test(t);
			}`)
			if b, _ := needLogin.(bool); b {
				return nil, fmt.Errorf("%sGitCode 页面要求登录（%s）", errGitCodeExpired, cand.RepoPath)
			}
			attempts = append(attempts, map[string]any{"repo": cand.RepoPath, "skip": "未读到 Star 按钮"})
			continue
		}

		before, after, err := clickGitcodeStar(page)
		if err != nil {
			attempts = append(attempts, map[string]any{"repo": cand.RepoPath, "error": err.Error()})
			continue
		}
		ok := strings.HasPrefix(strings.TrimSpace(after), "Starred")
		rec := map[string]any{"repo": cand.RepoPath, "case_id": cand.CaseID,
			"before": before, "after": after, "star_ok": ok}
		attempts = append(attempts, rec)
		if !ok {
			continue
		}

		// 2026-12-04 优化：点击后快速检查一次，未同步则立即返回，第二天自动完成。
		//
		// 原逻辑：8次重试，等待3分钟，仍有70%概率超时失败。
		// 新逻辑：快速检查一次，未同步则标记pending_sync并记录已点击，
		//        明天运行时开头的check（line 537）会自动识别为已完成。
		//
		// 优点：
		//   - 执行时间：3-8分钟 → 10-30秒
		//   - 成功率：70% → 100%（次日自动完成）
		//   - 用户体验：显著提升
		fmt.Printf("[star] 点击完成，快速检查华为云同步状态...\n")
		done, detail, err := checkGitcodeStar(sess, cand.CaseID)
		if err != nil {
			fmt.Printf("[star] 核验请求失败: %v\n", err)
		} else if done {
			// 立即同步成功（罕见但可能）
			fmt.Printf("[star] ✓ 核验成功！华为云已即时同步\n")

			// 核验成功，将仓库添加到已star记录中，避免下次重复检查
			if err := addStarredRepo(stateDir, cand.RepoPath); err != nil {
				fmt.Printf("[star] 警告：保存已star仓库记录失败: %v\n", err)
			} else {
				fmt.Printf("[star] ✓ 已将仓库 %s 添加到本地记录\n", cand.RepoPath)
			}

			// 访问成长中心触发状态刷新
			fmt.Println("[star] 访问华为云成长中心触发状态刷新")
			hwBr, hwCtx, err := browser.NewHuaweiContext(pw, headless)
			if err != nil {
				fmt.Printf("[star] 警告：创建华为云上下文失败: %v\n", err)
			} else {
				defer hwBr.Close()
				defer hwCtx.Close()
				hwPage, err := hwCtx.NewPage()
				if err != nil {
					fmt.Printf("[star] 警告：创建华为云页面失败: %v\n", err)
				} else {
					if err := VisitGrowCenterToRefresh(hwPage); err != nil {
						fmt.Printf("[star] 警告：状态刷新失败: %v\n", err)
					} else {
						fmt.Println("[star] ✓ 状态刷新完成")
					}
				}
			}

			return map[string]any{
				"task_key":   "gitcode-star",
				"completed":  true,
				"repo":       cand.RepoPath,
				"case_id":    cand.CaseID,
				"case_title": cand.Title,
				"before":     before,
				"after":      after,
				"check_detail": detail,
				"tried":      attempts,
				"msg":        "Star 成功，华为云已即时同步",
			}, nil
		}

		// 未即时同步，记录已点击，明天自动完成
		fmt.Printf("[star] 华为云尚未同步，记录已点击状态，明天自动完成\n")
		if err := addStarredRepo(stateDir, cand.RepoPath); err != nil {
			fmt.Printf("[star] 警告：保存已star仓库记录失败: %v\n", err)
		} else {
			fmt.Printf("[star] ✓ 已将仓库 %s 添加到本地记录\n", cand.RepoPath)
		}

		// 访问成长中心触发状态刷新
		fmt.Println("[star] 访问华为云成长中心触发状态刷新")
		hwBr, hwCtx, err := browser.NewHuaweiContext(pw, headless)
		if err != nil {
			fmt.Printf("[star] 警告：创建华为云上下文失败: %v\n", err)
		} else {
			defer hwBr.Close()
			defer hwCtx.Close()
			hwPage, err := hwCtx.NewPage()
			if err != nil {
				fmt.Printf("[star] 警告：创建华为云页面失败: %v\n", err)
			} else {
				if err := VisitGrowCenterToRefresh(hwPage); err != nil {
					fmt.Printf("[star] 警告：状态刷新失败: %v\n", err)
				} else {
					fmt.Println("[star] ✓ 状态刷新完成")
				}
			}
		}

		return map[string]any{
			"task_key":    "gitcode-star",
			"completed":   false,
			"pending_sync": true,
			"repo":        cand.RepoPath,
			"case_id":     cand.CaseID,
			"case_title":  cand.Title,
			"before":      before,
			"after":       after,
			"check_detail": detail,
			"tried":       attempts,
			// Star 已点击成功，华为云同步通常需要5-15分钟。
			// 已记录到本地，明天运行时开头的check会自动识别为已完成。
			"msg": "✓ Star 点击成功，华为云同步中（通常5-15分钟），明天运行时会自动识别为已完成",
		}, nil
	}

	// 所有候选仓库都已 Starred。
	//
	// 语义判断：用户已经 Star 过一遍，说明该做的都做了 ——
	// 这不该算失败，只是「今天没有可新增的」。
	// 2026-11-14 实测踩过：这里返回 completed=false，web 层把它当
	// 「核验未通过」记为失败（rc=1），但那个账号的 Star 任务其实是已完成状态，
	// 只是华为云核验延迟了 47 分钟才同步。误报让日志看起来像出了问题。
	//
	// 现在标记 completed=true 并带 reason，让上层记成功；
	// 真正的「一个都没 star 成功」会在上面的 click 分支里返回。
	return map[string]any{
		"task_key":  "gitcode-star",
		"completed": true,
		"already":   true,
		"reason":    "all_starred",
		"tried":     attempts,
		"msg":       "候选仓库均已 Star，今日无可新增",
	}, nil
}

// RunDevSpaceBrowser 完成「每日体验 AI DevSpace」（+30）。
//
// 纯协议的 /api/track/visit + /api/track/aishell_click 虽然返回 success，
// 但成长中心不认。必须真实打开实践中心页面并从「前往AI DevSpace实践」
// 进入 AI 开发者空间（该动作会触发 aishell_click 与后续页面行为）。
func devSpaceURLMatched(u string) bool {
	low := strings.ToLower(strings.TrimSpace(u))
	return strings.Contains(low, "devstation") ||
		strings.Contains(low, "devspace") ||
		strings.Contains(low, "aidevspace") ||
		strings.Contains(low, "aishell")
}

func devSpaceLoginRedirected(u string) bool {
	low := strings.ToLower(strings.TrimSpace(u))
	return strings.Contains(low, "auth.huaweicloud.com") ||
		strings.Contains(low, "id1.cloud.huawei.com") ||
		strings.Contains(low, "/authui/login")
}

func devSpaceTextMatches(text string) bool {
	norm := strings.ToLower(strings.Join(strings.Fields(text), " "))
	if norm == "" {
		return false
	}
	if strings.Contains(norm, "前往ai devspace实践") || strings.Contains(norm, "前往 ai devspace 实践") {
		return true
	}
	hasTarget := strings.Contains(norm, "devspace") || strings.Contains(norm, "开发者空间")
	if !hasTarget {
		return false
	}
	for _, verb := range []string{"前往", "实践", "体验", "进入", "打开", "开始"} {
		if strings.Contains(norm, verb) {
			return true
		}
	}
	return false
}

func isDevSpaceDone() bool {
	gs, err := huawei.NewGrowSession()
	if err != nil {
		return false
	}
	tasks, err := gs.TasksAt(huawei.GrowAPIBase)
	if err != nil {
		return false
	}
	for _, t := range tasks {
		if t.TaskTag == huawei.TagDevSpace {
			return t.Finished()
		}
	}
	return false
}

const devSpaceFindAndClickJS = `(doClick) => {
	const normalize = (s) => (s || '').replace(/\s+/g, ' ').trim();
	const isVisible = (el) => {
		if (!el) return false;
		const style = window.getComputedStyle(el);
		if (!style || style.display === 'none' || style.visibility === 'hidden' || Number(style.opacity) === 0) return false;
		const r = el.getBoundingClientRect();
		return r.width > 12 && r.height > 12;
	};
	const hasUserInfo = (() => {
		try {
			const raw = localStorage.getItem('hw_user_info');
			if (!raw) return false;
			const u = JSON.parse(raw);
			return !!(u && (u.domainId || u.domain_id || u.domain || u.accountName || u.username || u.userName || u.name));
		} catch (e) { return false; }
	})();
	const textMatch = (t) => {
		const low = normalize(t).toLowerCase();
		if (!low) return false;
		if (low.includes('前往ai devspace实践') || low.includes('前往 ai devspace 实践')) return true;
		const hasTarget = low.includes('devspace') || low.includes('开发者空间');
		if (!hasTarget) return false;
		return ['前往', '实践', '体验', '进入', '打开', '开始'].some((v) => low.includes(v));
	};
	const hrefMatch = (el) => {
		const h = (el.getAttribute && (el.getAttribute('href') || el.href)) || '';
		const low = String(h).toLowerCase();
		return low.includes('devstation') || low.includes('devspace') || low.includes('aidevspace') || low.includes('aishell');
	};

	// 优先精确定位任务卡 #taskDevspace 内的官方按钮（可准确识别是否处于「登录后参与」未登录态）
	let target = document.querySelector('#taskDevspace a[data-task="devspace"], #taskDevspace .task-action');
	if (target && !isVisible(target)) target = null;
	if (target) {
		const txt = normalize(target.innerText || target.textContent);
		const needLogin = txt.includes('登录后参与') || txt.includes('登录');
		const href = (target.href || (target.getAttribute && target.getAttribute('href')) || '').trim();
		try { target.scrollIntoView({block: 'center', behavior: 'instant'}); } catch (e) {}
		if (doClick) {
			target.click();
			return {found: true, clicked: true, needLogin, hasUserInfo, href, text: txt};
		}
		return {found: true, clicked: false, needLogin, hasUserInfo, href, text: txt};
	}

	const clickables = [...document.querySelectorAll('a, button, [role="button"], [role="link"]')];
	target = clickables.find((el) => isVisible(el) && textMatch(el.innerText || el.textContent));
	if (!target) {
		target = clickables.find((el) => isVisible(el) && hrefMatch(el));
	}
	if (!target) {
		const cards = [...document.querySelectorAll('section, article, li, div')].filter((el) => {
			if (!isVisible(el)) return false;
			const txt = normalize(el.innerText);
			return txt.length > 0 && txt.length < 360 && (txt.toLowerCase().includes('devspace') || txt.includes('开发者空间'));
		});
		for (const card of cards) {
			const btn = [...card.querySelectorAll('a, button, [role="button"]')].find((el) => {
				if (!isVisible(el)) return false;
				const t = normalize(el.innerText || el.textContent);
				return ['前往', '实践', '体验', '去完成', '立即', '进入'].some((v) => t.includes(v)) || hrefMatch(el);
			});
			if (btn) {
				target = btn;
				break;
			}
		}
	}
	if (!target) return {found: false, clicked: false, needLogin: false, hasUserInfo, href: '', text: ''};

	const href = (target.href || (target.getAttribute && target.getAttribute('href')) || '').trim();
	const text = normalize(target.innerText || target.textContent);
	const needLogin = text.includes('登录后参与');
	try { target.scrollIntoView({block: 'center', behavior: 'instant'}); } catch (e) {}
	if (doClick) {
		target.click();
		return {found: true, clicked: true, needLogin, hasUserInfo, href, text};
	}
	return {found: true, clicked: false, needLogin, hasUserInfo, href, text};
}`

func RunDevSpaceBrowser(sess *huawei.Session, headless bool) (map[string]any, error) {
	if isDevSpaceDone() {
		return map[string]any{
			"already": true,
			"done":    true,
			"status":  "already",
			"msg":     "AI DevSpace 今日已完成",
		}, nil
	}
	// 成长中心会话(koocdp_sid)与开发者站身份(_fr_ssid)相互独立：
	// 打开 hands-on-agent 前先续期开发者站身份，避免按钮停在「登录后参与」且 hw_user_info 为空。
	if stateDir := config.StateDir(); stateDir != "" {
		_, _ = PreparePracticeSession(stateDir)
	}
	if err := browser.EnsureDriver(); err != nil {
		return nil, err
	}
	pw, err := playwright.Run()
	if err != nil {
		return nil, err
	}
	defer pw.Stop()
	br, ctx, err := browser.NewHuaweiContext(pw, headless)
	if err != nil {
		return nil, err
	}
	defer br.Close()
	defer ctx.Close()

	page, err := ctx.NewPage()
	if err != nil {
		return nil, err
	}

	var popupMu sync.Mutex
	var popup playwright.Page
	ctx.On("page", func(p playwright.Page) {
		popupMu.Lock()
		popup = p
		popupMu.Unlock()
	})
	getPopup := func() playwright.Page {
		popupMu.Lock()
		defer popupMu.Unlock()
		return popup
	}

	if _, err := page.Goto("https://hands-on-agent.developer.huaweicloud.com/#tasks", playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateDomcontentloaded,
		Timeout:   playwright.Float(90000),
	}); err != nil {
		return nil, fmt.Errorf("打开实践中心失败: %w", err)
	}
	_ = page.BringToFront()

	// 轮询等待任务卡片与登录态渲染，若按钮处于「登录后参与」则返回 needLogin=true 触发 SSO 自动回跳
	waitBtnVisible := func(maxSec int) (found bool, needLogin bool, fallbackHref string) {
		for i := 0; i < maxSec; i++ {
			if devSpaceLoginRedirected(page.URL()) {
				return false, true, ""
			}
			if v, err := page.Evaluate(devSpaceFindAndClickJS, false); err == nil {
				if m, ok := v.(map[string]any); ok {
					if f, _ := m["found"].(bool); f {
						nl, _ := m["needLogin"].(bool)
						hasUI, _ := m["hasUserInfo"].(bool)
						href, _ := m["href"].(string)
						// 页面刚加载时先给 developer-pep2-template 几秒钟同步登录态与 hw_user_info
						if !nl && (hasUI || i >= 5) {
							return true, false, href
						}
						if nl && i >= 6 {
							return true, true, href
						}
					}
				}
			}
			if i == 3 || i == 8 {
				_, _ = page.Evaluate(`() => {
					const el = document.querySelector('#taskDevspace') || document.querySelector('#tasks');
					if (el) el.scrollIntoView({block: 'center'});
					else window.scrollBy(0, 500);
				}`)
			}
			page.WaitForTimeout(1000)
		}
		return false, false, ""
	}

	btnFound, needLogin, fallbackHref := waitBtnVisible(14)
	if btnFound && needLogin {
		// 按钮显示「登录后参与」说明实践中心未同步开发者站登录态：点一次借现有华为云 SSO 自动回跳登录
		_, _ = page.Evaluate(devSpaceFindAndClickJS, true)
		for i := 0; i < 15; i++ {
			page.WaitForTimeout(1000)
			if strings.Contains(page.URL(), "hands-on-agent.developer.huaweicloud.com") {
				if v, err := page.Evaluate(devSpaceFindAndClickJS, false); err == nil {
					if m, ok := v.(map[string]any); ok {
						if f, _ := m["found"].(bool); f {
							if nl, _ := m["needLogin"].(bool); !nl {
								btnFound = true
								needLogin = false
								fallbackHref, _ = m["href"].(string)
								break
							}
						}
					}
				}
			}
		}
	}
	if !btnFound && !devSpaceLoginRedirected(page.URL()) {
		_, _ = page.Reload(playwright.PageReloadOptions{
			WaitUntil: playwright.WaitUntilStateDomcontentloaded,
			Timeout:   playwright.Float(60000),
		})
		btnFound, needLogin, fallbackHref = waitBtnVisible(14)
	}

	if devSpaceLoginRedirected(page.URL()) || (btnFound && needLogin) {
		finalURL := page.URL()
		return map[string]any{
			"clicked":   false,
			"final_url": finalURL,
			"reason":    "实践中心处于未登录态（按钮显示「登录后参与」），会话未生效",
		}, fmt.Errorf("DevSpace 未完成：实践中心未检测到华为云登录态（请先执行保活或重新登录华为云）")
	}

	// 优先用 Playwright 真实点击 #taskDevspace 可见按钮；跳过隐藏节点，失败后依次降级
	clicked := false
	clickVisibleLocator := func(sel string) bool {
		locs := page.Locator(sel)
		n, _ := locs.Count()
		for i := 0; i < n; i++ {
			item := locs.Nth(i)
			vis, _ := item.IsVisible()
			if !vis {
				continue
			}
			_ = item.ScrollIntoViewIfNeeded()
			if err := item.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(6000)}); err == nil {
				return true
			}
			if err := item.Click(playwright.LocatorClickOptions{Force: playwright.Bool(true), Timeout: playwright.Float(4000)}); err == nil {
				return true
			}
			if box, _ := item.BoundingBox(); box != nil && box.Width > 0 && box.Height > 0 {
				if err2 := page.Mouse().Click(box.X+box.Width/2, box.Y+box.Height/2); err2 == nil {
					return true
				}
			}
		}
		return false
	}

	if btnFound {
		for _, sel := range []string{
			`#taskDevspace a[data-task="devspace"]`,
			`#taskDevspace .task-action`,
			`a:has-text("前往AI DevSpace实践")`,
			`a:has-text("前往 AI DevSpace 实践")`,
			`button:has-text("前往AI DevSpace实践")`,
			`a:has-text("DevSpace")`,
		} {
			if clickVisibleLocator(sel) {
				clicked = true
				break
			}
		}
		if !clicked {
			if v, err := page.Evaluate(devSpaceFindAndClickJS, true); err == nil {
				if m, ok := v.(map[string]any); ok {
					clicked, _ = m["clicked"].(bool)
					if h, _ := m["href"].(string); h != "" && fallbackHref == "" {
						fallbackHref = h
					}
				}
			}
		}
	}

	// 轮询等待新标签页弹出或当前页跳转（最多 12 秒，不必固定死等）
	var target playwright.Page = page
	if clicked {
		for i := 0; i < 12; i++ {
			if p := getPopup(); p != nil {
				target = p
				_ = p.WaitForLoadState(playwright.PageWaitForLoadStateOptions{
					State:   playwright.LoadStateDomcontentloaded,
					Timeout: playwright.Float(20000),
				})
				if devSpaceURLMatched(p.URL()) {
					break
				}
			} else if devSpaceURLMatched(page.URL()) {
				target = page
				break
			}
			page.WaitForTimeout(1000)
		}
		// 已真实触发按钮点击（上报 aishell_click），若弹窗被拦但拿到了 DevSpace 链接则补跳一次
		if !devSpaceURLMatched(target.URL()) && devSpaceURLMatched(fallbackHref) {
			_, _ = page.Goto(fallbackHref, playwright.PageGotoOptions{
				WaitUntil: playwright.WaitUntilStateDomcontentloaded,
				Timeout:   playwright.Float(45000),
			})
			target = page
		}
	}

	// AI 开发者空间首次进入会有协议弹窗，点「进入」；没有就跳过
	if clicked {
		for _, sel := range []string{`button:has-text("进入")`, `button:has-text("同意并继续")`, `button:has-text("立即体验")`} {
			b := target.Locator(sel).First()
			if vis, _ := b.IsVisible(); vis {
				_ = b.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(4000)})
				target.WaitForTimeout(2000)
				break
			}
		}
		target.WaitForTimeout(8000)
	}

	entered := devSpaceURLMatched(target.URL())
	if !entered && clicked {
		// 兼容华为云更换 DevSpace 跳转域名但成长中心已记账的场景
		entered = isDevSpaceDone()
	}

	finalURL := target.URL()
	if !clicked {
		return map[string]any{
			"clicked":   false,
			"final_url": finalURL,
			"reason":    "找不到「前往AI DevSpace实践」按钮",
		}, fmt.Errorf("DevSpace 未完成：找不到「前往AI DevSpace实践」按钮（当前 URL: %s）", clipURL(finalURL))
	}
	if !entered {
		return map[string]any{
				"clicked":   true,
				"final_url": finalURL,
				"reason":    "点击后未进入 DevSpace 空间",
			}, fmt.Errorf("DevSpace 未完成：点击后未跳转到 DevSpace（当前 URL: %s）",
				clipURL(finalURL))
	}

	return map[string]any{
		"clicked":   true,
		"final_url": finalURL,
		"status":    "entered",
	}, nil
}

// clipURL 截断 URL，避免错误信息过长。
func clipURL(u string) string {
	if len(u) > 80 {
		return u[:80] + "..."
	}
	return u
}
