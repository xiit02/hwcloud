package task

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"cloudgrow/internal/huawei"
)

const (
	CodeArtsDailySign = "codearts_daily_sign"
	codeArtsOrigin    = "https://codearts.huaweicloud.com"
	codeArtsPortal    = codeArtsOrigin + "/portal"
	codeArtsOps       = "/promptcenter/v1/ops"
)

type codeArtsCampaign struct {
	ID        int64   `json:"campaignId"`
	Title     string  `json:"title"`
	Type      string  `json:"type"`
	Amount    float64 `json:"benefitAmount"`
	Unit      string  `json:"benefitUnit"`
	Claimable bool    `json:"claimable"`
	Status    string  `json:"status"`
	Extra     struct {
		TriggerEvent string `json:"triggerEvent"`
		TriggerMode  string `json:"triggerMode"`
	} `json:"extra"`
}

var errCodeArtsSession = errors.New("码道会话未就绪")

type codeArtsClient struct {
	client      *http.Client
	ua          string
	browserCall func(string, string, any, any) error
	close       func()
}

func newCodeArtsClient(sess *huawei.Session) (*codeArtsClient, error) {
	if sess == nil || sess.HTTPClient() == nil {
		return nil, fmt.Errorf("缺少华为云会话，请先登录华为云账号")
	}
	if sess.CookieHeaderForURL(codeArtsPortal) == "" {
		return nil, errCodeArtsSession
	}
	client := *sess.HTTPClient()
	client.Timeout = 25 * time.Second
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 8 {
			return fmt.Errorf("码道登录跳转过多，请先在官网完成登录")
		}
		if req.URL.Scheme != "https" || req.URL.Port() != "" {
			return fmt.Errorf("码道登录跳转地址不受支持")
		}
		switch req.URL.Hostname() {
		case "codearts.huaweicloud.com", "auth.huaweicloud.com", "account.huaweicloud.com":
			return nil
		default:
			return fmt.Errorf("码道登录跳转到了其他站点，请先在官网完成登录")
		}
	}
	c := &codeArtsClient{client: &client, ua: sess.UserAgent()}
	req, err := http.NewRequest(http.MethodGet, codeArtsPortal, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.ua)
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w：建立登录会话失败", errCodeArtsSession)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK || resp.Request.URL.Hostname() != "codearts.huaweicloud.com" {
		return nil, fmt.Errorf("%w：首次使用需在码道官网完成开通及协议确认", errCodeArtsSession)
	}
	return c, nil
}

func (c *codeArtsClient) call(method, path string, payload any, result any) error {
	if c.browserCall != nil {
		return c.browserCall(method, path, payload, result)
	}
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, codeArtsPortal+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", c.ua)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", codeArtsPortal+"/")
	req.Header.Set("Origin", codeArtsOrigin)
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Language", "zh-cn")
	req.Header.Set("X-Language", "zh-cn")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.client.Jar != nil {
		for _, ck := range c.client.Jar.Cookies(req.URL) {
			if ck.Name == "devclouddevuibjtcftk" {
				value, decodeErr := url.PathUnescape(ck.Value)
				if decodeErr != nil {
					return fmt.Errorf("码道会话令牌格式异常，请重新登录码道官网")
				}
				req.Header.Set("Cftk", value)
				break
			}
		}
	}
	client := *c.client
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("码道接口请求失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode/100 == 3 || resp.Header.Get("HW-AJAX-REDIRECT") != "" {
		return fmt.Errorf("%w：登录已过期或权限不足", errCodeArtsSession)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("码道接口返回 HTTP %d", resp.StatusCode)
	}
	var envelope struct {
		Code *int            `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&envelope); err != nil {
		return fmt.Errorf("%w：码道未返回有效接口数据", errCodeArtsSession)
	}
	if envelope.Code == nil {
		return fmt.Errorf("码道接口响应缺少业务状态，无法确认结果")
	}
	if *envelope.Code != 0 {
		return fmt.Errorf("码道接口未成功（业务码 %d）", *envelope.Code)
	}
	if result == nil {
		return nil
	}
	if len(envelope.Data) == 0 || string(envelope.Data) == "null" {
		return fmt.Errorf("码道接口响应缺少结果，无法确认状态")
	}
	if err := json.Unmarshal(envelope.Data, result); err != nil {
		return fmt.Errorf("码道接口结果格式无法识别")
	}
	return nil
}

func (c *codeArtsClient) dailyCampaigns() ([]codeArtsCampaign, error) {
	var delivery struct {
		Items []codeArtsCampaign `json:"items"`
	}
	if err := c.call(http.MethodGet, codeArtsOps+"/delivery?channel=PORTAL", nil, &delivery); err != nil {
		return nil, err
	}
	var campaigns []codeArtsCampaign
	for _, item := range delivery.Items {
		dailyLogin := item.Type == "USER_LOGIN" && item.Extra.TriggerEvent == "user.login" && item.Extra.TriggerMode == "MANUAL_CLAIM" && (strings.Contains(item.Title, "每日") || strings.Contains(strings.ToLower(item.Title), "daily"))
		if item.Unit == "CREDIT" && (item.Type == "DAILY_CLAIM" || dailyLogin) {
			campaigns = append(campaigns, item)
		}
	}
	return campaigns, nil
}

func codeArtsClaimed(status string) bool {
	return status == "CLAIMED" || status == "CONFIRMED" || status == "CONSUMED"
}

func codeArtsRequestKey() (string, error) {
	var key [16]byte
	if _, err := rand.Read(key[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(key[:]), nil
}

func RunCodeArtsSign(sess *huawei.Session) (map[string]any, error) {
	out := map[string]any{"ok": false, "done": false, "url": codeArtsPortal, "point_system": "codearts"}
	c, err := newCodeArtsClient(sess)
	var campaigns []codeArtsCampaign
	if err == nil {
		campaigns, err = c.dailyCampaigns()
		if err == nil {
			u, _ := url.Parse(codeArtsPortal)
			hasToken := false
			if c.client.Jar != nil {
				for _, ck := range c.client.Jar.Cookies(u) {
					if ck.Name == "devclouddevuibjtcftk" && ck.Value != "" {
						hasToken = true
						break
					}
				}
			}
			if !hasToken {
				err = errCodeArtsSession
			}
		}
	}
	if errors.Is(err, errCodeArtsSession) {
		c, err = newCodeArtsBrowserClient(sess)
		if err == nil {
			defer c.close()
			campaigns, err = c.dailyCampaigns()
		}
	}
	if err != nil {
		return out, err
	}
	defer func() {
		if _, balanceErr := c.refreshBalance(filepath.Dir(sess.CookieFile)); balanceErr != nil {
			out["balance_error"] = balanceErr.Error()
			out["msg"] = fmt.Sprint(out["msg"]) + "；余额未更新：" + balanceErr.Error()
		}
	}()
	if len(campaigns) == 0 {
		out["msg"] = "当前账号暂无可用的码道每日签到活动，请在码道官网查看活动及套餐资格"
		return out, nil
	}
	needsEligibility := false
	for _, item := range campaigns {
		if !codeArtsClaimed(item.Status) && !item.Claimable {
			needsEligibility = true
		}
	}
	if needsEligibility {
		key, keyErr := codeArtsRequestKey()
		if keyErr != nil {
			return out, keyErr
		}
		if err := c.call(http.MethodPost, codeArtsOps+"/events/trigger", map[string]any{
			"triggerEvent": "user.login", "idempotentKey": key, "channel": "PORTAL",
		}, nil); err != nil {
			return out, err
		}
		campaigns, err = c.dailyCampaigns()
		if err != nil {
			return out, err
		}
		if len(campaigns) == 0 {
			return out, fmt.Errorf("刷新后未找到码道每日活动，无法确认领取资格")
		}
	}
	results := make([]map[string]any, 0, len(campaigns))
	allDone, allAlready := true, true
	for _, item := range campaigns {
		entry := map[string]any{"campaign_id": item.ID, "title": item.Title, "amount": item.Amount, "unit": item.Unit}
		if codeArtsClaimed(item.Status) {
			entry["ok"], entry["already"], entry["msg"] = true, true, "今日已领取"
			results = append(results, entry)
			continue
		}
		allAlready = false
		if !item.Claimable || item.ID <= 0 {
			entry["ok"], entry["msg"] = false, "当前不满足领取条件，请在码道官网查看活动资格"
			allDone = false
			results = append(results, entry)
			continue
		}
		key, keyErr := codeArtsRequestKey()
		if keyErr != nil {
			return out, keyErr
		}
		var claimed struct {
			Status string `json:"status"`
		}
		err := c.call(http.MethodPost, codeArtsOps+"/claim", map[string]any{
			"campaignId": item.ID, "channel": "PORTAL", "idempotentKey": key,
		}, &claimed)
		if err != nil {
			entry["ok"], entry["msg"] = false, err.Error()
			allDone = false
		} else if claimed.Status == "CLAIMED" {
			entry["ok"], entry["msg"] = true, fmt.Sprintf("已领取码道积分（活动额度 %g）", item.Amount)
		} else {
			entry["ok"], entry["msg"] = false, "官方未确认领取成功，请在码道官网核对后重试"
			allDone = false
		}
		results = append(results, entry)
	}
	out["ok"], out["done"], out["already"], out["campaigns"] = allDone, allDone, allAlready, results
	if allAlready {
		out["msg"] = "码道每日签到：今日已领取"
	} else if allDone {
		out["msg"] = "码道每日签到领取成功（码道积分，与成长中心积分独立）"
	} else {
		var reasons []string
		for _, entry := range results {
			if entry["ok"] == false {
				reasons = append(reasons, fmt.Sprint(entry["title"])+"："+fmt.Sprint(entry["msg"]))
			}
		}
		out["msg"] = strings.Join(reasons, "；")
	}
	return out, nil
}
