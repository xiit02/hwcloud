package task

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/playwright-community/playwright-go"

	"cloudgrow/internal/browser"
	"cloudgrow/internal/config"
	"cloudgrow/internal/fsutil"
	"cloudgrow/internal/huawei"
)

// 鸿蒙实践中心的「云端实践」(+100，每周)。
//
// 为什么纯协议走不通：
//   evaluator 是 external_report，`submit` 接口直接 403
//   `browser_submit_not_allowed` —— 上报由 DevSpace 环境内部完成，
//   不对外暴露提交口。
//
// 完整链路（全部在浏览器里完成）：
//  1. 打开 devstation 的 harmony-practice-center 页，让它走
//     index/islogin?ticket=ST-... 完成 DevSpace 侧登录
//  2. 点「临时凭据自动配置」弹窗的「同意」—— 不点会一直卡在这个弹窗，
//     永远进不了环境
//  3. 环境创建/启动（容器 devenv），等「环境准备中」消失
//  4. 环境就绪后 floor-practice-center 会加载，上报由平台侧自己发
//
// 关于内测资格：
//   案例详情页的「云端实践」按钮会先查 beta-harmony-practice-application，
//   但那个接口在 devstation-svc.connect 域，用 Go 发要过 WAF + CSRF，
//   实测拿不到登录态（403 not login）。好在这不影响主流程 ——
//   直接打开 DevSpace 页面本身就会走完整登录并创建环境。
//   申请状态只是给人看的信息，不是执行前提。
//
// 注意：这个函数会真的创建/启动一个 DevSpace 容器环境，消耗核时。
// 调用前应先确认任务未完成。

const (
	// 2026-12 实测：旧入口 /ai-devspace/beta/harmony-practice-center 已下线（报「未找到AI开发者空间模板」）。
	// 新版官方入口为鸿蒙实践中心 /cloud/version-select（可自动获取最新 dc / dc_sign 模板参数，且提供秒级启动、不耗核时的「体验版」）。
	// 注意：成长中心规则明确要求「每周需实践不同案例，同一个案例 30 天内重复实践不会获得积分」，
	// 因此优先从 /api/cases 动态轮换最近 35 天未实践过的新案例，下方常量仅作接口不可用时的兜底。
	harmonyVersionSelectURL    = "https://harmonybp.developer.huaweicloud.com/cloud/version-select?repo_name=HarmonyOS-APPTMPL-Takeaway&repo_url=https%3A%2F%2Fgitcode.com%2Fharmony-practice-center%2FHarmonyOS-APPTMPL-Takeaway"
	devSpaceExperienceFallback = "https://devstation.developer.huaweicloud.com/aidevspace?dc=fI-_SjNBFEdfZbn1Lkzy5d83rVUeQCwkxZ3ZG3dk584wM7ugy4JgpZVoZWNto1ZiCiEv40p8C0kewPIHPzjndMBoCSR83zwMn1fZz2a7u38cXp92H-9fm5dhe52dkDpeQg66iclZc4nJOI4gO0BTUhs9atovXSEz1SChpJZq5ylADqWzaHhZgoTpQqsRrcf_9HQy0Qv1fz4bkZqLsZ4IMZ9NIYcaG9YVyNMOvAsJ5GghhOhXOTBReeR4bYIFucY6Ug4xkY-Hc43qQB7u3obb5z8rnLXIe51zpwritrDIeEYha3xWYbCOLwofUCejqdDEiQL0q77vfwMAAP__&dc_sign=7e4ad04ecf1b8e334b2ecd0b45046913a9b8b48ceac5690b0d19313e98043717"
	cloudPracticeCooldownDays  = 35
)

type cloudPracticeHistory struct {
	Practiced map[string]string `json:"practiced"` // repo_name -> RFC3339 timestamp
}

func cloudPracticeHistoryFile() string {
	return filepath.Join(config.StateDir(), "cloud_practice_history.json")
}

func loadCloudPracticeHistory(path string) cloudPracticeHistory {
	h := cloudPracticeHistory{Practiced: map[string]string{}}
	raw, err := os.ReadFile(path)
	if err != nil {
		return h
	}
	_ = json.Unmarshal(raw, &h)
	if h.Practiced == nil {
		h.Practiced = map[string]string{}
	}
	return h
}

func saveCloudPracticeHistory(path string, h cloudPracticeHistory) {
	if h.Practiced == nil {
		h.Practiced = map[string]string{}
	}
	data, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = fsutil.WriteFileAtomic(path, data, 0o600)
}

func cleanHarmonyRepoURL(raw string) (repoName, repoURL string) {
	u := strings.TrimSpace(raw)
	u = strings.TrimSuffix(u, "/")
	u = strings.TrimSuffix(u, ".git")
	if u == "" {
		return "", ""
	}
	parts := strings.Split(u, "/")
	name := strings.TrimSpace(parts[len(parts)-1])
	if name == "" || name == "org-desc" {
		return "", ""
	}
	return name, u
}

func buildHarmonyVersionSelectURL(repoName, repoURL string) string {
	q := url.Values{}
	q.Set("repo_name", repoName)
	q.Set("repo_url", repoURL)
	return "https://harmonybp.developer.huaweicloud.com/cloud/version-select?" + q.Encode()
}

func selectFreshCloudPracticeCase(cases []harmonyCase, hist cloudPracticeHistory, now time.Time) (repoName, repoURL, title string) {
	cutoff := now.AddDate(0, 0, -cloudPracticeCooldownDays)
	isRecent := func(name string) bool {
		ts, ok := hist.Practiced[name]
		if !ok {
			return false
		}
		t, err := time.Parse(time.RFC3339, ts)
		if err != nil {
			return false
		}
		return t.After(cutoff)
	}
	var fallbackName, fallbackURL, fallbackTitle string
	for _, cs := range cases {
		name, cleanURL := cleanHarmonyRepoURL(cs.PublicRepo)
		if name == "" || cleanURL == "" {
			continue
		}
		if fallbackName == "" {
			fallbackName, fallbackURL, fallbackTitle = name, cleanURL, cs.Title
		}
		if !isRecent(name) {
			return name, cleanURL, cs.Title
		}
	}
	if fallbackName != "" {
		return fallbackName, fallbackURL, fallbackTitle
	}
	return "HarmonyOS-APPTMPL-Takeaway", "https://gitcode.com/harmony-practice-center/HarmonyOS-APPTMPL-Takeaway", "HarmonyOS-APPTMPL-Takeaway"
}

func pickCloudPracticeTarget() (repoName, targetURL, title string) {
	hist := loadCloudPracticeHistory(cloudPracticeHistoryFile())
	if sess, err := huawei.NewForAccount(config.StateDir()); err == nil {
		if c, cerr := newHarmonyClient(sess); cerr == nil {
			if cases, lerr := listHarmonyCases(c); lerr == nil && len(cases) > 0 {
				name, repoURL, csTitle := selectFreshCloudPracticeCase(cases, hist, time.Now())
				if name != "" && repoURL != "" {
					return name, buildHarmonyVersionSelectURL(name, repoURL), csTitle
				}
			}
		}
	}
	return "HarmonyOS-APPTMPL-Takeaway", harmonyVersionSelectURL, "HarmonyOS-APPTMPL-Takeaway"
}

func growWeeklyCloudPracticeDone() bool {
	gs, err := huawei.NewGrowSession()
	if err != nil {
		return false
	}
	tasks, err := gs.Tasks()
	if err != nil {
		return false
	}
	for _, t := range tasks {
		if t.TaskTag == huawei.TagHMWeeklyCase && t.Finished() {
			return true
		}
	}
	return false
}

// RunCloudPractice 完成「云端实践」：通过新版 /cloud/version-select 进入「体验版」DevSpace → 授权 → 等环境就绪并核验完成。
func RunCloudPractice(headless bool) (map[string]any, error) {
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

	// 1. 先动态选择最近 35 天未实践过的鸿蒙案例（避免同案例 30 天内重复实践不给分），
	// 进入 /cloud/version-select 自动点击「体验版」→「立即进入」
	selectedRepo, versionSelectURL, selectedTitle := pickCloudPracticeTarget()
	fmt.Printf("[cloud-practice] 选定鸿蒙实践案例: %s (%s)\n", selectedTitle, selectedRepo)
	enteredDevSpace := false
	if _, err := page.Goto(versionSelectURL, playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateDomcontentloaded,
		Timeout:   playwright.Float(60000),
	}); err == nil {
		page.WaitForTimeout(3000)
		// 选「体验版」（秒级启动、不耗核时）
		expCard := page.Locator(`.ver-card:has-text("体验版")`).First()
		if cnt, _ := expCard.Count(); cnt > 0 {
			_ = expCard.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(6000)})
			page.WaitForTimeout(500)
			enterBtn := page.Locator(`button:has-text("立即进入")`).First()
			if bc, _ := enterBtn.Count(); bc > 0 {
				_ = enterBtn.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(6000)})
				for i := 0; i < 15; i++ {
					page.WaitForTimeout(1000)
					if strings.Contains(page.URL(), "devstation.developer.huaweicloud.com") {
						enteredDevSpace = true
						break
					}
				}
			}
		}
	}
	// 兜底：若版本选择页结构变动未能自动跳转，直接打开最新体验版链接
	if !enteredDevSpace {
		if _, err := page.Goto(devSpaceExperienceFallback, playwright.PageGotoOptions{
			WaitUntil: playwright.WaitUntilStateDomcontentloaded,
			Timeout:   playwright.Float(90000),
		}); err != nil {
			return nil, fmt.Errorf("打开 DevSpace 失败: %v", err)
		}
	}
	page.WaitForTimeout(3000)

	// 点「同意」授权临时凭据。
	//
	// 这个弹窗是进入环境的必经步骤：不点，页面就一直停在
	// 「是否同意将您的临时访问凭据(AK/SK) 同步至 AI 开发者空间环境」，
	// 环境根本不会开始创建。
	agreed := false
	for _, label := range []string{"同意", "同意并继续"} {
		for _, sel := range []string{
			`button:has-text("%s")`,
			`.el-button:has-text("%s")`,
			`[class*="dialog"] button:has-text("%s")`,
			`[class*="modal"] button:has-text("%s")`,
		} {
			loc := page.Locator(fmt.Sprintf(sel, label))
			n, _ := loc.Count()
			if n == 0 {
				continue
			}
			if vis, _ := loc.First().IsVisible(); !vis {
				continue
			}
			if err := loc.First().Click(playwright.LocatorClickOptions{
				Timeout: playwright.Float(6000),
			}); err == nil {
				agreed = true
				break
			}
		}
		if agreed {
			break
		}
	}

	// 等环境就绪。
	// 判据：「环境准备中」消失，且出现「剩余核时」或「当前环境运行中」。
	//
	// 2026-11-23 实测（周常真实失败原因）：
	//   环境其实在正常创建，但 DevSpace 弹出了「版本有更新，建议升级」对话框，
	//   正文是「环境准备中，请勿关闭窗口...」+ 升级弹窗的「确认/取消」。
	//   这个弹窗不处理会一直盖住页面，等待循环只能看到「环境准备中」，
	//   最后误报成「环境 12 分钟未就绪」。
	//   所以每轮先尝试关掉「取消」/「稍后」/「关闭」，再判断状态。
	// 2. 等待容器与工作区 iframe 就绪（支持「同意」授权、升级弹窗关闭、未实名/报错秒停）
	ready := false
	deadline := time.Now().Add(5 * time.Minute)
	lastText := ""
	dismissedUpgrade := false
	loginRedirected := false
	needRealName := false
	templateError := ""
	growCredited := false
	for pollIdx := 0; time.Now().Before(deadline); pollIdx++ {
		if pollIdx > 0 {
			page.WaitForTimeout(4000)
		}
		curURL := page.URL()
		if isHuaweiLoginURL(curURL) {
			loginRedirected = true
			break
		}

		// 先读取页面与所有 iframe 文本：一旦发现「请完成实名认证」立刻早停，绝不傻等 5 分钟，也不误点关闭按钮
		allTxt := ""
		workspaceFrameReady := false
		for _, fr := range page.Frames() {
			t, ferr := fr.Locator("body").InnerText()
			if ferr != nil || strings.TrimSpace(t) == "" {
				continue
			}
			allTxt += "\n" + t
			if strings.Contains(t, "新建项目") || strings.Contains(t, "项目管理") ||
				strings.Contains(t, "进入开发环境") || strings.Contains(t, "CodeArts CLI") {
				workspaceFrameReady = true
			}
		}
		lastText = allTxt

		if detectRealNameAuthPrompt(allTxt) {
			needRealName = true
			fmt.Println("[cloud-practice] 检测到「请完成实名认证」弹窗，立即结束等待")
			break
		}

		// 明确报错时立刻早停，绝不傻等超时
		if strings.Contains(allTxt, "未找到AI开发者空间模板") || strings.Contains(allTxt, "模板不存在") || strings.Contains(allTxt, "连接错误") {
			templateError = "DevSpace 模板连接错误：" + clipRunes(strings.ReplaceAll(allTxt, "\n", " "), 100)
			break
		}
		if growWeeklyCloudPracticeDone() {
			ready = true
			growCredited = true
			break
		}
		if workspaceFrameReady {
			ready = true
			break
		}

		// 延迟出现的「同意」授权弹窗
		if !agreed {
			for _, label := range []string{"同意", "同意并继续"} {
				loc := page.Locator(fmt.Sprintf(`button:has-text("%s")`, label)).First()
				if vis, _ := loc.IsVisible(); vis {
					if err := loc.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(4000)}); err == nil {
						agreed = true
						time.Sleep(2 * time.Second)
						break
					}
				}
			}
		}
		// 处理升级弹窗
		if !dismissedUpgrade {
			for _, label := range []string{"取消", "稍后", "以后再说", "关闭"} {
				for _, sel := range []string{
					`[class*="dialog"] button:has-text("%s")`,
					`[class*="modal"] button:has-text("%s")`,
				} {
					loc := page.Locator(fmt.Sprintf(sel, label)).First()
					if vis, _ := loc.IsVisible(); !vis {
						continue
					}
					// 避免误点「新建项目」弹窗里的取消按钮
					if bTxt, _ := page.Locator("body").InnerText(); strings.Contains(bTxt, "新建项目") || detectRealNameAuthPrompt(bTxt) {
						continue
					}
					if err := loc.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(4000)}); err == nil {
						dismissedUpgrade = true
						time.Sleep(1500 * time.Millisecond)
						break
					}
				}
				if dismissedUpgrade {
					break
				}
			}
		}

		if strings.Contains(allTxt, "环境准备中") || strings.Contains(allTxt, "环境启动中") || strings.Contains(allTxt, "正在准备") {
			continue
		}
		if strings.Contains(allTxt, "剩余时长") || strings.Contains(allTxt, "剩余核时") || strings.Contains(allTxt, "当前环境运行中") {
			// 容器顶栏已出现，再等工作区 iframe 渲染完毕
			continue
		}
	}

	// 3. 2026-12 实测关键触发步：在工作区 iframe 内点击「新建项目 → 创建」（并视情况点「进入开发环境」），
	// 提交后约 10 秒华为云即自动上报并记账 +100（hm_weekly_case_experience = true）。
	createdProject := false
	enteredIDE := false
	if ready && !growCredited {
		tryClickCreateInFrame := func(fr playwright.Frame) bool {
			for _, lbl := range []string{"创建", "立即创建", "确定", "提交"} {
				btn := fr.Locator(fmt.Sprintf(`button:has-text("%s")`, lbl)).Last()
				if cnt, _ := btn.Count(); cnt > 0 {
					if vis, _ := btn.IsVisible(); !vis {
						continue
					}
					_ = btn.ScrollIntoViewIfNeeded()
					page.WaitForTimeout(300)
					if err := btn.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(6000)}); err == nil {
						fmt.Printf("[cloud-practice] 已在工作区点击「%s」创建实践项目\n", lbl)
						return true
					}
				}
			}
			return false
		}
		// 3a. 若弹窗已打开则直接点「创建」；若停在「项目管理」列表页则先点「新建项目」按钮再点「创建」
		for _, fr := range page.Frames() {
			txt, _ := fr.Locator("body").InnerText()
			if !strings.Contains(txt, "新建项目") && !strings.Contains(txt, "项目管理") {
				continue
			}
			if strings.Contains(txt, "新建项目") && tryClickCreateInFrame(fr) {
				createdProject = true
				break
			}
			newBtn := fr.Locator(`button:has-text("新建项目"), a:has-text("新建项目"), [role="button"]:has-text("新建项目")`).First()
			if cnt, _ := newBtn.Count(); cnt > 0 {
				if vis, _ := newBtn.IsVisible(); vis {
					if err := newBtn.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(6000)}); err == nil {
						fmt.Println("[cloud-practice] 已点击「新建项目」打开创建弹窗")
						page.WaitForTimeout(1500)
						if tryClickCreateInFrame(fr) {
							createdProject = true
							break
						}
					}
				}
			}
		}

		// 3b. 轮询成长中心确认记账（最长 60 秒），期间若出现「进入开发环境」则顺带点进去触发 CodeArts CLI 上报
		checkEnd := time.Now().Add(60 * time.Second)
		for time.Now().Before(checkEnd) {
			page.WaitForTimeout(5000)
			if growWeeklyCloudPracticeDone() {
				growCredited = true
				break
			}
			if !enteredIDE {
				for _, fr := range page.Frames() {
					btn := fr.Locator(`button:has-text("进入开发环境"), a:has-text("进入开发环境"), [role="button"]:has-text("进入开发环境")`).First()
					if cnt, _ := btn.Count(); cnt > 0 {
						if vis, _ := btn.IsVisible(); vis {
							if err := btn.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(6000)}); err == nil {
								enteredIDE = true
								fmt.Println("[cloud-practice] 已点击「进入开发环境」")
								break
							}
						}
					}
				}
			}
		}

		if !growCredited {
			_ = VisitGrowCenterToRefresh(page)
			page.WaitForTimeout(5000)
			if growWeeklyCloudPracticeDone() {
				growCredited = true
			}
		}
	}

	if (growCredited || createdProject) && selectedRepo != "" {
		hist := loadCloudPracticeHistory(cloudPracticeHistoryFile())
		hist.Practiced[selectedRepo] = time.Now().Format(time.RFC3339)
		saveCloudPracticeHistory(cloudPracticeHistoryFile(), hist)
	}

	projectComplete := growCredited
	msg := "环境未在 5 分钟内就绪（DevSpace 侧较慢，可稍后重试）"
	if needRealName {
		msg = realNameAuthErrorMsg
	} else if templateError != "" {
		msg = templateError
	} else if loginRedirected {
		msg = "DevSpace 跳转到了登录页（SSO 会话未同步，可先保活或重登后重试）"
	} else if ready && projectComplete {
		msg = "DevSpace 体验环境已创建项目并完成核验 (+100)"
	} else if ready && (createdProject || enteredIDE) {
		msg = "已在 DevSpace 创建项目并进入开发环境，等待华为云异步同步积分"
	} else if ready {
		msg = "DevSpace 环境已就绪，但未检测到新建项目按钮或同步延迟（可稍后重试）"
	}

	if ready {
		fmt.Println("[cloud-practice] 访问华为云成长中心触发状态刷新")
		if err := VisitGrowCenterToRefresh(page); err != nil {
			fmt.Printf("[cloud-practice] 警告：状态刷新失败: %v\n", err)
		} else {
			fmt.Println("[cloud-practice] ✓ 状态刷新完成")
		}
	}

	out := map[string]any{
		"ok":                ready && projectComplete,
		"pending_sync":      ready && !projectComplete && (createdProject || enteredIDE),
		"need_realname":     needRealName,
		"need_manual":       needRealName,
		"repo_name":         selectedRepo,
		"case_title":        selectedTitle,
		"agreed":            agreed,
		"env_ready":         ready,
		"created_project":   createdProject,
		"entered_ide":       enteredIDE,
		"project_complete":  projectComplete,
		"dismissed_upgrade": dismissedUpgrade,
		"final_url":         page.URL(),
		"msg":               msg,
	}
	if !ready && lastText != "" {
		out["page_hint"] = clipRunes(lastText, 300)
	}
	return out, nil
}

// clipRunes 按 rune 截断，避免中文被截成半个字。
func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
