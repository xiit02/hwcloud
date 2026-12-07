package task

import (
	"fmt"
	"math/rand"
	"time"

	"github.com/playwright-community/playwright-go"
)

// VisitGrowCenterToRefresh 访问华为云成长中心页面触发状态刷新
//
// 很多任务完成后，华为云不会立即更新状态，需要访问成长中心页面
// 让前端的状态检查脚本执行，才能触发状态同步。
func VisitGrowCenterToRefresh(page playwright.Page) error {
	growCenterURL := "https://developer.huaweicloud.com/grow/task"

	fmt.Println("[refresh] 访问成长中心触发状态刷新")

	if _, err := page.Goto(growCenterURL, playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateDomcontentloaded,
		Timeout:   playwright.Float(60000),
	}); err != nil {
		return fmt.Errorf("访问成长中心失败: %w", err)
	}

	// 停留15秒让页面完全加载并触发状态检查
	page.WaitForTimeout(15000)

	// 滚动页面确保所有任务卡片都加载
	page.Evaluate(`() => {
		window.scrollTo({
			top: document.body.scrollHeight,
			behavior: 'smooth'
		});
	}`)

	page.WaitForTimeout(5000)

	fmt.Println("[refresh] 状态刷新完成")
	return nil
}

// SimulateHumanBrowsing 模拟真实用户的浏览行为
//
// 在页面上停留指定时间，期间进行滚动、移动鼠标等操作，
// 让华为云的行为追踪脚本认为这是真实用户。
func SimulateHumanBrowsing(page playwright.Page, durationSeconds int) {
	fmt.Printf("[browse] 模拟真实浏览 %d 秒\n", durationSeconds)

	segments := durationSeconds / 15 // 每15秒一个动作
	if segments == 0 {
		segments = 1
	}

	for i := 0; i < segments; i++ {
		time.Sleep(15 * time.Second)

		// 随机滚动
		scrollAmount := 200 + rand.Intn(300)
		page.Evaluate(fmt.Sprintf(`() => {
			window.scrollBy({
				top: %d,
				behavior: 'smooth'
			});
		}`, scrollAmount))

		// 随机移动鼠标
		x := float64(100 + rand.Intn(800))
		y := float64(100 + rand.Intn(600))
		page.Mouse().Move(x, y)

		if i < segments-1 {
			fmt.Printf("[browse] 浏览进度: %d/%d 秒\n", (i+1)*15, durationSeconds)
		}
	}

	// 剩余时间
	remainingTime := durationSeconds - (segments * 15)
	if remainingTime > 0 {
		time.Sleep(time.Duration(remainingTime) * time.Second)
	}

	fmt.Println("[browse] 浏览行为模拟完成")
}

// WaitForElementWithRetry 等待元素出现，支持重试
func WaitForElementWithRetry(page playwright.Page, selector string, timeoutMs int, maxRetries int) (playwright.Locator, error) {
	for i := 0; i < maxRetries; i++ {
		loc := page.Locator(selector)
		if err := loc.WaitFor(playwright.LocatorWaitForOptions{
			State:   playwright.WaitForSelectorStateVisible,
			Timeout: playwright.Float(float64(timeoutMs)),
		}); err == nil {
			return loc, nil
		}

		if i < maxRetries-1 {
			fmt.Printf("[retry] 等待元素 %s 失败，重试 %d/%d\n", selector, i+1, maxRetries)
			time.Sleep(time.Duration(2+rand.Intn(3)) * time.Second)
		}
	}

	return nil, fmt.Errorf("元素 %s 在 %d 次重试后仍未出现", selector, maxRetries)
}

// ClickElementWithRetry 点击元素，支持重试
func ClickElementWithRetry(page playwright.Page, selectors []string, maxRetries int) (bool, string, error) {
	for i := 0; i < maxRetries; i++ {
		for _, selector := range selectors {
			loc := page.Locator(selector)
			count, _ := loc.Count()
			if count == 0 {
				continue
			}

			first := loc.First()
			if visible, _ := first.IsVisible(); !visible {
				continue
			}

			if err := first.Click(playwright.LocatorClickOptions{
				Timeout: playwright.Float(5000),
			}); err == nil {
				text, _ := first.InnerText()
				return true, text, nil
			}
		}

		if i < maxRetries-1 {
			fmt.Printf("[retry] 点击失败，重试 %d/%d\n", i+1, maxRetries)
			time.Sleep(time.Duration(2+rand.Intn(3)) * time.Second)
		}
	}

	return false, "", fmt.Errorf("无法点击任何匹配的元素")
}

// RandomDelay 随机延迟，模拟人类操作
func RandomDelay(minSeconds, maxSeconds int) {
	delay := minSeconds + rand.Intn(maxSeconds-minSeconds+1)
	fmt.Printf("[delay] 随机等待 %d 秒\n", delay)
	time.Sleep(time.Duration(delay) * time.Second)
}
