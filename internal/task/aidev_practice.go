package task

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/playwright-community/playwright-go"

	"cloudgrow/internal/browser"
	"cloudgrow/internal/huawei"
)

const (
	aidevBase          = "https://aidevbp.developer.huaweicloud.com"
	aidevDailyCaseView = huawei.TagAIDevDailyCaseView
	aidevWeeklyIssue   = huawei.TagAIDevWeeklyIssue
)

var aidevEndpointBase = aidevBase

// aidevClient 用账号的 Cookie 访问AI云原生实践中心。
type aidevClient struct {
	cookie string
	ua     string
	http   *http.Client
}

func newAidevClient(sess *huawei.Session) (*aidevClient, error) {
	if sess == nil {
		return nil, fmt.Errorf("会话为空")
	}
	ck := sess.CookieHeaderForURL(aidevBase + "/api/v1/auth/huawei/eui-session")
	if strings.TrimSpace(ck) == "" {
		return nil, fmt.Errorf("账号 Cookie 为空，请先登录")
	}
	ua := sess.UA
	if ua == "" {
		ua = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
			"(KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36"
	}
	return &aidevClient{
		cookie: ck,
		ua:     ua,
		http:   &http.Client{Timeout: 45 * time.Second},
	}, nil
}

func (c *aidevClient) call(path, method string, body any) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, aidevEndpointBase+path, rd)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("User-Agent", c.ua)
	req.Header.Set("Cookie", c.cookie)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", aidevEndpointBase+"/")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	return resp.StatusCode, raw, err
}

// RunAidevCaseView 完成「体验AI云原生实践案例」（每日 +30 积分）。
//
// 类似鸿蒙浏览案例，需要打开案例详情页并保持一定时间。
// 由于不清楚具体要求，这里实现一个通用的浏览器访问逻辑。
func (c *aidevClient) pickAidevPracticeCases(limit int) []aidevPracticeCandidate {
	if limit <= 0 {
		limit = 1
	}
	if st, raw, err := c.call("/api/v1/practices?page=1&page_size=20", http.MethodGet, nil); err == nil && st == http.StatusOK {
		if cands := aidevPickCandidatesFromJSON(raw, limit); len(cands) > 0 {
			return cands
		}
	}
	return []aidevPracticeCandidate{{ID: "p_b34f87cc", Title: "Scheduler-定时任务抓取与分析 GitHub 热门"}}
}

func (c *aidevClient) pickAidevPracticeCase() (string, string) {
	cands := c.pickAidevPracticeCases(1)
	return cands[0].ID, cands[0].Title
}

func isAidevDailyCaseDone() bool {
	gs, err := huawei.NewGrowSession()
	if err != nil {
		fmt.Printf("[aidev-case] 状态复核请求失败：%v\n", err)
		return false
	}
	tasks, err := gs.TasksAt(huawei.GrowAPIBase)
	if err != nil {
		fmt.Printf("[aidev-case] 状态复核请求失败：%v\n", err)
		return false
	}
	done, checkErr := aidevCaseCompleted(tasks)
	if checkErr != nil {
		fmt.Printf("[aidev-case] 状态复核：%v\n", checkErr)
	}
	return done
}

func RunAidevCaseView(sess *huawei.Session, headless bool, maxSeconds int) (map[string]any, error) {
	c, err := newAidevClient(sess)
	if err != nil {
		return nil, err
	}
	if maxSeconds <= 0 {
		maxSeconds = 60
	}
	if isAidevDailyCaseDone() {
		return map[string]any{"task_key": aidevDailyCaseView, "already": true, "done": true, "msg": "今日已完成"}, nil
	}
	candidates := c.pickAidevPracticeCases(2)
	caseID, caseTitle := candidates[0].ID, candidates[0].Title
	detailURL := fmt.Sprintf("%s/practices/%s", aidevBase, caseID)
	fmt.Printf("[aidev-case] 选定可实操案例: %s (%s)\n", caseTitle, detailURL)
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
	_ = page.AddInitScript(playwright.Script{Content: playwright.String(aidevRelaxTimeoutInitJS)})

	var mu sync.Mutex
	currentCaseID := caseID
	euiStatus, refreshStatus, detailStatus, startsStatus, practiceStartStatus := 0, 0, 0, 0, 0
	refreshRequested, startRequested, analyticsRequested := false, false, false
	analyticsAccepted, analyticsReceived := false, false
	var euiErrorCode, refreshErrorCode, analyticsErrorCode string
	var refreshFailure, startFailure, analyticsFailure string
	reqFailureText := func(req playwright.Request) string {
		if err := req.Failure(); err != nil {
			return err.Error()
		}
		return ""
	}
	ctx.OnRequestFailed(func(req playwright.Request) {
		u := req.URL()
		if !strings.HasPrefix(u, aidevBase+"/") {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		cid := currentCaseID
		if strings.Contains(u, "/api/v1/auth/refresh") {
			refreshFailure = aidevRequestFailureLabel(reqFailureText(req))
		}
		switch aidevCaseResponseKind(u, req.Method(), cid) {
		case "analytics":
			analyticsFailure = aidevRequestFailureLabel(reqFailureText(req))
		case "start":
			startFailure = aidevRequestFailureLabel(reqFailureText(req))
		}
	})
	ctx.OnRequest(func(req playwright.Request) {
		u, method := req.URL(), req.Method()
		if !strings.Contains(u, aidevBase) {
			return
		}
		mu.Lock()
		cid := currentCaseID
		if strings.Contains(u, "/api/v1/auth/refresh") {
			refreshRequested = true
		}
		switch aidevCaseResponseKind(u, method, cid) {
		case "analytics":
			analyticsRequested = true
		case "start":
			startRequested = true
		}
		mu.Unlock()
	})
	ctx.OnResponse(func(resp playwright.Response) {
		u, st := resp.URL(), resp.Status()
		method := resp.Request().Method()
		mu.Lock()
		cid := currentCaseID
		kind := aidevCaseResponseKind(u, method, cid)
		if strings.HasPrefix(u, aidevBase+"/api/v1/auth/refresh") {
			refreshStatus = st
			refreshFailure = ""
		} else if strings.HasPrefix(u, aidevBase+"/api/v1/auth/huawei/eui-session") {
			euiStatus = st
		} else if kind == "analytics" {
			startsStatus = st
			analyticsFailure = ""
		} else if kind == "start" {
			practiceStartStatus = st
			startFailure = ""
		} else if method == http.MethodGet && strings.Contains(u, "/api/v1/practices/"+cid) {
			detailStatus = st
		}
		mu.Unlock()
		if strings.Contains(u, "/api/v1/auth/refresh") {
			if st == http.StatusUnauthorized || st == http.StatusForbidden {
				var errorCode string
				if body, err := resp.Body(); err == nil {
					errorCode = aidevSafeErrorCode(st, body)
				}
				mu.Lock()
				refreshErrorCode = errorCode
				mu.Unlock()
			}
			return
		}
		if strings.Contains(u, "/api/v1/auth/huawei/eui-session") {
			if st == http.StatusUnauthorized || st == http.StatusForbidden {
				var errorCode string
				if body, err := resp.Body(); err == nil {
					errorCode = aidevSafeErrorCode(st, body)
				}
				mu.Lock()
				euiErrorCode = errorCode
				mu.Unlock()
			}
			return
		}
		if kind == "analytics" {
			body, err := resp.Body()
			accepted := err == nil && aidevAcceptedResponse(st, body)
			errorCode := ""
			if err == nil {
				errorCode = aidevSafeErrorCode(st, body)
			}
			mu.Lock()
			startsStatus = st
			analyticsAccepted = accepted
			analyticsReceived = true
			analyticsErrorCode = errorCode
			mu.Unlock()
			return
		}
	})

	waitStartBtn := func(maxSec int) bool {
		for i := 0; i < maxSec; i++ {
			if v, err := page.Evaluate(`() => {
				for (const b of document.querySelectorAll('button')) {
					const t = (b.innerText || '').trim();
					if (t === '开始实践' || t === '继续实践') {
						const r = b.getBoundingClientRect();
						if (r.width > 40 && r.height > 20) return true;
					}
				}
				return false;
			}`); err == nil {
				if ok, _ := v.(bool); ok {
					return true
				}
			}
			mu.Lock()
			ds := detailStatus
			mu.Unlock()
			// 服务端已明确返回 5xx（如 504 Gateway Timeout）时不必干等满 45 秒，尽快退避重试
			if ds >= 500 && i >= 2 {
				return false
			}
			page.WaitForTimeout(1000)
		}
		return false
	}

	ensureSession := func(forceReset bool) (bool, string) {
		var sessionReady bool
		var sessionReason string
		for retry := 0; retry < 2; retry++ {
			v, serr := page.Evaluate(aidevEnsurePageSessionJS, forceReset && retry == 0)
			if serr != nil {
				sessionReason = serr.Error()
			} else if m, ok := v.(map[string]any); ok {
				sessionReady, _ = m["ok"].(bool)
				sessionReason, _ = m["reason"].(string)
			}
			if sessionReady {
				return true, ""
			}
			page.WaitForTimeout(1500)
		}
		return false, sessionReason
	}

	dismissDialog := func() bool {
		v, err := page.Evaluate(aidevDismissDialogJS)
		if err != nil {
			return false
		}
		ok, _ := v.(bool)
		if ok {
			page.WaitForTimeout(500)
		}
		return ok
	}

	clickStartBtn := func() (bool, string) {
		dismissDialog()
		for _, text := range []string{"开始实践", "继续实践"} {
			buttons := page.GetByRole("button", playwright.PageGetByRoleOptions{Name: text, Exact: playwright.Bool(true)})
			n, _ := buttons.Count()
			for i := 0; i < n; i++ {
				btn := buttons.Nth(i)
				visible, _ := btn.IsVisible()
				enabled, _ := btn.IsEnabled()
				if visible && enabled {
					if err := btn.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err == nil {
						return true, text
					}
				}
			}
		}
		// 兼容按钮内包含图标/空白导致精确 role 文本未命中的情况
		res, err := page.Evaluate(`() => {
			const targets = ['开始实践', '继续实践'];
			const areas = [...document.querySelectorAll('.action-bar button, main button'), ...document.querySelectorAll('button')];
			for (const btn of areas) {
				const t = (btn.innerText || '').trim();
				if (targets.some(k => t === k || t.includes(k))) {
					const r = btn.getBoundingClientRect();
					if (r.width > 40 && r.height > 20 && !btn.disabled) {
						btn.scrollIntoView({block: 'center'});
						btn.click();
						return {clicked: true, text: t};
					}
				}
			}
			return {clicked: false, text: ''};
		}`)
		if err == nil {
			if m, ok := res.(map[string]any); ok {
				if b, _ := m["clicked"].(bool); b {
					txt, _ := m["text"].(string)
					return true, txt
				}
			}
		}
		return false, ""
	}

	dwellPage := func() {
		_ = page.BringToFront()
		dwell := 35
		if maxSeconds > 0 && maxSeconds < dwell {
			dwell = maxSeconds
		}
		fmt.Printf("[aidev-case] 浏览案例详情页 %d 秒（需满 30 秒）...\n", dwell)
		for elapsed := 0; elapsed < dwell; elapsed += 5 {
			step := 5
			if elapsed+step > dwell {
				step = dwell - elapsed
			}
			_, _ = page.Evaluate(`(y) => { try { window.scrollBy(0, y); } catch(e) {} }`, 180)
			time.Sleep(time.Duration(step) * time.Second)
		}
		_, _ = page.Evaluate(`() => { try { window.scrollTo(0, 0); } catch(e) {} }`)
		page.WaitForTimeout(1000)
	}

	openCase := func(cand aidevPracticeCandidate) (bool, error) {
		mu.Lock()
		currentCaseID = cand.ID
		detailStatus = 0
		mu.Unlock()
		caseID, caseTitle = cand.ID, cand.Title
		detailURL = fmt.Sprintf("%s/practices/%s", aidevBase, caseID)
		if _, err := page.Goto(detailURL, playwright.PageGotoOptions{WaitUntil: playwright.WaitUntilStateDomcontentloaded, Timeout: playwright.Float(90000)}); err != nil {
			return false, fmt.Errorf("打开AI云原生案例详情页失败: %w", err)
		}
		for attempt := 0; attempt < 3; attempt++ {
			if attempt > 0 {
				fmt.Printf("[aidev-case] 案例详情未就绪（HTTP %d），5 秒后第 %d 次刷新重试…\n", func() int { mu.Lock(); defer mu.Unlock(); return detailStatus }(), attempt+1)
				time.Sleep(5 * time.Second)
				mu.Lock()
				detailStatus = 0
				mu.Unlock()
				_, _ = page.Reload(playwright.PageReloadOptions{WaitUntil: playwright.WaitUntilStateDomcontentloaded, Timeout: playwright.Float(60000)})
			}
			if waitStartBtn(45) {
				return true, nil
			}
		}
		return false, nil
	}

	btnReady, openErr := openCase(candidates[0])
	if openErr != nil {
		return nil, openErr
	}
	if !btnReady && len(candidates) > 1 {
		fmt.Printf("[aidev-case] 主案例详情加载失败，切换备用案例: %s (%s)\n", candidates[1].Title, candidates[1].ID)
		btnReady, openErr = openCase(candidates[1])
		if openErr != nil {
			return nil, openErr
		}
	}
	if !btnReady {
		mu.Lock()
		ds := detailStatus
		mu.Unlock()
		msg := "未找到【开始实践】按钮（案例详情未能加载）"
		if ds >= 500 {
			msg = fmt.Sprintf("AI 云原生实践中心服务端异常（HTTP %d），案例详情未能加载，可稍后重试", ds)
		}
		return map[string]any{"task_key": aidevDailyCaseView, "done": false, "clicked": false, "case_id": caseID, "detail_http": ds, "msg": msg}, nil
	}
	dwellPage()

	if ok, reason := ensureSession(false); !ok {
		return map[string]any{"task_key": aidevDailyCaseView, "done": false, "clicked": false,
			"msg": "AI 云原生页面登录未就绪，未启动实践：" + reason}, nil
	}

	resetClickTracking := func() {
		mu.Lock()
		startsStatus = 0
		practiceStartStatus = 0
		startRequested = false
		analyticsRequested = false
		analyticsAccepted = false
		analyticsReceived = false
		startFailure = ""
		analyticsFailure = ""
		analyticsErrorCode = ""
		mu.Unlock()
	}

	waitAnalytics := func(timeoutSec int) {
		for i := 0; i < timeoutSec; i++ {
			mu.Lock()
			received, requested, failure := analyticsReceived, analyticsRequested, analyticsFailure
			mu.Unlock()
			if received || failure != "" {
				break
			}
			// 若点击后弹出“超时实践提示”等阻塞弹窗且尚未触发上报，顺手关掉以便观察/重试
			if (i == 8 || i == 16) && !requested {
				dismissDialog()
			}
			time.Sleep(time.Second)
		}
	}

	clicked, clickedText := clickStartBtn()
	if !clicked {
		return map[string]any{"task_key": aidevDailyCaseView, "done": false, "clicked": false, "case_id": caseID, "msg": "未找到可点击的【开始实践】按钮"}, nil
	}
	fmt.Printf("[aidev-case] 已点击【%s】，等待官网记账上报…\n", clickedText)
	waitAnalytics(50)

	verified := false
	mu.Lock()
	acceptedNow, stNow, startNow, failNow := analyticsAccepted, startsStatus, practiceStartStatus, analyticsFailure
	mu.Unlock()

	if aidevShouldRetryAnalytics(acceptedNow, stNow, failNow) {
		if isAidevDailyCaseDone() {
			verified = true
		} else {
			fmt.Printf("[aidev-case] 首次上报未确认（start=HTTP %d, practice-starts=HTTP %d, failure=%q），准备恢复重试…\n", startNow, stNow, failNow)
			dismissDialog()
			forceReset := stNow == http.StatusUnauthorized || stNow == http.StatusForbidden
			if startNow >= 200 && startNow < 300 && len(candidates) > 1 && candidates[1].ID != caseID {
				// 原案例 /start 已 200 但上报未确认（可能卡在旧实例或超时提示），切换备用案例重走完整流程
				fmt.Printf("[aidev-case] 切换备用案例重试: %s (%s)\n", candidates[1].Title, candidates[1].ID)
				if ready2, err2 := openCase(candidates[1]); err2 == nil && ready2 {
					dwellPage()
					if ok2, _ := ensureSession(forceReset); ok2 {
						resetClickTracking()
						if cOK, cTxt := clickStartBtn(); cOK {
							clicked, clickedText = true, cTxt
							fmt.Printf("[aidev-case] 备用案例已点击【%s】，等待官网记账上报…\n", clickedText)
							waitAnalytics(50)
						}
					}
				}
			} else {
				// /start 未达 2xx 或无备用案例：等 4 秒后补刷会话并重试一次
				time.Sleep(4 * time.Second)
				if ok2, _ := ensureSession(forceReset); ok2 {
					resetClickTracking()
					if cOK, cTxt := clickStartBtn(); cOK {
						clicked, clickedText = true, cTxt
						fmt.Printf("[aidev-case] 重试点击【%s】，等待官网记账上报…\n", clickedText)
						waitAnalytics(50)
					}
				}
			}
		}
	}

	if !verified {
		for i := 0; i < 3; i++ {
			if isAidevDailyCaseDone() {
				verified = true
				break
			}
			time.Sleep(3 * time.Second)
		}
	}
	mu.Lock()
	finalEui, finalRefresh, finalDetail, finalStarts, finalStart := euiStatus, refreshStatus, detailStatus, startsStatus, practiceStartStatus
	finalRefreshRequested, finalStartRequested, finalAnalyticsRequested := refreshRequested, startRequested, analyticsRequested
	finalEuiErrorCode, finalRefreshErrorCode, finalErrorCode := euiErrorCode, refreshErrorCode, analyticsErrorCode
	finalRefreshFailure, finalStartFailure, finalAnalyticsFailure := refreshFailure, startFailure, analyticsFailure
	reportAccepted := analyticsAccepted
	mu.Unlock()
	fmt.Printf("[aidev-case] 上报状态: eui=HTTP %d refresh=HTTP %d detail=HTTP %d practice-starts=HTTP %d start=HTTP %d\n", finalEui, finalRefresh, finalDetail, finalStarts, finalStart)
	done := verified
	refreshLabel := aidevRequestResultLabel(finalRefresh, finalRefreshRequested, finalRefreshFailure)
	startLabel := aidevRequestResultLabel(finalStart, finalStartRequested, finalStartFailure)
	analyticsLabel := aidevRequestResultLabel(finalStarts, finalAnalyticsRequested, finalAnalyticsFailure)
	msg := fmt.Sprintf("AI 云原生记账未确认（EUI：%s，刷新：%s，启动：%s，上报：%s）", aidevHTTPLabel(finalEui), refreshLabel, startLabel, analyticsLabel)
	if finalEuiErrorCode != "" {
		msg += "，EUI错误码：" + finalEuiErrorCode
	}
	if finalRefreshErrorCode != "" {
		msg += "，刷新错误码：" + finalRefreshErrorCode
	}
	if finalErrorCode != "" {
		msg += "，上报错误码：" + finalErrorCode
	}
	if verified {
		msg = "华为云成长中心已确认完成 (+30)"
		fmt.Println("[aidev-case] ✓ 华为云成长中心已确认完成 (+30 积分)")
	} else if reportAccepted {
		msg = "已浏览 35 秒并点击【开始实践】上报成功（等待成长中心同步）"
	}
	return map[string]any{
		"task_key": aidevDailyCaseView, "done": done, "verified": verified, "pending_sync": reportAccepted && !verified,
		"clicked": clicked, "button": clickedText, "case_id": caseID,
		"case_title": caseTitle, "eui_http": finalEui, "eui_error_code": finalEuiErrorCode,
		"refresh_http": finalRefresh, "refresh_error_code": finalRefreshErrorCode,
		"refresh_requested": finalRefreshRequested, "refresh_failure": finalRefreshFailure,
		"start_requested": finalStartRequested, "start_failure": finalStartFailure,
		"analytics_requested": finalAnalyticsRequested, "analytics_failure": finalAnalyticsFailure,
		"detail_http": finalDetail, "practice_starts_http": finalStarts,
		"practice_start_http": finalStart, "analytics_error_code": finalErrorCode, "msg": msg,
	}, nil
}

// RunAidevIssue 完成「给AI云原生开发实践中心提Issue」（每周 +60 积分）。
//
// 类似鸿蒙提Issue的逻辑，需要找到代码仓库并创建Issue。
// 实现方式：访问实践中心 → 找到代码仓库链接 → 跳转到GitCode → 创建Issue
func RunAidevIssue(sess *huawei.Session, headless bool) (map[string]any, error) {
	c, err := newAidevClient(sess)
	if err != nil {
		return nil, err
	}

	// 先查任务状态
	if st, raw, err := c.call("/api/growth/tasks", http.MethodGet, nil); err == nil && st == http.StatusOK {
		var resp struct {
			Tasks []struct {
				TaskKey     string `json:"task_key"`
				TodayStatus string `json:"today_status"`
			} `json:"tasks"`
		}
		if json.Unmarshal(raw, &resp) == nil {
			for _, t := range resp.Tasks {
				if strings.Contains(t.TaskKey, "issue") {
					if t.TodayStatus == "done" || t.TodayStatus == "awarding" {
						return map[string]any{
							"task_key": t.TaskKey,
							"already":  true,
							"status":   t.TodayStatus,
							"msg":      "本周已完成",
						}, nil
					}
				}
			}
		}
	}

	// 第一步：目标仓库固定为 Lingxi-HandsOn/PracticeHub
	repoURL := "https://gitcode.com/Lingxi-HandsOn/PracticeHub"
	issuesCreateURL := strings.TrimSuffix(repoURL, "/") + "/issues/create"
	fmt.Printf("[aidev-issue] 目标仓库: %s\n", repoURL)

	issueTitle := fmt.Sprintf("建议：优化 AI 云原生实践案例体验 (%s)", time.Now().Format("2006-01-02"))
	issueBody := `## 背景
近期体验了 AI 云原生开发实践中心的相关案例，整体流程比较顺畅。

## 期望功能
1. 增加更多典型业务场景的实践案例与步骤说明
2. 优化在线实践环境的交互引导与加载状态反馈
3. 补充常见报错排查指南与环境依赖说明

## 使用场景
日常开发者通过实践中心快速学习 AI 云原生应用搭建和调试流程时，更清晰的案例说明可以显著降低上手成本。

## 补充说明
感谢团队持续维护，期待平台越来越好用！`

	// 直接复用 gitcode.go 已验证的新版 GitCode/AtomGit 提 Issue 引擎（含 refresh_token 预热、模板选择、精准标题框、CM6 编辑器与 POST 响应验证）
	res, err := CreateIssueAt(issuesCreateURL, issueTitle, issueBody, "feature", headless, false)
	if err != nil {
		return nil, err
	}
	issueURL, _ := res["url"].(string)
	return map[string]any{
		"task_key":  aidevWeeklyIssue,
		"done":      true,
		"repo_url":  repoURL,
		"issue_url": issueURL,
		"detail":    res,
		"msg":       "已提交 Issue 到 AI 云原生开发实践中心",
	}, nil
}
