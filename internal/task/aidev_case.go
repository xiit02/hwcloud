package task

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"cloudgrow/internal/huawei"
)

// aidevRelaxTimeoutInitJS raises short frontend AbortSignal.timeout budgets
// (aidevbp hardcodes 10s for /practices & /analytics/practice-starts and 20s
// for /eui-session, while Huawei's backend frequently takes 20-30s to reply).
const aidevRelaxTimeoutInitJS = `(() => {
 try {
  if (typeof AbortSignal !== 'undefined' && typeof AbortSignal.timeout === 'function') {
   const origTimeout = AbortSignal.timeout.bind(AbortSignal);
   AbortSignal.timeout = function(ms) {
    const n = Number(ms);
    if (Number.isFinite(n) && n > 0 && n < 50000) {
     return origTimeout(50000);
    }
    return origTimeout(ms);
   };
  }
 } catch (e) {}
})();`

const aidevEnsurePageSessionJS = `async (forceReset) => {
 try {
  const hasToken = () => !!localStorage.getItem('practicehub.access_token');
  const entry = document.querySelector('script[type="module"][src]');
  if (!entry) {
   if (hasToken()) return {ok:true, reason:''};
   return {ok:false, reason:'未找到官网页面入口'};
  }
  const src = new URL(entry.src, location.href);
  if (src.origin !== location.origin) return {ok:false, reason:'官网入口来源异常'};
  const app = await import(src.href);
  if (typeof app.e !== 'function' || typeof app.h !== 'function') {
   if (hasToken()) return {ok:true, reason:''};
   return {ok:false, reason:'官网会话接口已变化，请更新程序'};
  }
  if (!forceReset && app.h() === true && hasToken()) {
   return {ok:true, reason:''};
  }
  if (forceReset) {
   localStorage.removeItem('practicehub.access_token');
  }
  await app.e();
  const ok = app.h() === true && hasToken();
  const status = typeof app.l === 'function' ? app.l() : {};
  return {ok, reason:ok ? '' : (status.reason || '官网未能建立登录会话')};
 } catch(e) { return {ok:false, reason:e.message || '官网会话建立失败'}; }
}`

const aidevDismissDialogJS = `() => {
 const selectors = [
  'button[aria-label="Close this dialog"]',
  '.el-dialog__headerbtn',
  '.el-message-box__headerbtn',
  '[role="dialog"] button[aria-label*="Close"]',
  '[role="dialog"] button[aria-label*="关闭"]',
 ];
 for (const sel of selectors) {
  for (const btn of document.querySelectorAll(sel)) {
   const r = btn.getBoundingClientRect();
   if (r.width > 0 && r.height > 0 && !btn.disabled) {
    btn.click();
    return true;
   }
  }
 }
 return false;
}`

type aidevPracticeCandidate struct {
	ID    string
	Title string
}

func aidevPickCandidatesFromJSON(raw []byte, limit int) []aidevPracticeCandidate {
	if limit <= 0 {
		limit = 1
	}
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
	if json.Unmarshal(raw, &resp) != nil {
		return nil
	}
	seen := make(map[string]struct{}, limit)
	out := make([]aidevPracticeCandidate, 0, limit)
	appendItem := func(id, title string) {
		id = strings.TrimSpace(id)
		if id == "" || len(out) >= limit {
			return
		}
		if _, dup := seen[id]; dup {
			return
		}
		seen[id] = struct{}{}
		out = append(out, aidevPracticeCandidate{ID: id, Title: strings.TrimSpace(title)})
	}
	for _, it := range resp.Data.Items {
		if it.StartButtonEnabled && (it.Status == "" || it.Status == "published") {
			appendItem(it.ID, it.Title)
		}
	}
	for _, it := range resp.Data.Items {
		appendItem(it.ID, it.Title)
	}
	return out
}

func aidevShouldRetryAnalytics(accepted bool, status int, failure string) bool {
	if accepted {
		return false
	}
	if failure != "" {
		return true
	}
	return status == 0 || status == http.StatusUnauthorized || status == http.StatusForbidden || status >= 500
}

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

func aidevRequestHTTPLabel(status int, requested bool) string {
	if status == 0 && !requested {
		return "未触发"
	}
	return aidevHTTPLabel(status)
}

func aidevRequestFailureLabel(failure string) string {
	for _, code := range []string{"ERR_ABORTED", "ERR_TIMED_OUT", "ERR_CONNECTION_TIMED_OUT", "ERR_CONNECTION_RESET", "ERR_CONNECTION_CLOSED", "ERR_NAME_NOT_RESOLVED", "ERR_INTERNET_DISCONNECTED", "ERR_FAILED"} {
		if failure == "net::"+code {
			if code == "ERR_ABORTED" {
				return "请求已取消或超时（ERR_ABORTED）"
			}
			return "请求失败（" + code + "）"
		}
	}
	return "请求失败"
}

func aidevRequestResultLabel(status int, requested bool, failure string) string {
	if status == 0 && failure != "" {
		return failure
	}
	return aidevRequestHTTPLabel(status, requested)
}

var aidevErrorCodePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

func aidevSafeErrorCode(status int, body []byte) string {
	if status != http.StatusUnauthorized && status != http.StatusForbidden {
		return ""
	}
	var response struct {
		Code          json.RawMessage `json:"code"`
		ErrorCode     json.RawMessage `json:"error_code"`
		ErrorCodeName json.RawMessage `json:"error_code_name"`
	}
	if json.Unmarshal(body, &response) != nil {
		return ""
	}
	for _, raw := range []json.RawMessage{response.ErrorCodeName, response.ErrorCode, response.Code} {
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		var code string
		if raw[0] == '"' {
			if json.Unmarshal(raw, &code) != nil {
				continue
			}
		} else {
			code = string(raw)
		}
		if aidevErrorCodePattern.MatchString(code) {
			return code
		}
	}
	return ""
}

func aidevAcceptedResponse(status int, body []byte) bool {
	if status < 200 || status >= 300 {
		return false
	}
	var response struct {
		Code json.RawMessage `json:"code"`
	}
	if json.Unmarshal(body, &response) != nil || len(response.Code) == 0 {
		return false
	}
	code := strings.Trim(string(response.Code), `"`)
	return code == "OK" || code == "0"
}
