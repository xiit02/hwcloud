package task

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"cloudgrow/internal/fsutil"
	"cloudgrow/internal/huawei"
)

type codeArtsBalanceCache struct {
	Points float64   `json:"points"`
	At     time.Time `json:"at"`
}

func validCodeArtsPoints(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0
}

func CachedCodeArtsBalance(stateDir string) (float64, time.Time, bool) {
	data, err := os.ReadFile(filepath.Join(stateDir, "codearts_balance.json"))
	if err != nil {
		return 0, time.Time{}, false
	}
	var cache struct {
		Points *float64  `json:"points"`
		At     time.Time `json:"at"`
	}
	if json.Unmarshal(data, &cache) != nil || cache.Points == nil || !validCodeArtsPoints(*cache.Points) || cache.At.IsZero() {
		return 0, time.Time{}, false
	}
	return *cache.Points, cache.At, true
}

func RefreshCodeArtsBalance(sess *huawei.Session) (float64, error) {
	if sess == nil || sess.CookieFile == "" {
		return 0, fmt.Errorf("缺少华为云账号会话")
	}
	client, err := newCodeArtsBrowserClient(sess)
	if err != nil {
		return 0, err
	}
	defer client.close()
	return client.refreshBalance(filepath.Dir(sess.CookieFile))
}

func (c *codeArtsClient) refreshBalance(stateDir string) (float64, error) {
	var overview struct {
		Total *struct {
			Claimed  *float64 `json:"totalClaimed"`
			Consumed *float64 `json:"totalConsumed"`
			Expired  *float64 `json:"totalExpired"`
		} `json:"total"`
	}
	if err := c.call(http.MethodGet, codeArtsOps+"/credit/overview", nil, &overview); err != nil {
		return 0, err
	}
	if overview.Total == nil || overview.Total.Claimed == nil || overview.Total.Consumed == nil || overview.Total.Expired == nil {
		return 0, fmt.Errorf("码道活动积分总览缺少领取、消耗或过期额度")
	}
	total := overview.Total
	if !validCodeArtsPoints(*total.Claimed) || !validCodeArtsPoints(*total.Consumed) || !validCodeArtsPoints(*total.Expired) {
		return 0, fmt.Errorf("码道活动积分额度无效")
	}
	remaining := math.Max(*total.Claimed-*total.Consumed-*total.Expired, 0)
	if !validCodeArtsPoints(remaining) {
		return 0, fmt.Errorf("码道积分余额不是有效数值")
	}
	data, err := json.Marshal(codeArtsBalanceCache{Points: remaining, At: time.Now()})
	if err != nil {
		return 0, err
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(stateDir, "codearts_balance.json"), data, 0o600); err != nil {
		return 0, fmt.Errorf("保存码道积分缓存失败: %w", err)
	}
	return remaining, nil
}
