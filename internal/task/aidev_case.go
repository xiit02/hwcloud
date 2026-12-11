package task

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"cloudgrow/internal/huawei"
)

// Use the site's own session bootstrap: it stores the access/refresh token that
// the page's analytics code requires. A bare POST does not update that state.
const aidevEnsurePageSessionJS = `async () => {
 try {
  const entry = document.querySelector('script[type="module"][src]');
  if (!entry) return {ok:false, reason:'未找到官网页面入口'};
  const src = new URL(entry.src, location.href);
  if (src.origin !== location.origin) return {ok:false, reason:'官网入口来源异常'};
  const app = await import(src.href);
  if (typeof app.e !== 'function' || typeof app.h !== 'function')
    return {ok:false, reason:'官网会话接口已变化，请更新程序'};
  await app.e();
  const ok = app.h() === true && !!localStorage.getItem('practicehub.access_token');
  const status = typeof app.l === 'function' ? app.l() : {};
  return {ok, reason:ok ? '' : (status.reason || '官网未能建立登录会话')};
 } catch(e) { return {ok:false, reason:e.message || '官网会话建立失败'}; }
}`

func aidevCaseResponseKind(rawURL, method, caseID string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() != "aidevbp.developer.huaweicloud.com" || method != "POST" {
		return ""
	}
	if u.Path == "/api/v1/analytics/practice-starts" {
		return "analytics"
	}
	if u.Path == "/api/v1/practices/"+caseID+"/start" {
		return "start"
	}
	return ""
}

func aidevCaseCompleted(tasks []huawei.GrowTask) (bool, error) {
	for _, t := range tasks {
		if t.TaskTag == huawei.TagAIDevDailyCaseView {
			return t.Finished(), nil
		}
	}
	return false, fmt.Errorf("成长中心未返回AI云原生每日案例任务")
}

func aidevHTTPLabel(status int) string {
	if status == 0 {
		return "未收到响应"
	}
	return fmt.Sprintf("HTTP %d", status)
}

func aidevAcceptedResponse(status int, body []byte) bool {
	// A 2xx HTML error page is not an accepted JSON analytics response.
	if status < 200 || status >= 300 {
		return false
	}
	var response struct {
		Code json.RawMessage `json:"code"`
	}
	if json.Unmarshal(body, &response) != nil || len(response.Code) == 0 {
		return false
	}
	code := strings.Trim(string(response.Code), "\"")
	return code == "OK" || code == "0"
}
