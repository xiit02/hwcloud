package web

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cloudgrow/internal/config"
)

type notifyMock func(*http.Request) (*http.Response, error)

type beanFixture struct {
	value int
	err   error
}

func (b beanFixture) BeansE() (int, error) { return b.value, b.err }
func (b beanFixture) Points() (int, error) { return b.value, b.err }

func (f notifyMock) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTaskNotificationSummary(t *testing.T) {
	summary := buildTaskNotificationSummary(map[string]any{"steps": []map[string]any{
		{"name": "签到", "ok": true},
		{"name": "Star", "ok": true, "pending_sync": true, "msg": "等待平台同步"},
		{"name": "AI 案例", "ok": false, "msg": "上报 HTTP 401"},
		{"name": "关闭项", "ok": true, "disabled": true},
	}})
	if summary.Total != 3 || summary.Done != 1 || summary.Pending != 1 || summary.Failed != 1 || summary.statusLabel() != "部分失败" {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	content, _ := buildTaskNotificationContent(&jobNotify{Account: "fixture", Elapsed: time.Second, Result: map[string]any{"steps": []map[string]any{
		{"name": "签到", "ok": true},
		{"name": "Star", "ok": true, "pending_sync": true, "msg": "等待平台同步"},
		{"name": "AI 案例", "ok": false, "msg": "上报 HTTP 401"},
	}}}, []beanLine{{AccountID: "fixture", Label: "fixture", Beans: 100, OK: true}}, 100, true)
	for _, expected := range []string{"完成 1 · 待同步 1 · 失败 1", "成长中心积分：100", "码道活动积分：未知", "待同步不代表平台已确认完成"} {
		if !strings.Contains(content, expected) {
			t.Fatalf("summary content missing %q: %s", expected, content)
		}
	}
}

func TestNotificationRegression(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HWCLOUD_HOME", home)
	// 隔离持久积分缓存：beansForNotify 现查失败时会回读 points_cache.json，
	// 不清掉的话别的测试（或真实 HWCLOUD_HOME）留下的缓存会泄进断言。
	resetPointsCache := func() {
		pointsCacheMu.Lock()
		pointsCache = nil
		lastDiskRead = time.Time{}
		lastDiskMtime = time.Time{}
		pointsCacheMu.Unlock()
	}
	pointsCachePathOverride = filepath.Join(t.TempDir(), "points_cache.json")
	t.Cleanup(func() { pointsCachePathOverride = "" })
	resetPointsCache()
	t.Cleanup(resetPointsCache)
	for _, id := range []string{"fake-a", "fake-b"} {
		dir := filepath.Join(home, "accounts", id)
		os.MkdirAll(filepath.Join(dir, "state"), 0700)
		os.WriteFile(filepath.Join(dir, "account.json"), []byte(`{"id":"`+id+`"}`), 0600)
		// Invalid fixture prevents any real Huawei HTTP request.
		os.WriteFile(filepath.Join(dir, "state", "cookies.json"), []byte(`invalid-fixture`), 0600)
	}
	s, err := NewServer("")
	if err != nil {
		t.Fatal(err)
	}
	s.probeCache["fake-a"] = probeSnapshot{Beans: 99999, At: time.Now()}
	cfg := defaultPushPlusConfig()
	cfg.Token = "FAKE_TEST_ONLY"
	pushCfg = cfg
	defer func() { pushCfg = nil }()
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	var messages []PushPlusPayload
	oldSession := newNotifySession
	defer func() { newNotifySession = oldSession }()
	oldGrowSession := newGrowNotifySession
	defer func() { newGrowNotifySession = oldGrowSession }()
	queried := map[string]int{}
	// 新站取积分是首选路径；测试里让它全部失败，从而回落到旧会话 fixture。
	newGrowNotifySession = func(dir string) (growNotifySession, error) {
		return beanFixture{err: fmt.Errorf("mock grow offline")}, nil
	}
	newNotifySession = func(dir string) (notifyBeanSession, error) {
		id := filepath.Base(filepath.Dir(dir))
		queried[id]++
		if id == "fake-a" {
			return beanFixture{value: 123}, nil
		}
		return beanFixture{err: fmt.Errorf("mock offline")}, nil
	}
	http.DefaultTransport = notifyMock(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "www.pushplus.plus" {
			t.Fatal("unexpected outbound request")
		}
		var p PushPlusPayload
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			t.Fatal(err)
		}
		messages = append(messages, p)
		time.Sleep(25 * time.Millisecond)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"code":200,"data":"mock-id"}`)), Header: make(http.Header)}, nil
	})
	for _, tc := range []struct {
		name       string
		result     map[string]any
		done, fail bool
		want       int
		status     string
	}{
		{"daily", map[string]any{"ok": true}, true, true, 1, "成功"},
		{"weekly", map[string]any{"ok": false}, false, true, 1, "失败"},
		{"daily", map[string]any{"ok": false}, true, false, 0, ""},
		{"daily", map[string]any{"ok": true}, false, false, 0, ""},
		{"keepalive", map[string]any{"ok": true}, true, true, 0, ""},
		{"tasks", map[string]any{"ok": true}, true, true, 0, ""},
	} {
		messages = nil
		cfg.Events.TaskDone = tc.done
		cfg.Events.TaskFail = tc.fail
		s.notifyJobDone(&jobNotify{Name: tc.name, Label: tc.name, Account: "all", Result: tc.result})
		if len(messages) != tc.want {
			t.Fatalf("%s messages=%d want=%d", tc.name, len(messages), tc.want)
		}
		if tc.want > 0 && (!strings.Contains(messages[0].Content, tc.status) || !strings.Contains(messages[0].Content, "fake-b：成长中心 未知") || !strings.Contains(messages[0].Content, "fake-a：成长中心 123") || !strings.Contains(messages[0].Content, "已知部分 123（含未知账号）") || strings.Contains(messages[0].Content, "99999")) {
			t.Fatalf("wrong status or stale balance: name=%s status=%q content=%q", tc.name, tc.status, messages[0].Content)
		}
	}
	if queried["fake-a"] != 2 || queried["fake-b"] != 2 {
		t.Fatalf("fresh per-account queries=%v", queried)
	}
	// Full success reports the actual sum once.
	// 注意：新站是首选取分路径，全部成功场景也要把新站 fixture 一起换成有效值。
	newGrowNotifySession = func(dir string) (growNotifySession, error) {
		if filepath.Base(filepath.Dir(dir)) == "fake-a" {
			return beanFixture{value: 123}, nil
		}
		return beanFixture{value: 77}, nil
	}
	newNotifySession = func(dir string) (notifyBeanSession, error) {
		if filepath.Base(filepath.Dir(dir)) == "fake-a" {
			return beanFixture{value: 123}, nil
		}
		return beanFixture{value: 77}, nil
	}
	messages = nil
	cfg.Events.TaskDone = true
	s.notifyJobDone(&jobNotify{Name: "daily", Label: "daily", Account: "all", Result: map[string]any{"ok": true}})
	if len(messages) != 1 || !strings.Contains(messages[0].Content, "合计：200") || !strings.Contains(messages[0].Content, "fake-b：成长中心 77") {
		t.Fatal("wrong full sum")
	}
	// Explicit all-false events must survive disk loading.
	os.MkdirAll(filepath.Join(config.Root(), "state"), 0700)
	os.WriteFile(pushPlusConfigPath(), []byte(`{"enabled":true,"token":"FAKE_TEST_ONLY","events":{"task_done":false,"task_fail":false,"login_expired":false}}`), 0600)
	if loaded := loadPushPlusConfig(); loaded.Events.TaskDone || loaded.Events.TaskFail || loaded.Events.LoginExpired {
		t.Fatal("explicit false overwritten")
	}
	pushCfg = loadPushPlusConfig()
	messages = nil
	s.notifyJobDone(&jobNotify{Name: "daily", Result: map[string]any{"ok": true}})
	if len(messages) != 0 {
		t.Fatal("persisted all-false sent notification")
	}
	pushCfg = cfg
	cfg.Enabled = false
	s.notifyJobDone(&jobNotify{Name: "weekly", Result: map[string]any{"ok": true}})
	if len(messages) != 0 {
		t.Fatal("disabled notification sent")
	}
	cfg.Enabled = true
	// Errors must never echo platform bodies/messages, including reflected credentials.
	http.DefaultTransport = notifyMock(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader(`{"code":400,"msg":"FAKE_TEST_ONLY"}`)), Header: make(http.Header)}, nil
	})
	if err := sendPushPlus(cfg.Token, "test", "test", ""); err == nil || strings.Contains(err.Error(), cfg.Token) {
		t.Fatal("unsafe platform error")
	}
	http.DefaultTransport = notifyMock(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 502, Body: io.NopCloser(strings.NewReader("FAKE_TEST_ONLY invalid JSON")), Header: make(http.Header)}, nil
	})
	if err := sendPushPlus(cfg.Token, "test", "test", ""); err == nil || strings.Contains(err.Error(), cfg.Token) {
		t.Fatal("unsafe JSON error")
	}
}

func TestBarkKeyOnlySeparationAndMigration(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLOUDGROW_HOME", home)
	pushCfgMu.Lock()
	pushCfg = nil
	pushCfgMu.Unlock()
	t.Cleanup(func() {
		pushCfgMu.Lock()
		pushCfg = nil
		pushCfgMu.Unlock()
	})

	// 1. Legacy single-token Bark URL migrates cleanly into separated Bark key view.
	os.MkdirAll(filepath.Join(home, "state"), 0o700)
	os.WriteFile(pushPlusConfigPath(), []byte(`{"enabled":true,"token":"https://api.day.app/DemoBarkKey1234","events":{"task_done":true,"task_fail":true,"login_expired":true}}`), 0o600)
	loaded := loadPushPlusConfig()
	if loaded.BarkKey != "DemoBarkKey1234" || loaded.BarkServer != "https://api.day.app" {
		t.Fatalf("expected migrated Bark key/server, got key=%q server=%q", loaded.BarkKey, loaded.BarkServer)
	}
	if loaded.effectivePushPlusToken() != "" {
		t.Fatalf("expected pushplus token view empty when legacy token was Bark URL")
	}
	if !loaded.barkOn() || loaded.pushPlusOn() {
		t.Fatalf("unexpected channel flags: barkOn=%v ppOn=%v", loaded.barkOn(), loaded.pushPlusOn())
	}

	// 2. Saving key-only Bark + independent PushPlus works without clobbering each other.
	srv, key, err := parseBarkInput("PureBarkKey9988", "")
	if err != nil || srv != "https://api.day.app" || key != "PureBarkKey9988" {
		t.Fatalf("parseBarkInput bare key failed: srv=%q key=%q err=%v", srv, key, err)
	}
	srv2, key2, err2 := parseBarkInput("https://bark.example.com/CustomKey123/CustomTitle", "")
	if err2 != nil || srv2 != "https://bark.example.com" || key2 != "CustomKey123" {
		t.Fatalf("parseBarkInput full url failed: srv=%q key=%q err=%v", srv2, key2, err2)
	}
}

func TestBarkOnlyNotifyJobDoneAndBatchDetails(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLOUDGROW_HOME", home)
	pointsCachePathOverride = filepath.Join(t.TempDir(), "points_cache.json")
	t.Cleanup(func() { pointsCachePathOverride = "" })

	dir := filepath.Join(home, "accounts", "hw_bark_only")
	os.MkdirAll(filepath.Join(dir, "state"), 0o700)
	os.WriteFile(filepath.Join(dir, "account.json"), []byte(`{"id":"hw_bark_only"}`), 0o600)

	s, err := NewServer("")
	if err != nil {
		t.Fatal(err)
	}

	barkOn := true
	cfg := defaultPushPlusConfig()
	cfg.Token = "" // PushPlus 未配置，仅配置 Bark
	cfg.BarkKey = "PureBarkOnlyKey"
	cfg.BarkServer = "https://api.day.app"
	cfg.BarkEnabled = &barkOn
	cfg.Enabled = true
	pushCfgMu.Lock()
	pushCfg = cfg
	pushCfgMu.Unlock()
	t.Cleanup(func() {
		pushCfgMu.Lock()
		pushCfg = nil
		pushCfgMu.Unlock()
	})

	oldGrow := newGrowNotifySession
	oldOld := newNotifySession
	oldTransport := http.DefaultTransport
	t.Cleanup(func() {
		newGrowNotifySession = oldGrow
		newNotifySession = oldOld
		http.DefaultTransport = oldTransport
	})
	newGrowNotifySession = func(dir string) (growNotifySession, error) {
		return beanFixture{value: 880}, nil
	}
	newNotifySession = func(dir string) (notifyBeanSession, error) {
		return beanFixture{value: 880}, nil
	}

	var barkSent []barkPayload
	var ppCount int
	http.DefaultTransport = notifyMock(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "www.pushplus.plus" {
			ppCount++
		}
		if r.URL.Host == "api.day.app" && r.URL.Path == "/PureBarkOnlyKey" {
			var p barkPayload
			if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
				t.Fatal(err)
			}
			barkSent = append(barkSent, p)
			return &http.Response{
				StatusCode: 200,
				Body:       io.NopCloser(strings.NewReader(`{"code":200,"message":"success"}`)),
				Header:     make(http.Header),
			}, nil
		}
		return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader(`{}`)), Header: make(http.Header)}, nil
	})

	s.notifyJobDone(&jobNotify{
		Name:    "daily",
		Label:   "全部 · 每日任务",
		Account: batchAllID,
		Elapsed: 2 * time.Minute,
		Result: map[string]any{
			"ok":  true,
			"msg": "成功 1，失败 0",
			"accounts": []batchAcctResult{
				{
					ID:  "hw_bark_only",
					OK:  true,
					Msg: "日常：成功 5（含 1 项待同步）",
					Steps: []string{
						"✓ 签到：签到成功 +10",
						"✓ DevSpace：已体验 +30",
						"✓ 鸿蒙浏览案例：已完成 +10",
						"✓ 代码仓：已完成 +30",
						"✓ 云原生：已完成 +30",
						"⏳ 鸿蒙Star：已点击 Star，等待华为云同步（5~15 分钟）",
					},
				},
			},
		},
	})

	if ppCount != 0 {
		t.Fatalf("expected 0 pushplus calls when pushplus token is empty, got %d", ppCount)
	}
	if len(barkSent) != 1 {
		t.Fatalf("expected 1 Bark push for Bark-only user, got %d", len(barkSent))
	}
	got := barkSent[0]
	if !strings.Contains(got.Title, "每日任务 已提交，等待同步（5/6）") || !strings.Contains(got.Subtitle, "成长中心 880") {
		t.Fatalf("unexpected Bark header: title=%q subtitle=%q", got.Title, got.Subtitle)
	}
	if !strings.Contains(got.Body, "任务结果：完成 5 · 待同步 1 · 失败 0（共 6 项）") || !strings.Contains(got.Body, "⏳ 鸿蒙Star") {
		t.Fatalf("expected batch step details in Bark body, got: %q", got.Body)
	}

	// 关闭任务完成事件后不再推送
	cfg.Events.TaskDone = false
	barkSent = nil
	s.notifyJobDone(&jobNotify{Name: "daily", Label: "每日任务", Account: batchAllID, Result: map[string]any{"ok": true}})
	if len(barkSent) != 0 {
		t.Fatalf("expected 0 Bark pushes when TaskDone event is disabled, got %d", len(barkSent))
	}

	// 全跳过兜底静默策略：all_skipped=true 且 silent_on_all_skipped=true 时静默不推送
	cfg.Events.TaskDone = true
	barkSent = nil
	s.notifyJobDone(&jobNotify{
		Name:    "daily",
		Label:   "全部 · 每日任务",
		Account: batchAllID,
		Result:  map[string]any{"ok": true, "all_skipped": true},
	})
	if len(barkSent) != 0 {
		t.Fatalf("expected 0 Bark pushes when all_skipped=true and silent_on_all_skipped=true, got %d", len(barkSent))
	}

	// 关闭全跳过静默后，all_skipped=true 照常推送
	silentOff := false
	_ = s.schedulerV2.SetCruiseOptions(nil, nil, &silentOff)
	s.notifyJobDone(&jobNotify{
		Name:    "daily",
		Label:   "全部 · 每日任务",
		Account: batchAllID,
		Result:  map[string]any{"ok": true, "all_skipped": true},
	})
	if len(barkSent) != 1 {
		t.Fatalf("expected 1 Bark push when silent_on_all_skipped=false, got %d", len(barkSent))
	}
}
