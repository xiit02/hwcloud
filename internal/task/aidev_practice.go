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
		http:   &http.Client{Timeout: 25 * time.Second},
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
	req, err := http.NewRequest(method, aidevBase+path, rd)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("User-Agent", c.ua)
	req.Header.Set("Cookie", c.cookie)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", aidevBase+"/")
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
func (c *aidevClient) pickAidevPracticeCase() (string, string) {
	if st, raw, err := c.call("/api/v1/practices?page=1&page_size=20", http.MethodGet, nil); err == nil && st == http.StatusOK {
		var resp struct {
			Data struct {
				Items []struct {
					ID                 string `json:"id"`
					Title              string `json:"title"`
					StartButtonEnabled bool   `json:"start_button_enabled"`
					Status             string `json:"status"`
				} `json:"items"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &resp) == nil {
			for _, it := range resp.Data.Items {
				if it.ID != "" && it.StartButtonEnabled && (it.Status == "" || it.Status == "published") {
					return it.ID, it.Title
				}
			}
			for _, it := range resp.Data.Items {
				if it.ID != "" { return it.ID, it.Title }
			}
		}
	}
	return "p_b34f87cc", "Scheduler-定时任务抓取与分析 GitHub 热门"
}

func isAidevDailyCaseDone() bool {
	gs, err := huawei.NewGrowSession()
	if err != nil { return false }
	tasks, err := gs.Tasks()
	if err != nil { return false }
	for _, t := range tasks {
		if t.TaskTag == huawei.TagAIDevDailyCaseView && t.Finished() { return true }
	}
	return false
}

func RunAidevCaseView(sess *huawei.Session, headless bool, maxSeconds int) (map[string]any, error) {
	c, err := newAidevClient(sess)
	if err != nil { return nil, err }
	if maxSeconds <= 0 { maxSeconds = 60 }
	if isAidevDailyCaseDone() {
		return map[string]any{"task_key": aidevDailyCaseView, "already": true, "done": true, "msg": "今日已完成"}, nil
	}
	caseID, caseTitle := c.pickAidevPracticeCase()
	detailURL := fmt.Sprintf("%s/practices/%s", aidevBase, caseID)
	fmt.Printf("[aidev-case] 选定可实操案例: %s (%s)\n", caseTitle, detailURL)
	if err := browser.EnsureDriver(); err != nil { return nil, err }
	pw, err := playwright.Run()
	if err != nil { return nil, err }
	defer pw.Stop()
	br, ctx, err := browser.NewHuaweiContext(pw, headless)
	if err != nil { return nil, err }
	defer br.Close()
	defer ctx.Close()
	page, err := ctx.NewPage()
	if err != nil { return nil, err }

	var mu sync.Mutex
	euiOK, detailStatus, startsStatus, practiceStartStatus := false, 0, 0, 0
	page.OnResponse(func(resp playwright.Response) {
		u, st := resp.URL(), resp.Status()
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.Contains(u, "/api/v1/auth/huawei/eui-session"):
			if st >= 200 && st < 300 { euiOK = true }
		case strings.Contains(u, "/api/v1/analytics/practice-starts"):
			startsStatus = st
		case strings.Contains(u, "/api/v1/practices/") && strings.HasSuffix(u, "/start"):
			practiceStartStatus = st
		case strings.Contains(u, "/api/v1/practices/"+caseID):
			detailStatus = st
		}
	})
	if _, err := page.Goto(detailURL, playwright.PageGotoOptions{WaitUntil: playwright.WaitUntilStateDomcontentloaded, Timeout: playwright.Float(90000)}); err != nil {
		return nil, fmt.Errorf("打开AI云原生案例详情页失败: %w", err)
	}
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
			page.WaitForTimeout(1000)
		}
		return false
	}
	btnReady := waitStartBtn(15)
	if !btnReady {
		// aidevbp 接口偶发 504 导致详情未渲染时刷新页面重试一次
		_, _ = page.Reload(playwright.PageReloadOptions{WaitUntil: playwright.WaitUntilStateDomcontentloaded, Timeout: playwright.Float(60000)})
		btnReady = waitStartBtn(15)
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
	_ = page.BringToFront()
	dwell := 35
	if maxSeconds > 0 && maxSeconds < dwell { dwell = maxSeconds }
	fmt.Printf("[aidev-case] 浏览案例详情页 %d 秒（需满 30 秒）...\n", dwell)
	for elapsed := 0; elapsed < dwell; elapsed += 5 {
		step := 5
		if elapsed+step > dwell { step = dwell - elapsed }
		_, _ = page.Evaluate(`(y) => { try { window.scrollBy(0, y); } catch(e) {} }`, 180)
		time.Sleep(time.Duration(step) * time.Second)
	}
	_, _ = page.Evaluate(`() => { try { window.scrollTo(0, 0); } catch(e) {} }`)
	page.WaitForTimeout(1000)

	// 若页面初始化时 eui-session 遭遇 504，在点击前补刷一次会话
	mu.Lock()
	needEui := !euiOK
	mu.Unlock()
	if needEui {
		for retry := 0; retry < 2; retry++ {
			_, _ = page.Evaluate(`async () => { try { await fetch('/api/v1/auth/huawei/eui-session', {method:'POST', credentials:'include', headers:{'Content-Type':'application/json'}, body:'{}'}); } catch(e) {} }`)
			time.Sleep(3 * time.Second)
			mu.Lock()
			okNow := euiOK
			mu.Unlock()
			if okNow {
				break
			}
		}
	}

	clickStartBtn := func() (bool, string) {
		res, _ := page.Evaluate(`() => {
			const targets = ['开始实践', '继续实践'];
			const areas = [...document.querySelectorAll('.action-bar button, main button'), ...document.querySelectorAll('button')];
			for (const btn of areas) {
				const t = (btn.innerText || '').trim();
				if (targets.some(k => t === k || t.includes(k))) {
					const rect = btn.getBoundingClientRect();
					if (rect.width > 40 && rect.height > 20 && !btn.disabled) {
						btn.scrollIntoView({block: 'center'});
						btn.click();
						return {clicked: true, text: t};
					}
				}
			}
			return {clicked: false, text: ''};
		}`)
		if m, ok := res.(map[string]any); ok {
			if b, _ := m["clicked"].(bool); b {
				txt, _ := m["text"].(string)
				return true, txt
			}
		}
		return false, ""
	}

	// aidevbp 上游偶发 504 Gateway Timeout：若 /start 或 /practice-starts 非 2xx，最多重试点击 4 次
	clicked, clickedText := false, ""
	for attempt := 1; attempt <= 4; attempt++ {
		mu.Lock()
		if attempt > 1 {
			if startsStatus < 200 || startsStatus >= 300 {
				startsStatus = 0
			}
			if practiceStartStatus < 200 || practiceStartStatus >= 300 {
				practiceStartStatus = 0
			}
		}
		mu.Unlock()

		cOK, cTxt := clickStartBtn()
		if !cOK {
			if attempt == 1 {
				return map[string]any{"task_key": aidevDailyCaseView, "done": false, "clicked": false, "case_id": caseID, "msg": "未找到【开始实践】按钮"}, nil
			}
			break
		}
		clicked, clickedText = true, cTxt
		fmt.Printf("[aidev-case] 第 %d 次点击按钮: 【%s】\n", attempt, clickedText)

		for i := 0; i < 12; i++ {
			mu.Lock()
			s1, s2 := startsStatus, practiceStartStatus
			mu.Unlock()
			if s1 >= 200 && s1 < 300 && s2 >= 200 && s2 < 300 {
				break
			}
			// 两个请求都已明确返回（含 504），不必干等 12 秒，直接进入下一轮重试
			if s1 != 0 && s2 != 0 {
				break
			}
			time.Sleep(1 * time.Second)
		}

		mu.Lock()
		s1, s2 := startsStatus, practiceStartStatus
		mu.Unlock()
		if (s1 >= 200 && s1 < 300 && s2 >= 200 && s2 < 300) || isAidevDailyCaseDone() {
			break
		}
		if attempt < 4 {
			fmt.Printf("[aidev-case] 上报未达 2xx（start=HTTP %d, practice-starts=HTTP %d），5 秒后重试…\n", s2, s1)
			time.Sleep(5 * time.Second)
		}
	}

	mu.Lock(); finalEui, finalStarts, finalStart := euiOK, startsStatus, practiceStartStatus; mu.Unlock()
	fmt.Printf("[aidev-case] 上报状态: eui=%v practice-starts=HTTP %d start=HTTP %d\n", finalEui, finalStarts, finalStart)

	verified := false
	for i := 0; i < 3; i++ {
		if isAidevDailyCaseDone() { verified = true; break }
		time.Sleep(3 * time.Second)
	}
	bothOK := finalStarts >= 200 && finalStarts < 300 && finalStart >= 200 && finalStart < 300
	done := verified || bothOK
	msg := fmt.Sprintf("AI 云原生平台接口异常（start=HTTP %d, practice-starts=HTTP %d），未确认记账，请稍后重试", finalStart, finalStarts)
	if verified {
		msg = "华为云成长中心已确认完成 (+30)"
		fmt.Println("[aidev-case] ✓ 华为云成长中心已确认完成 (+30 积分)")
	} else if bothOK {
		msg = "已浏览 35 秒并点击【开始实践】上报成功（等待成长中心同步）"
	}
	return map[string]any{
		"task_key": aidevDailyCaseView, "done": done, "verified": verified, "pending_sync": bothOK && !verified,
		"clicked": clicked, "button": clickedText, "case_id": caseID,
		"case_title": caseTitle, "practice_starts_http": finalStarts,
		"practice_start_http": finalStart, "msg": msg,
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
