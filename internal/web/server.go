package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"cloudgrow/internal/account"
	"cloudgrow/internal/config"
	"cloudgrow/internal/fsutil"
	"cloudgrow/internal/huawei"
	"cloudgrow/internal/task"
	"cloudgrow/internal/textutil"
)

// Server 是管理面板的 HTTP 服务。
type Server struct {
	mu      sync.Mutex
	store   *account.Store
	auth    *auth
	addr    string
	pending map[string]pendingAccount // 已验密码但还没登录成功的账号

	// 自动账密登录的并发控制。
	// loginMu 串行化整次登录：Camoufox 是单实例服务，同账号并发登录会互相踢掉。
	// loginFailAt 记录每个账号上次失败时间，用于 3 分钟冷却，避免批量操作把
	// 登录服务打爆（每次登录要开浏览器过滑块，约 30-60 秒）。
	loginMu     sync.Mutex
	loginFailMu sync.Mutex
	loginFailAt map[string]time.Time

	// 积分缓存已迁移到 points_cache.go（跨进程持久化，state/points_cache.json）。
	// 2026-11-23：旧的 60 秒内存缓存（beansCache）被它替代 ——
	// CLI 定时任务是独立进程，内存缓存在那边写不进面板进程，
	// 落盘缓存才能让「CLI 跑完任务 → 面板显示新积分」成立。

	// 账号探测结果缓存 + 后台刷新单飞标志。
	//
	// 为什么需要：探测要过 withAccount（全局 s.mu），长任务持锁时
	// 列表接口会被拖死（前端停在「加载中…」）。改成读缓存秒回、
	// 后台异步刷新，面板就不再受长任务影响。
	probeMu      sync.Mutex
	probeCache   map[string]probeSnapshot
	probeRunning bool

	// 长任务（日常/周常/实验）的异步执行状态。
	//
	// 为什么要异步：这些任务要开浏览器、跑几分钟，同步 HTTP 请求会
	// 超过浏览器/网关超时，用户看到的是「点了没反应」。改成请求立即
	// 返回 job id，后台 goroutine 跑，前端轮询 /api/jobs 拿进度。
	jobMu sync.Mutex
	jobs  map[string]*jobState

	// 内置调度器V2，支持多账号独立调度。
	schedulerV2 *SchedulerV2

	startedAt       time.Time
	trayMode        bool
	quitOnce        sync.Once
	quitCh          chan struct{}
	teleMu          sync.RWMutex
	lastKeepAliveAt time.Time
	nextKeepAliveAt time.Time
	kaIntervalMin   int
	kaResetCh       chan struct{}
	ssoStates       map[string]SSOState
	growCache       map[string]growSnapshot
	growLoading     map[string]bool
	stepCache       map[string]map[string]StepStatus

	alertMu        sync.Mutex
	offlineAlerted map[string]bool

	gcBindMu    sync.RWMutex
	gcBindCache map[string]gcBindSnapshot

	sysMu           sync.Mutex
	sysCacheAt      time.Time
	cachedMemMB     int
	cachedAutoStart bool
}

type gcSiteResult struct {
	Done  bool   `json:"done"`
	Bound bool   `json:"bound"`
	User  string `json:"user,omitempty"`
	Err   string `json:"err,omitempty"`
}

type gcBindSnapshot struct {
	Round   string
	Hoh     gcSiteResult
	HohName any
	HohBind any
	Aidev   gcSiteResult
	Harmony gcSiteResult
	At      string
	Eval    gitCodeBindEval
}

// jobState 是一次长任务执行的状态。
type jobState struct {
	ID      string         `json:"id"`
	Account string         `json:"account"`
	Name    string         `json:"name"`
	Label   string         `json:"label"`
	Running bool           `json:"running"`
	Step    string         `json:"step"`   // 当前在做什么
	Result  map[string]any `json:"result"` // 最终结果
	Error   string         `json:"error"`
	Started time.Time      `json:"started"`
	Ended   time.Time      `json:"ended"`
	doneCh  chan struct{}
}

// batchAcctResult 是批量任务中单个账号的执行结果快照（同时供推送层渲染明细）。
type batchAcctResult struct {
	ID        string           `json:"id"`
	Remark    string           `json:"remark,omitempty"`
	OK        bool             `json:"ok"`
	Msg       string           `json:"msg"`
	Steps     []string         `json:"steps,omitempty"`
	TaskSteps []map[string]any `json:"task_steps,omitempty"`
}

// pendingAccount 是「待定账号」：密码已验证通过，但登录流程还没走完。
// 只有登录成功后才真正写进 store，失败就丢掉，列表里不会出现。
type pendingAccount struct {
	Phone        string
	LoginAccount string
	Password     string
	Username     string
	Created      time.Time
}

// NewServer 创建面板服务。
func NewServer(addr string) (*Server, error) {
	store, err := account.NewStore()
	if err != nil {
		return nil, err
	}

	s := &Server{
		store:          store,
		auth:           newAuth(),
		addr:           addr,
		pending:        map[string]pendingAccount{},
		loginFailAt:    map[string]time.Time{},
		probeCache:     map[string]probeSnapshot{},
		jobs:           map[string]*jobState{},
		startedAt:      time.Now(),
		quitCh:         make(chan struct{}),
		kaIntervalMin:  loadKeepAliveMinutes(),
		kaResetCh:      make(chan struct{}, 1),
		ssoStates:      map[string]SSOState{},
		growCache:      map[string]growSnapshot{},
		growLoading:    map[string]bool{},
		stepCache:      map[string]map[string]StepStatus{},
		offlineAlerted: map[string]bool{},
		gcBindCache:    map[string]gcBindSnapshot{},
	}

	// 初始化调度器V2（支持多账号独立调度）
	schedulerConfigPath := filepath.Join(config.Root(), "state", "scheduler_v2_config.json")
	s.schedulerV2 = NewSchedulerV2(s, schedulerConfigPath)

	return s, nil
}

// pendingGet 取待定账号。
func (s *Server) pendingGet(id string) (pendingAccount, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.pending[id]
	if !ok {
		return p, false
	}
	if time.Since(p.Created) > 30*time.Minute {
		delete(s.pending, id)
		return p, false
	}
	return p, true
}

// pendingSet 记录待定账号。
func (s *Server) pendingSet(id string, p pendingAccount) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending[id] = p
}

// pendingDrop 丢弃待定账号。
func (s *Server) pendingDrop(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pending, id)
}

func (s *Server) completePendingLogin(id, username string) (string, error) {
	p, ok := s.pendingGet(id)
	if !ok {
		return id, nil
	}
	a, err := s.store.AddHuaweiAccount(p.Phone, p.LoginAccount, p.Password, username)
	if err != nil {
		return "", err
	}
	if err := task.SyncStateDir(filepath.Join(s.store.AccountDir(id), "state"), filepath.Join(s.store.AccountDir(a.ID), "state")); err != nil {
		return "", err
	}
	s.pendingDrop(id)
	if id != a.ID && strings.HasPrefix(id, "_login_staging_") {
		_ = os.Remove(s.store.AccountDir(id))
	}
	return a.ID, nil
}

// Start 启动 HTTP 服务。

func (s *Server) Start() error {
	// 加载并启动调度器V2
	if err := s.schedulerV2.LoadConfig(); err != nil {
		return fmt.Errorf("加载调度器配置失败: %w", err)
	}
	if err := s.schedulerV2.Start(); err != nil {
		return fmt.Errorf("启动调度器失败: %w", err)
	}

	go s.tryImportRootState()
	go s.keepAliveLoop()

	mux := http.NewServeMux()

	// 公开接口
	//
	// 根路径用 "/{$}" 而不是 "/"：Go 的 ServeMux 里 "/" 会匹配**所有**
	// 未命中更具体模式的路由，导致 GET /api/typo 返回面板 HTML + 200，
	// 前端拼错路径不会报错，监控也区分不出 404。
	mux.HandleFunc("/{$}", s.handleIndex)
	// 静态资源（CSS / JS）从 go:embed 提供，不需要鉴权（不含敏感数据）
	mux.Handle("/static/", staticHandler())
	mux.HandleFunc("/api/auth/state", s.handleAuthState)
	mux.HandleFunc("/api/auth/setup", s.handleAuthSetup)
	mux.HandleFunc("/api/auth/login", s.handleAuthLogin)
	mux.HandleFunc("/api/auth/logout", s.handleAuthLogout)
	// 验证码 SDK 是公开静态资源，前端 <script src> 无法携带鉴权头
	mux.HandleFunc("/api/accounts/csc/sdk.js", s.handleCscSDK)

	// 受保护接口
	guard := s.auth.requireAuth
	mux.HandleFunc("/api/auth/users", guard(s.handleAuthUsers))
	mux.HandleFunc("/api/accounts", guard(s.handleAccounts))
	mux.HandleFunc("/api/accounts/add", guard(s.handleAddAccount))
	mux.HandleFunc("/api/accounts/remove", guard(s.handleRemoveAccount))
	mux.HandleFunc("/api/accounts/remark", guard(s.handleAccountRemark))
	mux.HandleFunc("/api/accounts/autokeepalive", guard(s.handleAccountAutoKeepAlive))
	mux.HandleFunc("/api/accounts/check", guard(s.handleCheckAccount))
	mux.HandleFunc("/api/accounts/login", guard(s.handleAccountLogin))
	mux.HandleFunc("/api/accounts/manual-login", guard(s.handleManualLogin))
	mux.HandleFunc("/api/accounts/set-password", guard(s.handleSetPassword))
	mux.HandleFunc("/api/accounts/captcha", guard(s.handleCaptcha))
	mux.HandleFunc("/api/accounts/captcha/image", guard(s.handleCaptchaImage))
	mux.HandleFunc("/api/accounts/captcha/submit", guard(s.handleCaptchaSubmit))
	mux.HandleFunc("/api/accounts/captcha/auto", guard(s.handleCaptchaAuto))
	mux.HandleFunc("/api/accounts/csc", guard(s.handleCsc))
	mux.HandleFunc("/api/accounts/csc/submit", guard(s.handleCscSubmit))
	mux.HandleFunc("/api/accounts/csc/sms", guard(s.handleCscSMS))
	mux.HandleFunc("/api/accounts/camoufox/health", guard(s.handleCamoufoxHealth))
	mux.HandleFunc("/api/accounts/camoufox/login", guard(s.handleCamoufoxLogin))
	mux.HandleFunc("/api/accounts/camoufox/logout", guard(s.handleCamoufoxLogout))
	mux.HandleFunc("/api/accounts/gitcode", guard(s.handleGitCodeCreds))
	mux.HandleFunc("/api/accounts/task-policy", guard(s.handleTaskPolicy))
	mux.HandleFunc("/api/accounts/gitcode/bindstate", guard(s.handleGitCodeBindState))
	mux.HandleFunc("/api/accounts/run", guard(s.handleRunTask))
	mux.HandleFunc("/api/vnc", guard(s.handleVNCInfo))
	// noVNC 反向代理：浏览器直接打开 /vnc/ 就能操作服务器桌面。
	//
	// 为什么走面板代理而不是直接暴露 6080：
	//   websockify 只监听 127.0.0.1，外网够不着；而且它自己不带鉴权。
	//   挂在面板下就复用了面板的登录态 —— 没登录的人打不开 VNC。
	//
	// 注意：WebSocket 升级请求也要过这层，所以用 httputil.ReverseProxy，
	// 它原生支持 Upgrade。
	mux.Handle("/vnc/", guard(s.handleNoVNC))
	// noVNC 的 WebSocket 端点写死是根路径 /websockify（见 ui.js:
	// initSetting('path','websockify')，它是相对 **站点根** 解析的，
	// 不是相对当前页面）。页面挂在 /vnc/ 下时，它仍然去连
	// ws://<host>/websockify，所以根路径必须也代理一份。
	mux.Handle("/websockify", guard(s.handleNoVNC))
	mux.HandleFunc("/api/jobs", guard(s.handleJobs))
	mux.HandleFunc("/api/timers", guard(s.handleTimers))
	mux.HandleFunc("/api/logs", guard(s.handleLogs))
	mux.HandleFunc("/api/system", guard(s.handleSystem))
	// 调度器管理接口
	mux.HandleFunc("/api/scheduler/config", guard(s.handleSchedulerConfig))
	mux.HandleFunc("/api/scheduler/status", guard(s.handleSchedulerStatus))
	mux.HandleFunc("/api/scheduler/schedule/add", guard(s.handleSchedulerAddSchedule))
	mux.HandleFunc("/api/scheduler/schedule/update", guard(s.handleSchedulerUpdateSchedule))
	mux.HandleFunc("/api/scheduler/schedule/delete", guard(s.handleSchedulerDeleteSchedule))
	mux.HandleFunc("/api/scheduler/schedule/toggle", guard(s.handleSchedulerToggleSchedule))
	mux.HandleFunc("/api/scheduler/periodic", guard(s.handleSchedulerPeriodic))
	// PushPlus 通知配置（token 由用户在面板自行填写）
	mux.HandleFunc("/api/pushplus", guard(s.handlePushPlusGet))
	mux.HandleFunc("/api/pushplus/save", guard(s.handlePushPlusSave))
	mux.HandleFunc("/api/pushplus/test", guard(s.handlePushPlusTest))
	// CloudGrow 仪表盘、单步控制与系统托盘扩展接口
	mux.HandleFunc("/api/overview", guard(s.handleOverview))
	mux.HandleFunc("/api/keepalive/trigger", guard(s.handleKeepAliveTrigger))
	mux.HandleFunc("/api/keepalive/config", guard(s.handleKeepAliveConfig))
	mux.HandleFunc("/api/tasks/step", guard(s.handleRunStep))
	mux.HandleFunc("/api/tray/autostart", guard(s.handleTrayAutostart))

	// API 前缀兜底：未注册的 /api/* 一律 404 JSON，而不是落到根路由返回 HTML。
	// 放在所有具体路由之后注册，ServeMux 会优先匹配更具体的模式。
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeJSONStatus(w, http.StatusNotFound, map[string]any{
			"error": "接口不存在: " + r.URL.Path,
		})
	})

	svcLog("服务启动，监听 %s", s.addr)

	// 用 http.Server 而不是裸 ListenAndServe：裸调用没有任何超时，
	// 慢连接（Slowloris）可以无限占用 goroutine，而这里每个请求背后
	// 都可能是一次开浏览器的重任务。
	//
	// WriteTimeout 设 0（不限）：/api/accounts/run 的同步任务要 30-90 秒，
	// 设死会直接掐断正在等待的任务响应。慢客户端风险由 ReadHeaderTimeout
	// 和 IdleTimeout 兜住。
	srv := &http.Server{
		Addr:              s.addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      0,
		IdleTimeout:       120 * time.Second,
	}

	// 优雅关闭：收到 SIGTERM 后先停止接新请求，给在跑的任务 30 秒收尾。
	// 没有这段的话，systemd restart 会在任务写状态文件的中途把进程砍掉，
	// 留下半截 JSON（现在虽然都改成原子写了，但任务本身会白跑）。
	ctx, stop := signal.NotifyContext(context.Background(),
		os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		s.schedulerV2.Stop()
		return err
	case <-ctx.Done():
		svcLog("收到退出信号，开始优雅关闭…")
	case <-s.quitCh:
		svcLog("收到托盘退出指令，开始优雅关闭…")
	}
	s.schedulerV2.Stop()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		svcLog("优雅关闭超时，强制退出: %v", err)
		return err
	}
	svcLog("已关闭")
	return nil
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// 首页随二进制发布，每次都要拿最新的（改完重启即生效）
	w.Header().Set("Cache-Control", "no-cache")
	w.Write(indexHTMLBytes)
}

// sameOrigin 校验请求来自同源页面。
//
// 用于所有会改变状态的接口，作为 SameSite=Lax 之外的第二道防线：
// Lax 只拦跨站子资源请求，挡不住顶级导航（点链接、window.open）。
//
// 规则：
//   - 有 Origin 头：必须与 Host 同源
//   - 没有 Origin（老浏览器、curl）：看 Referer，有则校验
//   - 两者都没有：放行（本地 curl / 脚本调试，无 CSRF 风险）
func sameOrigin(r *http.Request) bool {
	check := func(u string) bool {
		if u == "" {
			return true
		}
		pu, err := url.Parse(u)
		if err != nil {
			return false
		}
		return pu.Host == r.Host
	}
	if o := r.Header.Get("Origin"); o != "" && o != "null" {
		return check(o)
	}
	if ref := r.Header.Get("Referer"); ref != "" {
		return check(ref)
	}
	return true
}

// writeJSON 输出 JSON 响应。
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(v)
}

// writeJSONStatus 带状态码的 JSON 响应。
//
// 面板长期用 200 + {error:...} 表达一切错误，导致 401/403/404 语义全丢，
// 前端只能靠 body 猜、监控也无法区分成功与失败。新代码用这个函数，
// 让认证失败能真正返回 401 —— 前端 api() 才能统一拦截并弹登录框。
func writeJSONStatus(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// withAccount 在指定账号的上下文中执行 fn。
func (s *Server) withAccount(id string, fn func() any) any {
	s.mu.Lock()
	defer s.mu.Unlock()

	// 保存并恢复上一个账号上下文，而不是无条件清空。
	//
	// 原来 defer 里写死 SetAccount("")：如果调用方本来就在某个账号的
	// 上下文里（嵌套调用），退出时会把外层上下文也清掉，后续代码就
	// 拿不到账号了。用 save/restore 语义更安全。
	prev := config.AccountID()
	config.SetAccount(id)
	defer config.SetAccount(prev)

	return fn()
}

// withAccountTry 尝试拿账号锁，拿不到就立刻返回 false。
//
// 用途：只读探测（会话状态、积分）不应该为了等一把被长任务持有的锁
// 而无限期阻塞 —— 那会让面板列表页一直转圈。拿不到锁时调用方应该
// 退回缓存值。
//
// 注意不能用「带超时的 Lock」替代：Go 的 sync.Mutex 没有 TryLockContext，
// 而 TryLock 在长任务持锁期间会一直失败，正好符合「读缓存」的语义。
func (s *Server) withAccountTry(id string, fn func() any) bool {
	if !s.mu.TryLock() {
		return false
	}
	defer s.mu.Unlock()

	prev := config.AccountID()
	config.SetAccount(id)
	defer config.SetAccount(prev)

	fn()
	return true
}

// handleAccounts 返回所有账号及其状态。
func (s *Server) handleAccounts(w http.ResponseWriter, r *http.Request) {
	list := s.store.List()

	// 先用缓存/静态数据秒回，探测放后台。
	//
	// 原来这里是同步探测的：对每个账号调 probeAccountFull，而它内部走
	// withAccount（全局 s.mu）。问题是有长任务在跑时（保活、周常、云实验
	// 都要持锁几十秒到几分钟），列表请求会一直排队，前端永远停在
	// 「加载中…」，账号数还是 0 —— 看起来像面板挂了。
	//
	// 现在改成：
	//   - 立刻用上次探测结果（缓存）组装响应
	//   - 同时起一个后台 goroutine 去刷新，前端下次轮询就能看到新值
	//   - 同一时刻只允许一个刷新在跑，避免任务堆积
	//
	// 2026-11-23 积分改为**纯缓存显示**：
	// 轮询路径不再查远程接口（以前 beansCache 未命中时会现查，会话稍有不稳
	// 就触发整条重登链路，列表页也跟着变慢）。积分只有做完任务/显式操作
	// 才变，由那些时机写持久缓存（见 points_cache.go），这里只读缓存 ——
	// 没有缓存时显示 -1（前端显示 —），不阻塞、不联网。
	beansOf := make(map[string]int, len(list))
	for i := range list {
		a := &list[i]
		if snap, ok := s.cachedProbe(a.ID); ok {
			a.Alive = snap.Alive
			if snap.Username != "" {
				a.Username = snap.Username
			}
			a.RemainDays = snap.Remain
			a.LastCheck = snap.At.Format("2006-01-02 15:04:05")
		}
		if e, ok := cachedPointsEntry(a.ID); ok {
			beansOf[a.ID] = e.Points
		} else {
			// 无缓存显示 -1（前端显示 —），绝不现查
			beansOf[a.ID] = -1
		}
	}
	s.refreshProbesAsync()

	// 返回完整手机号，方便直接核对与复制
	out := make([]map[string]any, 0, len(list))
	for _, a := range list {
		out = append(out, map[string]any{
			"id":            a.ID,
			"phone":         a.Phone,
			"remark":        a.Remark,
			"trusted":       a.Trusted,
			"trusted_at":    a.TrustedAt,
			"alive":         a.Alive,
			"username":      a.Username,
			"remain_days":   a.RemainDays,
			"last_check":    a.LastCheck,
			"last_error":    a.LastError,
			"last_sign":     a.LastSign,
			"last_devspace": a.LastDevSpace,
			"last_blog":     a.LastBlog,
			// 只回用户名，密码不回前端
			"gitcode_user": a.GitCodeUser,
			// 有没有存密码 —— 前端据此决定「重新登录」能不能点。
			// 只回布尔值，绝不回密码本身。
			"password_saved": a.Password != "",
			// 是否允许自动保活（默认 true）。
			// 开了双重验证的账号关掉它，否则每次保活都会发一条短信。
			"auto_keep_alive": a.AutoKeepAliveOn(),
			// 绑定状态：bound / unbound / error / mismatch / ""（未查询）
			// 前端必须把 unbound 显眼地标出来 —— 没绑定时 Issue 白提
			"gitcode_bind_state": a.GitCodeBindState,
			"gitcode_bind_msg":   a.GitCodeBindMsg,
			"gitcode_bind_at":    a.GitCodeBindAt,
			// 积分：-1 表示取不到（离线或接口失败），前端显示 —
			"beans": beansOf[a.ID],
		})
	}
	writeJSON(w, map[string]any{"accounts": out})
}

// probeSnapshot 是一次探测的结果快照。
type probeSnapshot struct {
	Alive    bool
	Username string
	Remain   float64
	Beans    int
	At       time.Time
}

// cachedProbe 读上次探测结果。
//
// 超过 5 分钟的快照视为不可信，不再返回 —— 否则后台刷新因为长任务占锁
// 一直失败时，界面会拿着几小时前的「在线」当真，用户以为账号好好的。
// 返回 false 让调用方显示「未知」，比显示一个错的「在线」好。
func (s *Server) cachedProbe(id string) (probeSnapshot, bool) {
	s.probeMu.Lock()
	defer s.probeMu.Unlock()
	snap, ok := s.probeCache[id]
	if !ok {
		return snap, false
	}
	if time.Since(snap.At) > 5*time.Minute {
		return snap, false
	}
	return snap, true
}

// refreshProbesAsync 起一个后台 goroutine 刷新所有账号的探测结果。
//
// 用 probeRunning 做单飞：面板每 3-45 秒轮询一次，如果每次都起新
// goroutine，长任务期间会堆积几十个等待 withAccount 的协程。
func (s *Server) refreshProbesAsync() {
	s.probeMu.Lock()
	if s.probeRunning {
		s.probeMu.Unlock()
		return
	}
	s.probeRunning = true
	s.probeMu.Unlock()

	go func() {
		defer func() {
			s.probeMu.Lock()
			s.probeRunning = false
			s.probeMu.Unlock()
		}()
		for _, a := range s.store.List() {
			alive, username, remain, beans := s.probeAccountFull(a.ID)
			// 如果刚在探测期间完成过手动/自动登录，绝不用更早的旧探测结果覆盖成假离线。
			s.probeMu.Lock()
			if cur, exists := s.probeCache[a.ID]; exists && cur.Alive && !alive && time.Since(cur.At) < 20*time.Second {
				s.probeMu.Unlock()
				continue
			}
			s.probeCache[a.ID] = probeSnapshot{
				Alive: alive, Username: username, Remain: remain,
				Beans: beans, At: time.Now(),
			}
			s.probeMu.Unlock()
		}
	}()
}

// probeAccount 检查某账号的会话状态。
func (s *Server) probeAccount(id string) (bool, string, float64) {
	alive, username, remain, _ := s.probeAccountFull(id)
	return alive, username, remain
}

// probeAccountTry 同 probeAccount，但拿不到锁时直接返回 false，不阻塞。
//
// 专供可能已在 s.mu 内部执行的调用方使用（如 handleRunTask 的 keepalive
// 分支 → autoLogin）。Go 的 sync.Mutex 不可重入，用 withAccount 会自锁死。
func (s *Server) probeAccountTry(id string) bool {
	var alive bool
	ok := s.withAccountTry(id, func() any {
		info, err := task.SessionInfo()
		if err != nil {
			return nil
		}
		if v, ok := info["alive"].(bool); ok {
			alive = v
		}
		return nil
	})
	if !ok {
		// 拿不到锁说明有任务在跑，那就认为「不是我们该管的」，
		// 让调用方继续走登录流程（登录本身不需要这把锁）。
		return false
	}
	return alive
}

// probeAccountFull 同 probeAccount，额外返回积分（beans）。
//
// 2026-11-23 积分改为**纯缓存**：探测（会话检查）本身仍照常做，
// 但积分一律读持久缓存（points_cache.go），不再远程现查 ——
// 探测只应该回答「账号在不在线」，不该顺带触发积分接口的重登链路。
// 缓存由「做完任务 / 点积分按钮 / 推送」等显式时机更新。
// 返回 -1 表示「没有缓存」，前端显示 —，不要显示成 0
// （0 会被误读成「积分清零了」）。
func (s *Server) probeAccountFull(id string) (bool, string, float64, int) {
	var alive bool
	var username string
	var remain float64
	beans := -1

	ok := s.withAccountTry(id, func() any {
		info, err := task.SessionInfo()
		if err != nil {
			return nil
		}
		if v, ok := info["alive"].(bool); ok {
			alive = v
		}
		if v, ok := info["username"].(string); ok {
			username = v
		}
		if v, ok := info["auth_remaining_days"].(float64); ok {
			remain = v
		}
		return nil
	})
	if !ok {
		// 锁被占：返回缓存快照，别阻塞调用方
		if snap, hit := s.cachedProbe(id); hit {
			return snap.Alive, snap.Username, snap.Remain, snap.Beans
		}
		return false, "", 0, -1
	}

	// 积分只读持久缓存（不联网）。
	if e, hit := cachedPointsEntry(id); hit {
		beans = e.Points
	}
	return alive, username, remain, beans
}

type addReq struct {
	Phone        string `json:"phone"`
	LoginAccount string `json:"login_account"`
	Password     string `json:"password"`
}

// handleAddAccount 校验账号密码，通过后记为「待定账号」。
//
// 注意：这里不写 store，账号不会出现在列表里。
// 只有随后的登录流程（滑块/短信）成功，才会真正入库。
func (s *Server) handleAddAccount(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req addReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	// 清洗输入：从网页/微信/密码管理器复制时常带进不可见字符
	// （NBSP、零宽空格、BOM、全角空格），在输入框里看不见，
	// 但会让「密码正确」变成「账号或密码错误」。
	req.Phone = textutil.CleanPhone(req.Phone)
	req.LoginAccount = strings.TrimSpace(req.LoginAccount)
	req.Password = textutil.CleanPassword(req.Password)
	if req.Phone == "" || req.Password == "" {
		writeJSON(w, map[string]any{"error": "手机号和密码都不能为空"})
		return
	}
	if req.LoginAccount == "" {
		writeJSON(w, map[string]any{"error": "请填写华为云唯一登录名；若与手机号相同也请明确填写，以便隔离同手机号的多个账号"})
		return
	}

	// 登录凭据用独立 staging 目录，不按手机号与已有账号共用会话文件。
	stageID := "_login_staging_" + account.SanitizeID(req.LoginAccount)
	id, err := s.store.PrepareDir(stageID)
	if err != nil {
		writeJSON(w, map[string]any{"error": err.Error()})
		return
	}

	// 验密码
	verify := s.withAccount(id, func() any {
		res, err := task.VerifyPassword(req.LoginAccount, req.Password)
		if err != nil {
			return map[string]any{"ok": false, "message": err.Error()}
		}
		if res.ErrorCode != "" {
			return map[string]any{"ok": false, "message": res.Message,
				"error_code": res.ErrorCode, "error_desc": res.ErrorDesc}
		}
		return map[string]any{"ok": true, "message": "密码正确", "username": res.Username}
	})

	vm, _ := verify.(map[string]any)
	if ok, _ := vm["ok"].(bool); !ok {
		msg := "密码校验未通过"
		if m, ok := vm["message"].(string); ok && m != "" {
			msg = m
		}
		writeJSON(w, map[string]any{
			"ok":     false,
			"error":  msg,
			"verify": verify,
		})
		return
	}

	username, _ := vm["username"].(string)

	// 记为待定，等登录成功再入库
	s.pendingSet(id, pendingAccount{
		Phone:        req.Phone,
		LoginAccount: req.LoginAccount,
		Password:     req.Password,
		Username:     username,
		Created:      time.Now(),
	})

	writeJSON(w, map[string]any{
		"ok":      true,
		"pending": true,
		"account": map[string]any{
			"id": id, "phone": req.Phone, "trusted": false,
		},
		"verify": verify,
	})
}

type idReq struct {
	ID string `json:"id"`
}

// handleRemoveAccount 删除账号。
func (s *Server) handleRemoveAccount(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req idReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if err := s.store.Remove(req.ID); err != nil {
		writeJSON(w, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// isPhoneLike 判断一个字符串看起来是不是手机号。
//
// 用途：GitCode 允许用手机号登录，用户很容易把手机号当成用户名填进来。
// 绑定接口要的是用户名，传手机号会 404。
// 这里提前拦下，给出明确指引，而不是让用户对着
// 「gitcode user not found, username: 130xxxxxxxx」猜。
func isPhoneLike(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) != 11 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	// 中国大陆手机号以 1 开头
	return s[0] == '1'
}

// handleAccountRemark 保存账号备注。
//
// 为什么单独一个接口而不是塞进现有的编辑流程：
// 备注是高频小操作（用户随时想改个标签），不该为了改一行字
// 触发会话校验、目录操作这些重逻辑。
//
// 请求：{"id":"账号ID","remark":"主号 / 测试 / 项目A"}
// 备注允许为空（等于清除）。
func (s *Server) handleAccountRemark(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req struct {
		ID     string `json:"id"`
		Remark string `json:"remark"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if req.ID == "" {
		writeJSON(w, map[string]any{"error": "缺少 id"})
		return
	}
	if _, ok := s.store.Get(req.ID); !ok {
		writeJSON(w, map[string]any{"error": "账号不存在"})
		return
	}

	// 清洗 + 限长。备注是展示用的，太长会把卡片撑坏。
	remark := textutil.CleanUsername(req.Remark)
	const maxLen = 40
	if rs := []rune(remark); len(rs) > maxLen {
		remark = string(rs[:maxLen])
	}

	if err := s.store.Update(req.ID, func(a *account.Account) {
		a.Remark = remark
	}); err != nil {
		writeJSON(w, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "remark": remark})
}

// handleAccountAutoKeepAlive 开关某个账号的自动保活。
//
// 请求：{"id":"账号ID","enabled":true|false}
//
// 关掉之后，保活只做纯协议续期，不会再拉起浏览器走账密登录。
// 主要用于开了双重验证的账号：自动登录必然停在等短信，
// 而每次重试都会重新发一条，用户手机上被反复轰炸却不知道来源。
func (s *Server) handleAccountAutoKeepAlive(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req struct {
		ID      string `json:"id"`
		Enabled bool   `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if req.ID == "" {
		writeJSON(w, map[string]any{"error": "缺少 id"})
		return
	}
	if _, ok := s.store.Get(req.ID); !ok {
		writeJSON(w, map[string]any{"error": "账号不存在"})
		return
	}

	on := req.Enabled
	if err := s.store.Update(req.ID, func(a *account.Account) {
		a.AutoKeepAlive = &on
	}); err != nil {
		writeJSON(w, map[string]any{"error": err.Error()})
		return
	}

	// 关掉的时候顺手清掉失败冷却，否则下次打开开关会被旧的冷却拦住
	if !on {
		s.loginFailMu.Lock()
		delete(s.loginFailAt, req.ID)
		s.loginFailMu.Unlock()
	}
	svcLog("[autokeepalive] %s 自动保活 -> %v", req.ID, on)
	writeJSON(w, map[string]any{"ok": true, "auto_keep_alive": on})
}

// 从 map[string]any 里安全取值的小工具。
// 直接写 v, _ := m["k"].(T) 到处都是，容易漏判 nil 造成误报。
func boolOf(v any) bool  { b, _ := v.(bool); return b }
func strOf(v any) string { s, _ := v.(string); return s }

// looksLikeSessionExpired 判断 GitCode 错误是否为会话过期。
//
// 覆盖实测见过的几种形态：
//   - 我们自己的前缀 GITCODE_EXPIRED:（task.IsGitCodeExpired）
//   - `star 接口 HTTP 401: {"error_code":420,"error_code_name":"NOT_LOGIN_ERROR"}`
//   - `仓库列表 HTTP 401 {"error_code":420,...}`
//   - 老写法里可能出现的「会话」
//
// 上游文案会变，所以多留几个判据；宁可多重登一次，也别静默失败。
func looksLikeSessionExpired(err error) bool {
	if err == nil {
		return false
	}
	if task.IsGitCodeExpired(err) {
		return true
	}
	msg := err.Error()
	for _, k := range []string{
		"会话", "HTTP 401", "NOT_LOGIN_ERROR", "error_code\":420", "error_code\": 420",
		"401", "token not found", "UNAUTHORIZED",
	} {
		if strings.Contains(msg, k) {
			return true
		}
	}
	return false
}
func floatOf(v any) float64 {
	f, _ := v.(float64)
	return f
}

// intOf 把 any 安全转成 int；非数值（nil、缺失）返回 -1。
func intOf(v any) int {
	if f, ok := v.(float64); ok {
		return int(f)
	}
	if i, ok := v.(int); ok {
		return i
	}
	return -1
}

// handleCheckAccount 检查单个账号。
func (s *Server) handleCheckAccount(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "missing id", 400)
		return
	}

	// 用 TryLock 版本，拿不到锁就返回缓存并标记 stale。
	//
	// 原来用阻塞版 probeAccount：有长任务持锁时（保活 3 分钟、周常、
	// 云实验），「检查」按钮会一直转圈，用户以为没反应。更糟的是
	// 探测拿不到锁时会回退成 alive=false，界面显示「离线」——
	// 而账号其实好好的，只是锁被占用。这是把「锁竞争」误报成「账号离线」。
	// 用无锁版本：SessionInfoFor 直接读该账号的 state 目录，
	// 不碰全局 accountID，所以长任务持锁时也能立刻返回真实结果，
	// 不再退化成「有任务正在执行，显示的是上次检查结果」。
	stateDir := filepath.Join(config.Root(), "accounts", id, "state")
	info, err := task.SessionInfoFor(stateDir)
	out := map[string]any{"id": id, "stale": false}
	if err != nil {
		// 读不到就如实说，不要拿旧缓存冒充当前状态
		out["alive"] = nil
		out["stale"] = true
		out["stale_reason"] = err.Error()
		writeJSON(w, out)
		return
	}
	if v, ok := info["alive"].(bool); ok {
		out["alive"] = v
	}
	if v, ok := info["username"].(string); ok {
		out["username"] = v
	}
	if v, ok := info["auth_remaining_days"].(float64); ok {
		out["remain_days"] = v
	}
	// 「检查」是显式操作：顺手现查一次新站积分并写缓存。
	// 查不到不改缓存（保持上次的值），也不把失败当成错误返回 ——
	// 检查按钮的主任务是会话状态，积分只是顺带。
	if n, ok := refreshAccountBeans(id); ok {
		out["beans"] = n
	} else if e, ok := cachedPointsEntry(id); ok {
		out["beans"] = e.Points
		out["beans_stale"] = true
	}
	// 顺手更新探测缓存，账号卡片下次刷新能直接看到
	s.probeMu.Lock()
	s.probeCache[id] = probeSnapshot{
		Alive:    boolOf(info["alive"]),
		Username: strOf(info["username"]),
		Remain:   floatOf(info["auth_remaining_days"]),
		Beans:    intOf(out["beans"]),
		At:       time.Now(),
	}
	s.probeMu.Unlock()
	writeJSON(w, out)
}

type loginReq struct {
	ID       string `json:"id"`
	Phone    string `json:"phone"`
	Password string `json:"password"`
	Code     string `json:"code"`
	Action   string `json:"action"`
}

// handleAccountLogin 处理登录相关动作。
func (s *Server) handleAccountLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req loginReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}

	// 拿账号信息
	acc, ok := s.store.Get(req.ID)
	if !ok {
		writeJSON(w, map[string]any{"error": "账号不存在"})
		return
	}
	// 前端可能传来脱敏号码（如 157******41），检测到就用账号记录里的真实号码
	phone := req.Phone
	if phone == "" || strings.Contains(phone, "*") {
		phone = resolveLoginTarget(*acc)
	}
	pwd := req.Password
	if pwd == "" {
		pwd = acc.Password
	}

	var result any
	switch req.Action {
	case "verify":
		result = s.withAccount(req.ID, func() any {
			res, err := task.VerifyPassword(phone, pwd)
			if err != nil {
				return map[string]any{"error": err.Error()}
			}
			return res
		})

	case "send-sms":
		result = s.withAccount(req.ID, func() any {
			res, err := task.SendSMSCode(phone, pwd)
			if err != nil {
				return map[string]any{"error": err.Error()}
			}
			return res
		})

	case "trust":
		result = s.withAccount(req.ID, func() any {
			res, err := task.TrustDeviceLogin(phone, pwd, req.Code)
			if err != nil {
				return map[string]any{"error": err.Error()}
			}
			// 成功后记录
			if res.Stage == "done" {
				s.store.MarkChecked(req.ID, true, res.Username, 0, "")
				_ = s.store.Update(req.ID, func(a *account.Account) {
					a.Trusted = true
					a.TrustedAt = time.Now().Format("2006-01-02 15:04:05")
					a.HwidCasSid = res.Sid
				})
			}
			return res
		})

	case "pure-login":
		result = s.withAccount(req.ID, func() any {
			res, err := task.LoginByPassword(phone, pwd)
			if err != nil {
				return map[string]any{"error": err.Error()}
			}
			if res.Stage == "done" {
				s.store.MarkChecked(req.ID, true, res.Username, 0, "")
			} else {
				s.store.MarkChecked(req.ID, false, "", 0, res.Message)
			}
			return res
		})

	default:
		http.Error(w, "unknown action", 400)
		return
	}

	writeJSON(w, result)
}

// handleManualLogin 纯手动登录：服务端在 Xvfb 桌面上打开华为云登录页，
// 用户在 VNC 里完成登录（账号密码 / 滑块 / 短信 / 扫码均可），
// 服务端最长等 30 分钟，登录成功后保存会话并把账号标为已信任。
//
// 不走 Camoufox（未安装），不走纯协议登录（jsRemoteLogin 10006003 未解决），
// 复用 CLI `login` 同一份浏览器登录逻辑（task.LoginHuaweiUser）。
//
// 锁：不持 s.mu（全局账号锁）跑 30 分钟——那会冻住整个面板。
// 只用 s.loginMu 串行化登录（和自动登录互斥，避免两个浏览器抢 :99），
// 账号上下文用 config.SetAccount 直接切换（save/restore，不持 s.mu）。
// 单账号场景下并发探测用的也是同一个 id，安全；
// 多账号时手动登录期间其他账号的任务会短暂看到错误的 AccountID，
// 但手动登录是用户主动发起的稀有操作，且 loginMu 会挡住同期的自动登录，
// 风险可接受。
func (s *Server) keepAliveLoop() {
	interval := s.keepAliveInterval()
	svcLog("[保活] 后台巡检已启动（每 %d 分钟巡检一次）", int(interval/time.Minute))

	// 每 30 秒按挂钟校对一次到期时间，防止系统休眠恢复或长周期 Ticker 漂移漏触发。
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	due := time.Now().Add(2 * time.Minute)
	lastTick := time.Now()
	s.setKeepAliveCycle(time.Time{}, due)
	pass := 0

	for {
		select {
		case <-ticker.C:
			now := time.Now()
			if gap := now.Sub(lastTick); gap > 2*time.Minute {
				svcLog("[保活] 检测到系统休眠恢复（间隔 %.0f 分钟），立即核查会话", gap.Minutes())
				due = now
			}
			lastTick = now
			if now.Before(due) {
				continue
			}
			if !s.runKeepAlivePass(pass) {
				due = time.Now().Add(1 * time.Minute)
				lastTick = time.Now()
				s.teleMu.Lock()
				s.nextKeepAliveAt = due
				s.teleMu.Unlock()
				continue
			}
			pass++
			after := time.Now()
			lastTick = after
			due = after.Add(s.keepAliveInterval())
			s.setKeepAliveCycle(after, due)
		case <-s.kaResetCh:
			now := time.Now()
			due = now.Add(s.keepAliveInterval())
			lastTick = now
			s.teleMu.Lock()
			s.nextKeepAliveAt = due
			s.teleMu.Unlock()
		case <-s.quitCh:
			return
		}
	}
}

func (s *Server) isOfflineAlerted(id string) bool {
	s.alertMu.Lock()
	defer s.alertMu.Unlock()
	return s.offlineAlerted[id]
}

func (s *Server) setOfflineAlerted(id string, alerted bool) {
	s.alertMu.Lock()
	if s.offlineAlerted == nil {
		s.offlineAlerted = map[string]bool{}
	}
	s.offlineAlerted[id] = alerted
	s.alertMu.Unlock()
}

func (s *Server) clearLoginCooldown(id string) {
	s.loginFailMu.Lock()
	delete(s.loginFailAt, id)
	s.loginFailMu.Unlock()
}

func resolveLoginTarget(acc account.Account) string {
	if loginAccount := strings.TrimSpace(acc.LoginAccount); loginAccount != "" {
		return loginAccount
	}
	if p := strings.TrimSpace(acc.Phone); p != "" && !strings.HasPrefix(p, "_login_staging") {
		return p
	}
	if u := strings.TrimSpace(acc.Username); u != "" {
		return u
	}
	return acc.ID
}

func (s *Server) recoverExpiredAccount(id, reason string, holdingLoginMu bool) (bool, string) {
	var ok bool
	var autoMsg string
	if holdingLoginMu {
		ok, autoMsg = s.autoLoginLocked(id, reason)
	} else {
		ok, autoMsg = s.autoLogin(id, reason)
	}
	if !ok {
		return false, autoMsg
	}
	s.setOfflineAlerted(id, false)
	var postRes *task.KeepAliveResult
	var postErr error
	s.withAccountTry(id, func() any {
		postRes, postErr = task.KeepAliveActive(true, false, 0)
		return nil
	})
	if postErr == nil && postRes != nil {
		if !postRes.SSOAlive && postRes.After == "alive" {
			postRes.SSOAlive = true
			postRes.SSOCode = 201
		}
		s.recordKeepAliveTelemetry(id, postRes, nil)
	} else {
		s.recordKeepAliveTelemetry(id, &task.KeepAliveResult{
			Before:   "expired",
			After:    "alive",
			SSOAlive: true,
			SSOCode:  201,
			Message:  "已通过账密自动重登恢复",
		}, nil)
	}
	return true, "会话已过期，已通过账密自动重登恢复"
}

func (s *Server) runKeepAlivePass(pass int) bool {
	if !s.loginMu.TryLock() {
		svcLog("[保活] 手动登录占用中，1 分钟后自动重试巡检")
		return false
	}
	defer s.loginMu.Unlock()

	now := time.Now()
	kaMin := s.keepAliveMinutes()
	s.setKeepAliveCycle(now, now.Add(time.Duration(kaMin)*time.Minute))

	for _, a := range s.store.List() {
		if !a.AutoKeepAliveOn() {
			continue
		}
		id := a.ID
		var res *task.KeepAliveResult
		var err error
		// 每约 30~40 分钟（抢在华为云 60 分钟默认空闲超时之前）主动用无头 Chrome 持久化 Profile 真实续期一次；
		// 其余轮次走轻量纯协议 CAS + 控制台触活。
		browserEvery := 40 / kaMin
		if browserEvery < 1 {
			browserEvery = 1
		}
		forceBrowser := pass > 0 && pass%browserEvery == 0
		ran := s.withAccountTry(id, func() any {
			if forceBrowser {
				res, err = task.KeepAliveBrowser(true)
				// 若无头浏览器偶发启动异常，再回退纯协议复核一次真实状态
				if err != nil || res == nil || res.After != "alive" {
					if pRes, pErr := task.KeepAliveActive(true, true, 0); pErr == nil && pRes != nil && pRes.After == "alive" {
						res, err = pRes, nil
					}
				}
			} else {
				res, err = task.KeepAliveActive(true, true, 0)
			}
			return nil
		})
		if !ran {
			svcLog("[保活] %s 正在执行任务，跳过本轮巡检", id)
			continue
		}
		s.recordKeepAliveTelemetry(id, res, err)
		if err == nil && res != nil && res.After == "alive" {
			s.setOfflineAlerted(id, false)
			user := res.Username
			if user == "" {
				user = a.Username
			}
			s.store.MarkChecked(id, true, user, 0, "")
			svcLog("[保活] %s 巡检正常：%s", id, res.Message)
			continue
		}

		msg := "会话已过期"
		if err != nil {
			msg = err.Error()
		} else if res != nil && res.Message != "" {
			msg = res.Message
		}

		alreadyAlerted := s.isOfflineAlerted(id)
		if alreadyAlerted {
			s.store.MarkChecked(id, false, a.Username, 0, msg)
			svcLog("[保活] %s 会话仍处于离线状态，等待手动登录恢复", id)
			continue
		}

		// 单次失败先等待 20 秒自动复检一次，过滤华为云 authui 偶发网络/接口抖动，避免半夜发假掉线告警
		svcLog("[保活] %s 首次检测异常（%s），20 秒后自动复检一次…", id, msg)
		time.Sleep(20 * time.Second)
		var retryRes *task.KeepAliveResult
		var retryErr error
		retryRan := s.withAccountTry(id, func() any {
			retryRes, retryErr = task.KeepAliveBrowser(true)
			if retryErr != nil || retryRes == nil || retryRes.After != "alive" {
				if pRes, pErr := task.KeepAliveActive(true, true, 0); pErr == nil && pRes != nil && pRes.After == "alive" {
					retryRes, retryErr = pRes, nil
				}
			}
			return nil
		})
		if retryRan && retryErr == nil && retryRes != nil && retryRes.After == "alive" {
			s.recordKeepAliveTelemetry(id, retryRes, nil)
			s.setOfflineAlerted(id, false)
			user := retryRes.Username
			if user == "" {
				user = a.Username
			}
			s.store.MarkChecked(id, true, user, 0, "")
			svcLog("[保活] %s 复检已恢复：%s", id, retryRes.Message)
			continue
		}
		if retryRan {
			if retryErr != nil {
				msg = retryErr.Error()
			} else if retryRes != nil && retryRes.Message != "" {
				msg = retryRes.Message
			}
		}

		if a.Password != "" {
			svcLog("[保活] %s 会话已离线（%s），尝试使用已存账密自动重登…", id, msg)
			if ok, autoMsg := s.recoverExpiredAccount(id, "定时保活发现会话失效", true); ok {
				svcLog("[保活] %s 会话失效，已通过账密自动重登恢复", id)
				continue
			} else {
				msg = "已尝试账密重登仍失败：" + autoMsg
			}
		}

		s.store.MarkChecked(id, false, a.Username, 0, msg)
		svcLog("[保活] %s 保活未恢复：%s", id, msg)
		s.setOfflineAlerted(id, true)
		s.notify("login_expired",
			"⚠️ 华为云 · 会话已过期（需手动登录）",
			fmt.Sprintf("账号：%s%s原因：%s%s请打开控制台点「Chrome 重登」恢复，建议顺便在华为云安全设置里将会话超时调到 24 小时。%s🕒 %s",
				id, LF, msg, LF, LF, time.Now().Format("01-02 15:04")))
	}
	return true
}

func (s *Server) tryImportRootState() {
	if len(s.store.List()) > 0 {
		return
	}
	rootState := filepath.Join(config.Root(), "state")
	if _, err := os.Stat(filepath.Join(rootState, "cookies.json")); err != nil {
		return
	}
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	if len(s.store.List()) > 0 {
		return
	}
	prev := config.AccountID()
	config.SetAccount("")
	gs, err := huawei.NewGrowSession()
	config.SetAccount(prev)
	if err != nil {
		return
	}
	u, err := gs.UserInfo()
	if err != nil || u == nil {
		return
	}
	username := strings.TrimSpace(u.DomainName)
	if username == "" {
		username = strings.TrimSpace(u.IAMName)
	}
	if username == "" {
		username = strings.TrimSpace(u.ID)
	}
	if username == "" {
		return
	}
	detectedID := account.SanitizeID(username)
	if detectedID == "" {
		detectedID = "cg_" + time.Now().Format("20060102_150405")
	}
	if _, err := s.store.Add(detectedID, ""); err != nil {
		return
	}
	if err := task.SyncStateDir(rootState, filepath.Join(s.store.AccountDir(detectedID), "state")); err != nil {
		return
	}
	now := time.Now().Format("2006-01-02 15:04:05")
	_ = s.store.Update(detectedID, func(a *account.Account) { a.Trusted = true; a.TrustedAt = now; a.Alive = true; a.Username = username })
	s.store.MarkChecked(detectedID, true, username, 0, "")
	svcLog("[auto-import] 已自动导入根目录 state 会话为账号: %s（%s）", detectedID, username)
}

var (
	loginHuaweiUser        func(timeoutSec int) (string, error)
	loginHuaweiUserPrefill = task.LoginHuaweiUserWithPrefill
)

func (s *Server) handleManualLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID           string `json:"id"`
		Phone        string `json:"phone"`
		Password     string `json:"password"`
		AutoDetect   bool   `json:"auto_detect"`
		LoginAccount string `json:"login_account"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	id := strings.TrimSpace(req.ID)
	phone := textutil.CleanPhone(req.Phone)
	loginAccount := strings.TrimSpace(req.LoginAccount)
	password := textutil.CleanPassword(req.Password)
	s.loginMu.Lock()
	defer s.loginMu.Unlock()

	workID := id
	stagingDir := ""
	prefillLogin := loginAccount
	if prefillLogin == "" {
		prefillLogin = phone
	}
	prefillPass := password
	if id != "" {
		acc, ok := s.store.Get(id)
		if !ok {
			writeJSON(w, map[string]any{"ok": false, "error": "账号不存在"})
			return
		}
		if prefillLogin == "" {
			prefillLogin = resolveLoginTarget(*acc)
		}
		if prefillPass == "" {
			prefillPass = acc.Password
		}
	} else {
		if phone == "" {
			phone = loginAccount
		}
		if loginAccount == "" {
			loginAccount = phone
		}
		prefillLogin = loginAccount
		var err error
		stagingDir, err = os.MkdirTemp(s.store.Dir(), "_login_staging_")
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "创建独立登录目录失败: " + err.Error()})
			return
		}
		workID = filepath.Base(stagingDir)
		if _, err := s.store.PrepareDir(workID); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "创建登录状态目录失败: " + err.Error()})
			return
		}
	}

	var username string
	var loginErr error
	s.withAccount(workID, func() any {
		if loginHuaweiUser != nil {
			username, loginErr = loginHuaweiUser(1800)
		} else {
			username, loginErr = loginHuaweiUserPrefill(1800, prefillLogin, prefillPass)
		}
		return nil
	})
	if loginErr != nil {
		if stagingDir != "" {
			_ = os.RemoveAll(stagingDir)
		}
		stage := "failed"
		errMsg := loginErr.Error()
		if strings.Contains(errMsg, "超时") {
			stage = "timeout"
		} else if strings.Contains(errMsg, "账号或密码错误") || strings.Contains(errMsg, "密码错误") || strings.Contains(errMsg, "账号不存在") || strings.Contains(errMsg, "已锁定") {
			stage = "wrong_password"
		}
		svcLog("[manual-login] %s 失败: %v", workID, loginErr)
		writeJSON(w, map[string]any{"ok": false, "error": errMsg, "stage": stage})
		return
	}
	if id == "" {
		if phone == "" {
			if username == "" || username == "未知用户" {
				writeJSON(w, map[string]any{"ok": false, "error": "未能识别华为云账号，会话保留在临时目录，请重新登录"})
				return
			}
			for _, existing := range s.store.List() {
				if existing.Username == username || existing.ID == account.SanitizeID(username) {
					id = existing.ID
					break
				}
			}
			if id == "" {
				phone, loginAccount = username, username
			}
		}
		if id == "" {
			acc, err := s.store.AddHuaweiAccount(phone, loginAccount, password, username)
			if err != nil {
				writeJSON(w, map[string]any{"ok": false, "error": "登录成功但保存账号失败: " + err.Error()})
				return
			}
			id = acc.ID
		}
		if err := task.SyncStateDir(filepath.Join(stagingDir, "state"), filepath.Join(s.store.AccountDir(id), "state")); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "登录成功但保存会话失败: " + err.Error()})
			return
		}
		_ = os.Remove(stagingDir)
	}
	now := time.Now().Format("2006-01-02 15:04:05")
	if err := s.store.Update(id, func(a *account.Account) {
		a.Trusted = true
		a.TrustedAt = now
		a.Alive = true
		a.Username = username
		if password != "" {
			a.Password = password
		}
	}); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "保存登录状态失败: " + err.Error()})
		return
	}
	s.markAccountLiveCache(id, username, "Chrome 登录成功", 0)
	s.setOfflineAlerted(id, false)
	s.clearLoginCooldown(id)
	if loginHuaweiUser == nil {
		warmDir := filepath.Join(s.store.AccountDir(id), "state")
		go task.WarmAidevSession(warmDir)
	}
	svcLog("[manual-login] %s 登录成功：%s", id, username)
	writeJSON(w, map[string]any{"ok": true, "id": id, "username": username})
}

// handleSetPassword 只保存账号密码（不登录）。
//
// 背景：手动登录是在浏览器里输密码，面板拿不到，存不下来；
// 以后会话失效时可以触发本地 Chrome 自动账密重登。
// 密码明文存 account.json（0600，仅本机），与工具现有做法一致。
// 只改 Password（及可选 LoginAccount），不动 Trusted、auto_keep_alive 等其他字段。
func (s *Server) handleSetPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req struct {
		ID           string `json:"id"`
		LoginAccount string `json:"login_account"`
		Password     string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	id := strings.TrimSpace(req.ID)
	loginAccount := strings.TrimSpace(req.LoginAccount)
	password := textutil.CleanPassword(req.Password)
	if id == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "缺少账号 id"})
		return
	}
	if password == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "密码不能为空"})
		return
	}
	if _, ok := s.store.Get(id); !ok {
		writeJSON(w, map[string]any{"ok": false, "error": "账号不存在"})
		return
	}
	if err := s.store.Update(id, func(a *account.Account) {
		a.Password = password
		if loginAccount != "" {
			a.LoginAccount = loginAccount
		}
	}); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	s.clearLoginCooldown(id)
	s.setOfflineAlerted(id, false)
	svcLog("[set-password] %s 密码已保存", id)
	writeJSON(w, map[string]any{"ok": true})
}

// taskLabel 把任务名转成中文，用于日志和错误提示。
// 与前端 index.go 里的 TASK_LABELS 保持一致。
func taskLabel(name string) string {
	switch name {
	case "sign":
		return "签到"
	case "codearts_sign":
		return "码道签到"
	case "devspace":
		return "DevSpace"
	case "lab":
		return "实验"
	case "blog":
		return "发文章"
	case "issue":
		return "提Issue"
	case "star":
		return "Star"
	case "eventjoin":
		return "活动报名"
	case "grape":
		return "Star Grape"
	case "ict":
		return "ICT创新赛"
	case "gitcode":
		return "GitCode"
	case "bindgitcode":
		return "Agent实践中心绑定"
	case "event":
		return "赛事"
	case "keepalive":
		return "保活"
	case "session":
		return "检查"
	case "tasks":
		return "任务"
	case "beans":
		return "积分"
	case "daily":
		return "每日任务"
	case "weekly":
		return "每周任务"
	case "monthly":
		return "每月任务"
	case "cloud-practice":
		return "鸿蒙云端实践"
	case "gallery-publish":
		return "展览馆发布"
	case "harmony-daily":
		return "鸿蒙浏览"
	case "harmony-star-run":
		return "鸿蒙Star"
	case "harmony-bind":
		return "鸿蒙绑定"
	case "aidev-bind":
		return "AI云原生绑定"
	case "harmony-tasks":
		return "鸿蒙任务"
	case "harmony-star":
		return "鸿蒙Star状态"
	case "labs":
		return "实验列表"
	}
	return name
}

// startJob 启动一个后台长任务（日常/周常），立即返回 job 状态。
//
// 同一账号同一任务不允许并发：重复点击会返回「已在执行中」，
// 避免用户连点两下同时开两个浏览器把登录态互相踢掉。
func (s *Server) startJob(id, name string) (*jobState, error) {
	if tag := taskTagForAction(name); tag != "" && !s.taskAllowed(id, tag) {
		return nil, fmt.Errorf("该任务已关闭，请先在任务选择中开启")
	}
	s.jobMu.Lock()
	for _, j := range s.jobs {
		if j.Account == id && j.Name == name && j.Running {
			cp := *j
			s.jobMu.Unlock()
			return &cp, fmt.Errorf("「%s」已在执行中（已运行 %s）",
				taskLabel(name), time.Since(j.Started).Round(time.Second))
		}
	}

	jobID := fmt.Sprintf("%s-%d", name, time.Now().UnixNano())
	j := &jobState{
		ID:      jobID,
		Account: id,
		Name:    name,
		Label:   taskLabel(name),
		Running: true,
		Step:    "准备中",
		Started: time.Now(),
		doneCh:  make(chan struct{}),
	}
	s.jobs[jobID] = j
	// 只保留最近 20 条，避免无限增长
	if len(s.jobs) > 20 {
		var oldest string
		var oldestAt time.Time
		for k, v := range s.jobs {
			if v.Running {
				continue
			}
			if oldest == "" || v.Started.Before(oldestAt) {
				oldest, oldestAt = k, v.Started
			}
		}
		if oldest != "" {
			delete(s.jobs, oldest)
		}
	}
	cp := *j
	s.jobMu.Unlock()

	go func() {
		svcLog("[任务] ━━ 开始执行「%s」（账号 %s）━━", taskLabel(name), id)
		s.setJobStep(jobID, "检查会话")

		var res map[string]any
		func() {
			defer func() {
				if r := recover(); r != nil {
					svcLog("[任务] %s 内部异常：%v", id, r)
					s.finishJob(jobID, nil, fmt.Sprintf("内部错误: %v", r))
				}
			}()

			if s.cycleDisabled(id, name) {
				res = disabledTaskResult(taskLabel(name))
				if name == "daily" {
					s.runPeriodicCatchup(id)
				}
				return
			}
			// 会话检查必须在 withAccount 之外做（avoid lock re-entry）
			if ok, msg := s.ensureAlive(id, "执行「"+taskLabel(name)+"」时发现离线"); !ok {
				svcLog("[任务] %s 会话不可用：%s", id, msg)
				s.finishJob(jobID, map[string]any{
					"label": taskLabel(name),
					"ok":    false,
					"msg":   "账号离线，自动登录失败：" + msg,
					"steps": []map[string]any{{"name": "自动登录", "ok": false, "msg": msg}},
				}, "账号离线："+msg)
				return
			}

			s.setJobStep(jobID, "执行中")
			res = s.withAccount(id, func() any {
				switch name {
				case "daily":
					return s.runDaily()
				case "cloud-practice":
					out, err := task.RunCloudPractice(true)
					if err != nil {
						return map[string]any{
							"label": taskLabel(name),
							"ok":    false,
							"msg":   err.Error(),
							"steps": []map[string]any{{"name": "云端实践", "ok": false, "msg": err.Error()}},
						}
					}
					ok, _ := out["ok"].(bool)
					ps, _ := out["pending_sync"].(bool)
					msg, _ := out["msg"].(string)
					stepOK := ok || ps
					return map[string]any{
						"label": taskLabel(name),
						"ok":    stepOK,
						"msg":   msg,
						"steps": []map[string]any{{"name": "云端实践", "ok": stepOK, "pending_sync": ps, "msg": msg, "detail": out}},
					}
				case "gallery-publish", "monthly":
					return s.runMonthlyGallery()
				default:
					return s.runWeekly()
				}
			}).(map[string]any)

			if ok, _ := res["ok"].(bool); ok {
				s.recordCycleSuccess(id, name)
			}
			if name == "daily" {
				s.setJobStep(jobID, "顺带检查周/月任务")
				s.runPeriodicCatchup(id)
			}
		}()

		if res == nil {
			return
		}
		errMsg := ""
		if e, ok := res["error"].(string); ok {
			errMsg = e
		}
		s.finishJob(jobID, res, errMsg)
	}()

	return &cp, nil
}

// setJobStep 更新任务的当前步骤文字。
func (s *Server) setJobStep(jobID, step string) {
	s.jobMu.Lock()
	defer s.jobMu.Unlock()
	if j, ok := s.jobs[jobID]; ok {
		j.Step = step
	}
}

// waitJobDone 阻塞等待指定 job 完成或超时（供定时调度器串行排队使用）。
func (s *Server) waitJobDone(jobID string, timeout time.Duration) {
	if s == nil || jobID == "" {
		return
	}
	s.jobMu.Lock()
	j, ok := s.jobs[jobID]
	var ch chan struct{}
	if ok && j.Running {
		ch = j.doneCh
	}
	s.jobMu.Unlock()
	if ch == nil {
		return
	}
	if timeout <= 0 {
		<-ch
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
	}
}

// finishJob 标记任务结束并写入结果。
func (s *Server) finishJob(jobID string, res map[string]any, errMsg string) {
	s.jobMu.Lock()
	var notifyInfo *jobNotify
	if j, ok := s.jobs[jobID]; ok {
		j.Running = false
		j.Result = res
		j.Error = errMsg
		j.Ended = time.Now()
		j.Step = "已完成"
		if errMsg != "" {
			j.Step = "失败"
		}
		if j.doneCh != nil {
			close(j.doneCh)
			j.doneCh = nil
		}
		if j.Account != batchAllID {
			elapsed := time.Since(j.Started).Round(time.Second)
			if errMsg != "" {
				svcLog("[任务] ━━ 「%s」（%s）失败：%s（耗时 %s）━━", j.Label, j.Account, clipStr(errMsg, 100), elapsed)
			} else if msg, _ := res["msg"].(string); msg != "" {
				svcLog("[任务] ━━ 「%s」（%s）已完成：%s（耗时 %s）━━", j.Label, j.Account, clipStr(msg, 100), elapsed)
			} else {
				svcLog("[任务] ━━ 「%s」（%s）已完成（耗时 %s）━━", j.Label, j.Account, elapsed)
			}
		}
		// 先把推送需要的信息拷出来。notify 会发 5 秒超时的 HTTP 请求，
		// 在 jobMu 里做网络 I/O 会卡住所有 /api/jobs 轮询 ——
		// 前端立刻表现为「进度条纹丝不动」。
		notifyInfo = &jobNotify{
			Name:    j.Name,
			Label:   j.Label,
			Account: j.Account,
			Result:  res,
			ErrMsg:  errMsg,
			Elapsed: time.Since(j.Started),
		}
	}
	s.jobMu.Unlock()

	// 2026-11-23：任务结束后现查积分写持久缓存（显式更新时机）。
	// 放 goroutine：finishJob 之后马上要发推送、前端也在轮询 /api/jobs，
	// 别让一次积分查询（最多 25 秒超时）拖住任何一条路径。
	if notifyInfo != nil {
		go func() {
			s.refreshBeansAfterJob(notifyInfo)
			s.notifyJobDone(notifyInfo)
		}()
	}
}

// jobNotify 是 finishJob 传给推送层的快照。
type jobNotify struct {
	Name    string // 任务名（daily/weekly/keepalive…），用于决定是否推送
	Label   string
	Account string
	Result  map[string]any
	ErrMsg  string
	Elapsed time.Duration
}

// notifyJobDone 把任务结果整理成人话推送到 Bark / PushPlus。
//
// 推送是纯附加功能：任何失败都只记日志，绝不影响任务本身的成败判定。
func (s *Server) notifyJobDone(n *jobNotify) {
	if n == nil {
		return
	}
	// 只通知「产积分」的任务结束。
	//
	// 保活、检查、积分查询这类任务不通知：它们一天跑很多次，
	// 每次都推一条只会变成骚扰。判断依据是 job 名而不是结果内容 ——
	// 名字来自 startJob/startBatchJob，稳定可控。
	if !pushWorthyTask(n.Name) {
		return
	}

	cfg := currentPushConfig()
	if cfg == nil || !cfg.anyChannelOn() {
		svcLog("[推送] 跳过「%s」通知：尚未启用任何推送通道", n.Label)
		return
	}

	summary := buildTaskNotificationSummary(n.Result)
	status := summary.statusLabel()
	event := "task_done"
	if resultFailed(n.Result) || summary.Failed > 0 || n.ErrMsg != "" {
		event = "task_fail"
		if summary.Failed == 0 {
			status = "失败"
		}
	}
	if boolOf(n.Result["partial_ok"]) {
		status = "部分完成（日常已达标，周/月待补齐）"
		event = "task_fail"
	}
	evLabel := pushEventLabel(event)
	if event == "task_done" && n.Result != nil && boolOf(n.Result["all_skipped"]) && summary.Pending == 0 && summary.Manual == 0 {
		if s.schedulerV2 == nil || s.schedulerV2.IsSilentOnAllSkipped() {
			svcLog("[推送] 本轮「%s」全部项均已完成并跳过，静默不重复推送", n.Label)
			return
		}
	}
	if event == "task_done" && !cfg.Events.TaskDone {
		svcLog("[推送] 跳过「%s」通知：全局开关「任务完成推送」未开启", n.Label)
		return
	}
	if event == "task_fail" && !cfg.Events.TaskFail {
		svcLog("[推送] 跳过「%s」通知：全局开关「任务失败告警」未开启", n.Label)
		return
	}

	// 正文报积分 + 简要执行结果。
	// 多账号时逐行列出并给合计；单账号就只一行。
	beanLines, beanTotal, beanAny := s.pushBeanLines(n)

	if cfg.barkOn() {
		bp := buildBarkJobPayload(n, status, event == "task_fail", beanLines, beanTotal, beanAny)
		if err := sendBarkRich(cfg.effectiveBarkURL(), bp); err != nil {
			svcLog("[推送] Bark 发送失败（%s）：%v", evLabel, err)
		} else {
			svcLog("[推送] Bark 已发送（%s）：%s | %s", evLabel, bp.Title, bp.Subtitle)
		}
	}
	if !cfg.pushPlusOn() && !cfg.anyExtraChannelOn() {
		return
	}

	bodyText, _ := buildTaskNotificationContent(n, beanLines, beanTotal, beanAny)
	title := fmt.Sprintf("CloudGrow · %s %s", n.Label, status)
	if cfg.pushPlusOn() {
		if err := sendPushPlus(cfg.effectivePushPlusToken(), title, bodyText, cfg.Topic); err != nil {
			svcLog("[推送] PushPlus 发送失败（%s）：%v", evLabel, err)
		} else {
			svcLog("[推送] PushPlus 已发送（%s）：%s", evLabel, title)
		}
	}
	s.dispatchExtraChannels(cfg, evLabel, title, bodyText, event == "task_fail")
}

// pushWorthyTask 判断某类任务结束后是否值得推送。
//
// 只有「跑一轮会实打实加积分」的任务才推：
//
//	daily / weekly / gallery-publish / cloud-practice  → 推
//	keepalive / tasks / beans / session / check 等      → 不推
//
// 批量任务的名字是 startBatchJob 传进来的同一个 name（daily/weekly/...），
// 所以这里按 name 判断即可，不用区分单账号还是全部账号。
func pushWorthyTask(name string) bool {
	switch name {
	case "daily", "weekly", "monthly", "gallery-publish", "cloud-practice", "harmony-star-run":
		return true
	}
	return false
}

// beanLine 是推送里「一个账号一行」的数据。
type beanLine struct {
	AccountID string
	Label     string // 备注(手机号) 或 手机号
	Beans     int
	OK        bool // false 表示取不到积分（离线/接口失败）
}

// pushBeanLines 返回本次任务涉及账号的积分明细。
//
// 单个账号任务：只返回该账号一行。
// 全部账号任务（Account == "all"）：返回每个账号一行，外加总数。
//
// 取不到积分的账号（离线/接口失败）标记 OK=false，正文里显示「—」，
// 不参与总数 —— 显示 0 会让人误以为积分归零。
func (s *Server) pushBeanLines(n *jobNotify) (lines []beanLine, total int, anyOK bool) {
	if n.Account != batchAllID {
		label := accountLabelForNotify(s, n.Account)
		if label == "" {
			label = "默认账号"
		}
		if beans, ok := s.beansForNotify(n.Account); ok {
			return []beanLine{{AccountID: n.Account, Label: label, Beans: beans, OK: true}}, beans, true
		}
		return []beanLine{{Label: label, OK: false}}, 0, false
	}
	// 全部账号：逐个列
	selected := map[string]bool{}
	if raw, err := json.Marshal(n.Result["accounts"]); err == nil {
		var accounts []struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &accounts) == nil {
			for _, account := range accounts {
				selected[account.ID] = true
			}
		}
	}
	for _, a := range s.store.List() {
		if len(selected) > 0 && !selected[a.ID] {
			continue
		}
		label := a.ID
		if a.Remark != "" {
			label = a.Remark
		}
		if beans, ok := s.beansForNotify(a.ID); ok {
			lines = append(lines, beanLine{AccountID: a.ID, Label: label, Beans: beans, OK: true})
			total += beans
			anyOK = true
		} else {
			lines = append(lines, beanLine{AccountID: a.ID, Label: label, OK: false})
		}
	}
	return lines, total, anyOK
}

// beansForNotify 通知用的积分：优先现查（这是任务刚结束的显式时机），
// 现查成功顺带写缓存；失败回读缓存，缓存也没有才显示未知。
//
// 2026-11-23 起优先走新版成长中心 /user/info 的 total_points。
// 旧 devdata 积分接口已下线（403 not login），保留旧会话作最后兜底。
func (s *Server) beansForNotify(id string) (int, bool) {
	dir := filepath.Join(config.Root(), "accounts", id, "state")
	if id == "" {
		dir = filepath.Join(config.Root(), "state")
	}
	if sess, err := newGrowNotifySession(dir); err == nil {
		if n, err := sess.Points(); err == nil {
			storePointsEntry(id, n)
			return n, true
		}
	}
	if sess, err := newNotifySession(dir); err == nil {
		if n, err := sess.BeansE(); err == nil {
			storePointsEntry(id, n)
			return n, true
		}
	}
	// 两条现查路径都失败（会话抖动/网络问题）：回读持久缓存，
	// 推送里显示的是最近的积分，比「未知」有用。
	if e, ok := cachedPointsEntry(id); ok {
		return e.Points, true
	}
	return 0, false
}

// accountLabelForNotify 把账号 ID 换成「备注(手机号)」，没有备注就用手机号。
func accountLabelForNotify(s *Server, id string) string {
	if id == "" || id == batchAllID {
		return ""
	}
	if acc, ok := s.store.Get(id); ok {
		if acc.Remark != "" {
			return acc.Remark + "(" + acc.ID + ")"
		}
		return acc.ID
	}
	return id
}

// batchAllID 是「全部账号」的虚拟账号 ID。
//
// 面板上的「一键日常 / 一键周常 / 一键月度任务」按钮用它作为 id，
// 后端遍历 store 里的所有账号串行执行。用虚拟 ID 而不是新增接口的理由：
// 前端只需要把 id 换成 "all"，其余（job 轮询、日志、按钮禁用）完全复用。
const batchAllID = "all"

// batchMustDo 定义每个批量任务「必须完成的项」。
//
// 用途：批量执行前先查该账号的任务状态，**全部命中就整号跳过**，
// 不再启动浏览器。这和 runDaily 内部的步骤级 skipIfDone 是两层：
//   - 步骤级：某个子任务已完成就跳过那一步，其余继续
//   - 账号级：整组都完成就一个浏览器都不开（快得多，也不触发风控）
//
// 匹配串来自成长中心的真实 task_tag（2026-11-23 新版接口实测）。
//
// 新清单（10 项）：
//
//	DAILY   每日签到 / 体验AI DevSpace / 每日浏览一个鸿蒙案例 / Star一个鸿蒙案例代码仓
//	WEEKLY  每周Star一个Agent代码仓 / 每周提Issue / 每周实践一次鸿蒙案例
//	MONTHLY 在开发者作品展览馆中发布作品
//	LIMIT   Star开源项目Grape代码仓 / 报名华为ICT大赛创新赛
//
// 注意：新清单**没有「每日发布文章」**，旧 blog 项已移除，
// 否则整号预检永远判「没做完」，每天仍会白跑发文章。
var batchMustDo = map[string][]string{
	"daily": {
		huawei.TagDailyLogin,
		huawei.TagDevSpace,
		huawei.TagHMDailyCaseView,
		huawei.TagHMStarCaseRepo,
		huawei.TagAIDevDailyCaseView,
	},
	"weekly": {
		huawei.TagStarPracticeRepo,
		huawei.TagIssuePracticeRepo,
		huawei.TagHMWeeklyCase,
		huawei.TagAIDevWeeklyIssue,
	},
	"gallery-publish": {
		huawei.TagPublishGallery,
	},
	"monthly": {
		huawei.TagPublishGallery,
	},
}

// accountBatchDone 判断某账号在本轮批量任务里是否「已经全做完」。
//
// 返回 (done, 已完成的项数, 总项数, err)。
// 查询失败或超时都返回 done=false —— 宁可多跑一次，也不要因为读不到状态而漏做。
//
// 为什么必须限时：华为云的任务列表接口实测偶发极慢（2026-11-09 批量保活时
// 3 号卡了 2 分钟，CPU 零增长、多条 ESTAB 挂着）。预检只是「优化」，
// 不能因为它把整批任务拖住 —— 超时就当查不到，照常执行。
//
// 注意：这里只读任务列表，不发任何写请求，可以在锁外调用。
func (s *Server) accountBatchDone(acctID, name string) (bool, int, int, error) {
	mustDo, ok := batchMustDo[name]
	if !ok {
		return false, 0, 0, nil // 保活没有「完成」概念
	}

	selected := make([]string, 0, len(mustDo))
	for _, tag := range mustDo {
		if s.taskAllowed(acctID, tag) {
			selected = append(selected, tag)
		}
	}
	mustDo = selected
	if name == "daily" && s.taskAllowed(acctID, task.CodeArtsDailySign) {
		return false, 0, len(mustDo) + 1, nil
	}
	if len(mustDo) == 0 {
		return true, 0, 0, nil
	}
	type queryResult struct {
		done map[string]bool
		err  error
	}
	ch := make(chan queryResult, 1)

	go func() {
		var r queryResult
		defer func() {
			if rec := recover(); rec != nil {
				r.err = fmt.Errorf("panicked: %v", rec)
			}
			ch <- r
		}()
		// 直接使用该账号独立目录发起只读 HTTP 查询，不抢占全局 s.mu，
		// 彻底避免被其他长耗时浏览器任务阻塞导致 45s 超时。
		stateDir := filepath.Join(config.Root(), "accounts", acctID, "state")
		sess, err := huawei.NewGrowSessionForAccount(stateDir)
		if err != nil {
			r.err = err
			return
		}
		tasks, err := sess.Tasks()
		if err != nil {
			r.err = err
			return
		}
		r.done = map[string]bool{}
		for _, t := range tasks {
			if t.Finished() {
				r.done[t.TaskTag] = true
			}
		}
	}()

	var qr queryResult
	select {
	case qr = <-ch:
	case <-time.After(45 * time.Second):
		return false, 0, len(mustDo), fmt.Errorf("任务状态查询超时（45s）")
	}
	if qr.err != nil {
		return false, 0, len(mustDo), qr.err
	}

	hit := 0
	for _, tag := range mustDo {
		if qr.done[tag] {
			hit++
		}
	}
	return hit >= len(mustDo), hit, len(mustDo), nil
}

// startBatchJob 对所有账号串行执行同一个任务。
//
// 为什么串行而不是并发：
//   - 每个任务都要独占一个 Playwright 浏览器 profile，并发会抢资源
//     （实测 4 个号同时跑，内存打满、CDP 连接超时）；
//   - 华为云有账号风控，同一 IP 短时间多账号并发操作更容易触发；
//   - 串行失败好定位：日志里能看清是哪个号在第几步挂的。
//
// 为什么不让前端循环调 startJob：
//
//	前端循环只能点一个等一个，中途刷新页面就丢了；而且每个账号
//	各占一个 job 条目，20 条上限一满就互相挤掉。这里合成一个 job，
//	进度写进 Step，结果按账号聚合。
func (s *Server) startBatchJob(name string) (*jobState, error) {
	// Reject before allocating a job or reporting an asynchronous start. Keep a
	// snapshot so the set we validated is exactly the set this batch will run.
	list := s.store.List()
	if len(list) == 0 {
		return nil, fmt.Errorf("暂无华为云账号，请先在「账号与会话」添加账号并登录")
	}
	s.jobMu.Lock()
	for _, j := range s.jobs {
		if j.Account == batchAllID && j.Name == name && j.Running {
			cp := *j
			s.jobMu.Unlock()
			return &cp, fmt.Errorf("「全部账号 · %s」已在执行中（已运行 %s）",
				taskLabel(name), time.Since(j.Started).Round(time.Second))
		}
	}

	jobID := fmt.Sprintf("all-%s-%d", name, time.Now().UnixNano())
	j := &jobState{
		ID:      jobID,
		Account: batchAllID,
		Name:    name,
		Label:   "全部 · " + taskLabel(name),
		Running: true,
		Step:    "准备中",
		Started: time.Now(),
		doneCh:  make(chan struct{}),
	}
	s.jobs[jobID] = j
	if len(s.jobs) > 20 {
		var oldest string
		var oldestAt time.Time
		for k, v := range s.jobs {
			if v.Running {
				continue
			}
			if oldest == "" || v.Started.Before(oldestAt) {
				oldest, oldestAt = k, v.Started
			}
		}
		if oldest != "" {
			delete(s.jobs, oldest)
		}
	}
	cp := *j
	s.jobMu.Unlock()

	go func() {
		svcLog("[任务] ━━ 开始执行「%s」（共 %d 个账号）━━", taskLabel(name), len(list))

		// 按账号聚合结果，最后一次性写进 job.Result。
		results := make([]batchAcctResult, 0, len(list))
		succeeded := 0
		partialCount := 0
		allSkipped := true

		for idx, acc := range list {
			label := acc.ID
			if acc.Remark != "" {
				label = acc.Remark + "(" + acc.ID + ")"
			}
			stepMsg := fmt.Sprintf("[%d/%d] %s 执行中…", idx+1, len(list), label)
			s.setJobStep(jobID, stepMsg)

			ar := batchAcctResult{ID: acc.ID, Remark: acc.Remark}
			skipped := false
			aliveOK := true

			// 每个账号包一层 recover：一个号 panic 不能拖垮整批。
			func() {
				defer func() {
					if r := recover(); r != nil {
						ar.OK = false
						ar.Msg = fmt.Sprintf("内部错误: %v", r)
						svcLog("[任务]「%s」%s 内部异常：%v", taskLabel(name), label, r)
					}
				}()

				if s.cycleDisabled(acc.ID, name) {
					skipped = true
					ar.OK = true
					ar.Msg = "本周期任务全部已关闭，跳过"
					return
				}
				if ok, msg := s.ensureAlive(acc.ID, "批量「"+taskLabel(name)+"」时发现离线"); !ok {
					aliveOK = false
					ar.OK = false
					ar.Msg = "账号离线：" + msg
					return
				}

				if _, hasMustDo := batchMustDo[name]; hasMustDo {
					done, hit, total, derr := s.accountBatchDone(acc.ID, name)
					if derr != nil {
						svcLog("[任务]「%s」%s 状态查询失败，继续执行：%v", taskLabel(name), label, derr)
					} else if done {
						skipped = true
						ar.OK = true
						ar.Msg = fmt.Sprintf("%s已全部完成（%d/%d），跳过", taskLabel(name), hit, total)
						svcLog("[任务] %s %s", label, ar.Msg)
						return
					}
				}

				var res map[string]any
				switch name {
				case "keepalive":
					ar.OK = true
					ar.Msg = "会话在线"
					return
				case "gallery-publish", "monthly":
					res = s.withAccount(acc.ID, func() any {
						return s.runMonthlyGallery()
					}).(map[string]any)
				default:
					res = s.withAccount(acc.ID, func() any {
						switch name {
						case "daily":
							return s.runDaily()
						case "weekly":
							return s.runWeekly()
						}
						return map[string]any{"error": "不支持的批量任务: " + name}
					}).(map[string]any)
				}

				if e, ok := res["error"].(string); ok && e != "" {
					ar.OK = false
					ar.Msg = e
					return
				}
				ar.OK, _ = res["ok"].(bool)
				ar.Msg, _ = res["msg"].(string)
				if steps, ok := res["steps"].([]map[string]any); ok {
					ar.TaskSteps = steps
					for _, st := range steps {
						nm, _ := st["name"].(string)
						sm, _ := st["msg"].(string)
						okv, _ := st["ok"].(bool)
						pendingSync, _ := st["pending_sync"].(bool)
						mark := "✓"
						if pendingSync {
							mark = "⏳"
						} else if !okv {
							mark = "✗"
						}
						ar.Steps = append(ar.Steps, mark+" "+nm+"："+sm)
					}
				}
			}()

			if ar.OK {
				s.recordCycleSuccess(acc.ID, name)
			}

			dailyOK := ar.OK
			catchupRan := false
			catchupPartial := false
			if name == "daily" && aliveOK {
				s.setJobStep(jobID, fmt.Sprintf("[%d/%d] %s 检查周/月任务…", idx+1, len(list), label))
				cRes := s.runPeriodicCatchup(acc.ID)
				catchupRan = cRes.Executed
				if len(cRes.Steps) > 0 {
					ar.Steps = append(ar.Steps, cRes.Steps...)
				}
				if cRes.Summary != "" {
					if ar.Msg != "" {
						ar.Msg += "；" + cRes.Summary
					} else {
						ar.Msg = cRes.Summary
					}
				}
				if !cRes.OK {
					ar.OK = false
					if dailyOK {
						catchupPartial = true
					}
				}
			}
			if catchupPartial {
				partialCount++
			}

			if !skipped && len(list) > 1 {
				if ar.OK {
					svcLog("[任务] %s %s完成：%s", label, taskLabel(name), clipStr(ar.Msg, 100))
				} else {
					svcLog("[任务] %s %s未完成：%s", label, taskLabel(name), clipStr(ar.Msg, 100))
				}
			} else if !skipped && !ar.OK {
				svcLog("[任务] %s %s未完成：%s", label, taskLabel(name), clipStr(ar.Msg, 100))
			}

			if !skipped || catchupRan || !ar.OK {
				allSkipped = false
			}
			if ar.OK {
				succeeded++
			}
			results = append(results, ar)

			if name != "keepalive" && (!skipped || catchupRan) {
				refreshAccountBeans(acc.ID)
			}

			// 账号之间留间隔，避免连续请求触发风控。保活很快，间隔小一点。
			if idx < len(list)-1 {
				gap := 8 * time.Second
				if name == "keepalive" {
					gap = 3 * time.Second
				}
				for i := 0; i < int(gap/time.Second); i++ {
					s.setJobStep(jobID, fmt.Sprintf("[%d/%d] %s ✓ 完成，%d 秒后继续…",
						idx+1, len(list), label, int(gap/time.Second)-i))
					time.Sleep(time.Second)
				}
			}
		}

		failed := len(results) - succeeded
		partialOnly := failed > 0 && partialCount == failed
		summary := fmt.Sprintf("账号统计：成功 %d 个，失败 %d 个", succeeded, failed)
		if partialOnly {
			summary = fmt.Sprintf("日常全部完成（%d 个账号），顺带周/月补齐待重试", len(results))
		}
		elapsed := time.Since(j.Started).Round(time.Second)
		var lines []string
		for _, r := range results {
			l := r.ID
			if r.Remark != "" {
				l = r.Remark
			}
			mark := "✓"
			if !r.OK {
				mark = "✗"
			}
			lines = append(lines, mark+" "+l+"："+clipStr(r.Msg, 80))
		}
		if failed == 0 {
			if len(results) == 1 && results[0].Msg != "" {
				svcLog("[任务] ━━ 「%s」已完成：%s（耗时 %s）━━", taskLabel(name), clipStr(results[0].Msg, 90), elapsed)
			} else {
				svcLog("[任务] ━━ 「%s」已完成（%d/%d 账号全部成功，耗时 %s）━━", taskLabel(name), succeeded, len(results), elapsed)
			}
		} else {
			svcLog("[任务] ━━ 「%s」结束：%s（耗时 %s）━━", taskLabel(name), summary, elapsed)
		}
		s.finishJob(jobID, map[string]any{
			"label":       "全部 · " + taskLabel(name),
			"ok":          failed == 0,
			"partial_ok":  partialOnly,
			"msg":         summary,
			"accounts":    results,
			"lines":       lines,
			"all_skipped": allSkipped && failed == 0,
		}, func() string {
			if failed == 0 {
				return ""
			}
			return summary
		}())
	}()

	return &cp, nil
}

// clipStr 按 rune 截断字符串（避免切坏中文）。
// lenAnySlice 取任意 slice 的长度，用于日志里统计尝试次数。
func lenAnySlice(v any) int {
	switch x := v.(type) {
	case []map[string]any:
		return len(x)
	case []any:
		return len(x)
	case []string:
		return len(x)
	}
	return 0
}

func clipStr(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// handleJobs 返回最近的任务状态，供前端轮询。
//
// 可选 ?id=<jobID> 只查单个。
func (s *Server) handleJobs(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")

	// 先在锁内把需要的快照拷出来，解锁后再写响应。
	//
	// 原来是把 writeJSON 放在 defer Unlock 的作用域里 —— 客户端慢（手机
	// 网络、页面切后台）时，一次写响应会阻塞几百毫秒到几秒，而这段时间
	// jobMu 一直被持有，后台任务的状态机（setJobStep/finishJob）全部卡住。
	// 锁内只做内存拷贝，不做 I/O。
	var single *jobState
	var list []*jobState

	s.jobMu.Lock()
	if id != "" {
		if j, ok := s.jobs[id]; ok {
			cp := *j
			single = &cp
		}
	} else {
		list = make([]*jobState, 0, len(s.jobs))
		for _, j := range s.jobs {
			cp := *j
			list = append(list, &cp)
		}
	}
	s.jobMu.Unlock()

	if id != "" {
		if single != nil {
			writeJSON(w, map[string]any{"job": single})
			return
		}
		writeJSON(w, map[string]any{"error": "任务不存在"})
		return
	}

	// 新的在前
	for i := 0; i < len(list); i++ {
		for k := i + 1; k < len(list); k++ {
			if list[k].Started.After(list[i].Started) {
				list[i], list[k] = list[k], list[i]
			}
		}
	}
	if len(list) > 10 {
		list = list[:10]
	}
	writeJSON(w, map[string]any{"jobs": list})
}

// handleRunTask 在指定账号下执行任务。
func (s *Server) handleRunTask(w http.ResponseWriter, r *http.Request) {
	// 只接受 POST。
	//
	// 原来这里不限方法，前端用 GET 调用，于是 /api/accounts/run 可以被
	// 一个 <img src="http://面板/api/accounts/run?id=...&name=weekly">
	// 触发 —— cookie 是 SameSite=Lax，挡不住顶级导航，恶意链接或浏览器
	// 预取就能让面板跑任务（开浏览器、发文章、提 Issue）。
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeJSONStatus(w, http.StatusMethodNotAllowed,
			map[string]any{"error": "该接口只接受 POST"})
		return
	}
	if !sameOrigin(r) {
		writeJSONStatus(w, http.StatusForbidden,
			map[string]any{"error": "跨站请求被拒绝"})
		return
	}

	id := r.URL.Query().Get("id")
	name := r.URL.Query().Get("name")
	if id == "" || name == "" {
		http.Error(w, "missing id or name", 400)
		return
	}

	// 全部账号批量执行：id=all。
	//
	// 只允许长任务批次（daily/weekly/gallery-publish/keepalive）。
	// 单步任务（签到、Star 等）批量做没有意义 —— 一键任务里已经包含，
	// 而且重复点容易触发风控。
	if id == batchAllID {
		switch name {
		case "daily", "weekly", "gallery-publish", "keepalive":
			job, err := s.startBatchJob(name)
			if err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, map[string]any{
				"async": true,
				"job":   job,
				"msg":   "全部账号 · " + taskLabel(name) + " 已在后台执行，可在日志区查看进度",
			})
			return
		default:
			writeJSON(w, map[string]any{
				"error": "不支持批量执行的任务: " + name + "（仅支持 daily / weekly / gallery-publish / keepalive）",
			})
			return
		}
	}

	acc, ok := s.store.Get(id)
	if !ok {
		writeJSON(w, map[string]any{"error": "账号不存在"})
		return
	}
	if tag := taskTagForAction(name); tag != "" && !acc.TaskEnabled(tag) {
		writeJSON(w, map[string]any{"error": "该任务已关闭，请先在任务选择中开启"})
		return
	}

	startAt := time.Now()
	svcLog("[run] %s 请求「%s」", id, taskLabel(name))

	// 长任务（日常/周常/作品发布）走异步：同步跑要几分钟到几十分钟，
	// HTTP 会超时，前端表现就是「点了没反应」。这里立即返回 job id，
	// 后台执行，前端轮询 /api/jobs 看进度。
	if name == "daily" || name == "weekly" || name == "cloud-practice" || name == "gallery-publish" {
		job, err := s.startJob(id, name)
		if err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{
			"async": true,
			"job":   job,
			"msg":   taskLabel(name) + " 已在后台执行，可在日志区查看进度",
		})
		return
	}

	// 除「保活/检查/任务列表」外，其他任务都要用华为云会话。
	// 账号离线时先自动账密登录一次，避免用户点完只看到一堆 401。
	// 保活本身就会尝试续期，不必在这里抢跑（否则会重复开浏览器）。
	// GitCode 登录不需要华为云会话 —— 它用的是 GitCode 自己的账密，
	// 走独立的 gitcode_profile。之前没排除它，导致点「绑定GitCode」会先
	// 触发一次华为云自动登录（30-60 秒），用户以为卡死了。
	if name != "keepalive" && name != "tasks" && name != "gitcode" {
		alive, _, _ := s.probeAccount(id)
		svcLog("[run] %s 「%s」会话检查: alive=%v（耗时 %s）",
			id, taskLabel(name), alive, time.Since(startAt).Round(time.Millisecond))
		if !alive {
			svcLog("[run] %s 「%s」账号离线，开始自动登录（可能需要 30-60 秒）",
				id, taskLabel(name))
			ok, msg := s.autoLogin(id, "点击「"+taskLabel(name)+"」时发现离线")
			svcLog("[run] %s 「%s」自动登录结果: ok=%v msg=%s",
				id, taskLabel(name), ok, msg)
			if !ok {
				writeJSON(w, map[string]any{
					"error":             "账号离线，自动登录失败：" + msg,
					"auto_login_failed": true,
				})
				return
			}
		}
	}

	svcLog("[run] %s 「%s」开始执行任务体", id, taskLabel(name))

	// keepalive 必须**在 s.mu 之外**执行。
	//
	// 它内部会调 autoLogin，而 autoLogin 要用 withAccount 保存会话。
	// Go 的 sync.Mutex 不可重入 —— 包在 withAccount 里会自锁死，
	// 表现为日志停在「触发账密登录」之后没有任何输出，而 Camoufox
	// 那边其实已经登录成功了（实测卡死 2 分钟以上，会话产物是新的
	// 但 cookies.json 一直没更新）。
	if name == "keepalive" {
		// 先看会话还在不在；在就直接返回，不必开浏览器。
		//
		// 【这次会话检查必须在账号上下文里做】
		//
		// KeepAlive → huaweiSession() → huawei.New("") → config.CookieFile()，
		// 而 CookieFile() 读的是**进程级全局** config.accountID。
		// 早先这里在 s.mu 之外直接调 task.KeepAlive，全局 accountID 还是
		// 上一个任务留下的值 —— 于是「保活账号 A」实际检查的是
		// 别的账号的 cookie，并把那个账号的会话当成自己的。
		//
		// 实测症状（2026-11-02 10:19）：三个账号的保活并发进来，
		// 账号 A 登录成功后，它的 cookies.json 被写进了
		// 账号 B 的 state 目录，两个号在面板上显示成同一个人
		// （同用户名、同积分）。
		//
		// 用 TryLock 而不是阻塞版：拿不到锁说明有别的账号的长任务在跑，
		// 此时不能瞎猜，直接回「忙，稍后再试」，绝不读别人的 cookie。
		var res *task.KeepAliveResult
		var lockErr error
		if !s.withAccountTry(id, func() any {
			r, err := task.KeepAlive(true, 0)
			if err != nil {
				r = &task.KeepAliveResult{After: "expired", Message: err.Error()}
			}
			res, lockErr = r, err
			return nil
		}) {
			// 锁被占：不要退回读全局状态的路径，明确告诉用户稍后再试。
			// 报「忙」比报一个错的「已在线」安全得多。
			writeJSON(w, map[string]any{
				"before":    "",
				"after":     "busy",
				"refreshed": false,
				"message":   "有任务正在执行，账号上下文被占用，请几秒后重试",
			})
			return
		}
		_ = lockErr
		if res.After != "alive" {
			// 登录本身不需要账号上下文（Camoufox 按手机号开独立会话，
			// 写回时 autoLogin 内部会用 withAccountTry 拿锁），所以放锁外。
			ok, msg := s.autoLogin(id, "保活检查发现会话失效")
			if ok {
				res.After = "alive"
				res.Refreshed = true
				res.Message = "会话失效，已自动账密登录"
			} else {
				res.Message = "会话失效，自动登录失败: " + msg
			}
		}
		writeJSON(w, map[string]any{
			"before":    res.Before,
			"after":     res.After,
			"refreshed": res.Refreshed,
			"username":  res.Username,
			"message":   res.Message,
		})
		return
	}

	// ── 纯查询类任务：完全不需要全局锁 ──
	//
	// 为什么能做到：config.SetAccount 是进程级全局变量，CookieFile() 和
	// UserAgent() 都从它推导路径，所以常规代码必须先拿 s.mu 切上下文。
	// 但 huawei.NewForAccount(dir) 直接接收账号目录，不碰任何全局状态 ——
	// 于是「任务」「积分」这类 1 秒的纯 HTTP 查询可以并发执行，
	// 完全不受周常/保活这类长任务影响。
	//
	// 早先这里是 withAccountTry：拿不到锁就报「账号上下文被占用」。
	// 那只是把「排队 10 分钟」换成了「直接失败」，用户还是查不了。
	// 现在真正绕开锁，任何时候点都能秒回。
	if name == "tasks" || name == "beans" || name == "session" ||
		name == "harmony-tasks" || name == "harmony-star" || name == "harmony-daily" ||
		name == "harmony-star-run" || name == "labs" {
		stateDir := filepath.Join(config.Root(), "accounts", id, "state")
		sess, err := huawei.NewForAccount(stateDir)
		if err != nil {
			writeJSON(w, map[string]any{"error": "读取会话失败: " + err.Error()})
			return
		}

		// 鸿蒙实践中心的纯协议任务只碰 harmonybp 域，和其它长任务互不干扰。
		switch name {
		case "harmony-tasks":
			list, err := task.HarmonyTasks(sess)
			if err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			out := make([]map[string]any, 0, len(list))
			for _, t := range list {
				out = append(out, map[string]any{
					"task_key": t.TaskKey,
					"name":     t.Name,
					"points":   t.Points,
					"status":   t.Status,
					"done":     t.Done,
				})
			}
			writeJSON(w, map[string]any{"tasks": out})
			return

		case "harmony-star":
			// 只读：查 GitCode 绑定 + Star 任务状态
			res, err := task.HarmonyStarStatus(sess)
			if err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, res)
			return

		case "harmony-star-run":
			// 执行 Star：挑仓库 → POST /api/v2/projects/<id>/star → 触发华为云核验
			res, err := task.RunHarmonyStar(sess, stateDir)
			if err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, res)
			return

		case "harmony-daily":
			res, err := task.RunHarmonyDwell(sess, 120)
			if err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, res)
			return

		case "labs":
			// 只读：列出有剩余免费名额的实验
			labs, err := task.ListLabs(false, filepath.Join(config.Root(), "accounts", id, "state", "cookies.json"), 12)
			if err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			free := make([]map[string]any, 0, 64)
			for _, l := range labs {
				if l.FreeNum <= 0 {
					continue
				}
				free = append(free, map[string]any{
					"id":      l.ID,
					"title":   l.Title,
					"free":    l.FreeNum,
					"price":   l.Price,
					"level":   l.Level,
					"minutes": l.Times / 60,
				})
			}
			sort.Slice(free, func(i, j int) bool {
				return free[i]["minutes"].(int) < free[j]["minutes"].(int)
			})
			writeJSON(w, map[string]any{"total": len(labs), "free": len(free), "labs": free})
			return
		}

		if name == "beans" {
			if acc.TaskEnabled(task.CodeArtsDailySign) {
				if sess, err := huawei.NewForAccount(stateDir); err == nil {
					if _, err := task.RefreshCodeArtsBalance(sess); err != nil {
						svcLog("[码道] 余额暂未更新：%v", err)
					}
				}
			}
			// 2026-11-23：用户点「积分」是**显式操作**，此刻现查新站并写缓存。
			// 用账号目录构造会话（不碰进程级全局 accountID，见 tasks 分支说明）。
			// 查询失败时回读缓存：缓存有值就显示缓存值并标 stale，
			// 没有缓存才报错 —— 避免会话抖动让面板积分直接消失。
			gs, gerr := huawei.NewGrowSessionForAccount(stateDir)
			if gerr != nil {
				writeJSON(w, map[string]any{"error": "读取会话失败：" + gerr.Error()})
				return
			}
			n, perr := gs.Points()
			if perr != nil {
				if e, ok := cachedPointsEntry(id); ok {
					writeJSON(w, map[string]any{
						"beans":     e.Points,
						"username":  "",
						"stale":     true,
						"cached_at": e.At.Format("2006-01-02 15:04"),
						"msg":       "现查失败（" + perr.Error() + "），显示 " + e.At.Format("01-02 15:04") + " 的缓存值",
					})
					return
				}
				writeJSON(w, map[string]any{"error": "读取新版成长中心积分失败：" + perr.Error()})
				return
			}
			storePointsEntry(id, n)
			uname := ""
			if u, uerr := gs.UserInfo(); uerr == nil {
				uname = u.DomainName
			}
			writeJSON(w, map[string]any{"beans": n, "username": uname})
			return
		}

		if name == "session" {
			info, err := task.SessionInfoFor(stateDir)
			if err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, info)
			return
		}

		// 2026-11-23：任务列表改走新版成长中心。
		// 旧 devdata 的 TasksByStar 已下线，会返回空列表 → 面板显示「没有任务」。
		//
		// 这里必须用 NewGrowSessionForAccount(stateDir)，不能用 NewGrowSession()：
		// 本分支刻意不拿全局锁、也不调 config.SetAccount，全局 accountID
		// 还停在上一个任务的值上。早先就是因此读到别的账号（或空）cookie，
		// Tasks() 返回未登录错误后被静默吞掉，落回旧接口得到空列表。
		if gs, gerr := huawei.NewGrowSessionForAccount(stateDir); gerr == nil {
			if tasks, terr := gs.Tasks(); terr == nil {
				list := make([]map[string]any, 0, len(tasks))
				for _, t := range tasks {
					done := t.Finished()
					completed := 0
					if t.CompletedTimes != nil {
						completed = *t.CompletedTimes
					}
					limit := 0
					if t.TaskLimit != nil {
						limit = *t.TaskLimit
					}
					list = append(list, map[string]any{
						"title":       t.Title,
						"tag":         t.TaskTag,
						"cycle":       t.CycleType,
						"degree":      cycleDegree(t.CycleType),
						"bonus":       t.Points,
						"done":        done,
						"times":       completed,
						"limit":       limit,
						"url":         t.URL,
						"description": t.Description,
						"category":    t.CategoryName,
					})
				}
				writeJSON(w, map[string]any{"tasks": list, "backend": "grow-new"})
				return
			} else {
				// 旧接口已下线，不要再拿它兜底：TasksByStar 返回空列表会让
				// 前端显示「没有任务」，把会话问题伪装成「这个号没任务」。
				writeJSON(w, map[string]any{
					"error":   "读取新版成长中心任务失败：" + terr.Error(),
					"backend": "grow-new",
				})
				return
			}
		} else {
			writeJSON(w, map[string]any{
				"error":   "读取会话失败：" + gerr.Error(),
				"backend": "grow-new",
			})
			return
		}
	}

	result := s.withAccount(id, func() any {
		switch name {
		case "sign":
			// 2026-11-23：签到改走新版成长中心。
			// 旧 devdata 的 AutoSign 已下线：查询阶段就返回 HTTP 500
			// `The sign-in behavior is bound to more than one mission.`，
			// 面板点「签到」永远报错。新站 /user/sign-in 幂等，重复点无副作用。
			res, err := s.growSign()
			if err != nil {
				return map[string]any{"error": err.Error()}
			}
			res["already_signed"] = res["already"] == true || res["signed"] == true
			return res

		case "codearts_sign":
			sess, err := huawei.New("")
			if err != nil {
				return map[string]any{"error": err.Error()}
			}
			res, err := task.RunCodeArtsSign(sess)
			if err != nil {
				return map[string]any{"error": err.Error()}
			}
			return res

		case "devspace":
			res, err := task.TrackDevSpace()
			if err != nil {
				return map[string]any{"error": err.Error()}
			}
			return res

		case "lab":
			// 跑云实验：读 data/lab_record.txt 作为过程记录。
			//
			// 自动挑实验：先查当天还有免费名额的实验，挑时长最短的那个。
			// 原来固定跑 2325，名额用完时点「开始实验」不报错但会卡住或扣点，
			// 表现成「每周实践一个实验」一直不完成。
			rec, err := os.ReadFile(filepath.Join(config.DataDir(), "lab_record.txt"))
			if err != nil {
				return map[string]any{"error": "缺少实验过程记录 data/lab_record.txt"}
			}

			labID := config.DefaultLabID
			picked := ""
			if lab, perr := task.PickFreeLab(false, config.CookieFile(), config.DefaultLabID); perr == nil {
				labID = lab.ID
				picked = fmt.Sprintf("%s（id=%d，剩余名额 %d）", lab.Title, lab.ID, lab.FreeNum)
			} else {
				svcLog("[lab] 自动挑选实验失败，回退到默认 %d: %v", labID, perr)
			}

			res, err := task.RunLabTask(task.LabOptions{
				LabID:      labID,
				RecordText: strings.TrimSpace(string(rec)),
				Headless:   true,
				End:        true,
				Timeout:    600,
			})
			if err != nil {
				return map[string]any{"error": err.Error(), "lab_id": labID, "picked": picked}
			}
			res["picked"] = picked
			return res

		case "blog":
			// 发布文章：读 data/blog_post.md，标题从首个 # 标题推导。
			raw, err := os.ReadFile(filepath.Join(config.DataDir(), "blog_post.md"))
			if err != nil {
				return map[string]any{"error": "缺少文章 data/blog_post.md"}
			}
			title, content := parseBlogMarkdown(string(raw))
			if title == "" {
				return map[string]any{"error": "文章缺少 # 标题"}
			}
			res, err := task.PublishBlogAPI(title, summarize(content, 100), content, false, nil)
			if err != nil {
				return map[string]any{"error": err.Error()}
			}
			return res

		case "gitcode":
			// 手动登录 GitCode（前端按钮）。
			// 用账号里存的 GitCode 账密自动登录；没存过就报错让用户先设置。
			if acc.GitCodeUser == "" || acc.GitCodePass == "" {
				return map[string]any{"error": "未设置 GitCode 账密，请先填写"}
			}
			res, err := task.LoginGitCodeAuto(acc.GitCodeUser, acc.GitCodePass, 180)
			if err != nil {
				return map[string]any{"error": err.Error()}
			}
			// 登录成功后把会话同步到账号 state 目录（LoginGitCodeAuto 存的是当前账号目录）
			//
			// 顺手抓一次真实用户名并写回账号。
			//
			// 为什么必须自动抓：GitCode 允许用手机号/邮箱登录，
			// 用户填手机号也能登录成功，但绑定接口要的是用户名，
			// 传手机号会 404「gitcode user not found」。
			// 让用户自己去个人主页复制用户名是多余的成本 ——
			// 账号设置页上明明写着。
			//
			// 抓取失败不影响登录结果，只记在返回里让前端提示。
			// 优先直接复用 LoginGitCodeAuto 从 localStorage 读出的真实用户名（零额外耗时）；
			// 仅当未拿到有效用户名（或像手机号/邮箱）时，才再启无头浏览器访问 setting/account 补抓。
			u, _ := res["username"].(string)
			u = strings.TrimPrefix(strings.TrimSpace(u), "@")
			needFetch := u == "" || strings.Contains(u, "@") || textutil.LooksLikePhone(u)
			if needFetch {
				if fu, uerr := task.FetchGitCodeUsername(); uerr == nil && fu != "" {
					u = fu
				} else if uerr != nil {
					res["username_error"] = uerr.Error()
				}
			}
			if u != "" {
				res["gitcode_username"] = u
				if u != acc.GitCodeUser {
					_ = s.store.Update(id, func(a *account.Account) {
						a.GitCodeUser = u
						// 用户名变了，旧绑定状态作废
						a.GitCodeBindState = ""
						a.GitCodeBindMsg = ""
					})
					res["username_updated"] = true
					res["previous_username"] = acc.GitCodeUser
				}
			}
			return res

		case "bindgitcode":
			return s.runSiteOAuthBind(id, acc, task.HohBindGitCodeOAuth)

		case "harmony-bind":
			return s.runSiteOAuthBind(id, acc, task.HarmonyBindGitCode)

		case "aidev-bind":
			return s.runSiteOAuthBind(id, acc, task.AidevBindGitCode)

		case "event":
			// 开发者赛事：报名 + 提交作品。
			// 走完整链路（列表 → 报名表 → 作品提交页 → 上传 zip），
			// 详见 internal/task/event.go 的说明。
			zipPath := filepath.Join(config.DataDir(), "work_upload.zip")
			res, err := task.RunEventTask(task.EventOptions{
				WorkZip:  zipPath,
				Headless: true,
				Timeout:  300,
			})
			if err != nil {
				return map[string]any{"error": err.Error()}
			}
			return res

		case "issue":
			// 提 Issue：优先读 data/issue_feature.md，缺失时自动回退内置默认模板。
			// GitCode 会话失效时自动用存的账密重登一次再试。
			raw := loadIssueFeatureMarkdown()
			title, body := parseBlogMarkdown(raw)
			if title == "" {
				title = "功能建议"
			}
			res, err := task.CreateIssue(title, body, "feature", true, false)
			if err != nil && strings.Contains(err.Error(), "会话") {
				// 会话失效 → 自动重登
				if acc.GitCodeUser == "" || acc.GitCodePass == "" {
					return map[string]any{
						"error": "GitCode 会话失效，且未保存账密无法自动重登",
					}
				}
				if _, lerr := task.LoginGitCodeAuto(acc.GitCodeUser, acc.GitCodePass, 180); lerr != nil {
					return map[string]any{"error": "GitCode 自动重登失败: " + lerr.Error()}
				}
				// 重登后重试一次
				res, err = task.CreateIssue(title, body, "", true, false)
			}
			if err != nil {
				return map[string]any{"error": err.Error()}
			}
			return res

		case "star":
			// 给组织下第一个还没 star 过的仓库点 Star。
			// 会话失效时用存的账密重登一次再试。
			//
			// 判据不能只看 "会话" —— 实际错误是
			// `star 接口 HTTP 401: {"error_code":420,...}` 或
			// `HTTP 401 {"error_code":420,"error_code_name":"NOT_LOGIN_ERROR"}`
			// 里根本没有「会话」两个字，早先的 Contains(err, "会话") 匹配不上，
			// 重登兜底等于没写。
			res, err := task.StarRepo(false)
			if err != nil && looksLikeSessionExpired(err) {
				if acc.GitCodeUser == "" || acc.GitCodePass == "" {
					return map[string]any{
						"error": "GitCode 会话失效，且未保存账密无法自动重登",
					}
				}
				if _, lerr := task.LoginGitCodeAuto(acc.GitCodeUser, acc.GitCodePass, 180); lerr != nil {
					return map[string]any{"error": "GitCode 自动重登失败: " + lerr.Error()}
				}
				res, err = task.StarRepo(false)
			}
			if err != nil {
				return map[string]any{"error": err.Error()}
			}
			return res

		case "eventjoin":
			// 报名一个进行中的开发者活动
			res, err := task.JoinEvent(false)
			if err != nil {
				return map[string]any{"error": err.Error()}
			}
			return res

		case "grape":
			// Star 开源项目 Grape 代码仓（新清单一次性 +50）。
			// 判据在成长中心，绑定态在实践中心 /api/github/status；
			// 没绑 GitHub 会如实返回 need_bind，不伪造成功。
			res, err := task.StarGrapeRepo(false)
			if err != nil {
				return map[string]any{"error": err.Error()}
			}
			return res

		case "ict":
			// 报名华为 ICT 大赛创新赛（新清单一次性 +350）。
			// 只做只读探测：报名/实名为人工步骤，这里如实回报当前卡在哪一步。
			res, err := task.ICTInnovationStatus(false)
			if err != nil {
				return map[string]any{"error": err.Error()}
			}
			return res

		case "daily":
			return s.runDaily()

		case "weekly":
			return s.runWeekly()

		case "gallery-publish":
			// 作品展览馆发布（每月一次，+200 积分）。
			// 全流程走 AI DevSpace 对话：生成作品 → 装 skill →
			// GitCode 授权 → 选活动 → 发布。
			res, err := task.RunGalleryPublish(task.GalleryOptions{})
			if err != nil {
				return map[string]any{"error": err.Error()}
			}
			return map[string]any{"ok": true, "msg": "作品已发布", "detail": res}

		default:
			return map[string]any{"error": "unknown task"}
		}
	})

	// 记录执行时间
	if m, ok := result.(map[string]any); ok {
		if _, hasErr := m["error"]; !hasErr {
			s.store.MarkTask(id, name)
		}
	}
	// 记一条执行日志：任务名 + 结果摘要，方便从 service 日志回溯
	if m, ok := result.(map[string]any); ok {
		elapsed := time.Since(startAt).Round(time.Second)
		if e, hasErr := m["error"]; hasErr {
			svcLog("[task] %s 执行「%s」失败（%s）: %v", id, taskLabel(name), elapsed, e)
		} else if steps, hasSteps := m["steps"].([]map[string]any); hasSteps {
			// 多步任务（日常/周常）：逐步打印，否则只知道「完成」不知道哪步做了什么
			svcLog("[task] %s 执行「%s」完成（%s）", id, taskLabel(name), elapsed)
			for _, st := range steps {
				ok, _ := st["ok"].(bool)
				mark := "✓"
				if !ok {
					mark = "✗"
				}
				svcLog("  %s %v: %v", mark, st["name"], st["msg"])
			}
		} else {
			summary := ""
			if msg, ok := m["msg"].(string); ok {
				summary = msg
			}
			svcLog("[task] %s 执行「%s」完成（%s）%s", id, taskLabel(name), elapsed, func() string {
				if summary == "" {
					return ""
				}
				return "：" + summary
			}())
		}
	}

	// 任务后刷新状态
	alive, username, remain := s.probeAccount(id)
	s.store.MarkChecked(id, alive, username, remain, "")

	// 2026-11-23：做完任务后现查一次积分写缓存（显式更新时机）。
	// 只对「产积分」的任务查：查询/工具类（tasks/beans/session/check/...）
	// 不产积分，查了也是原值。失败不报错 —— 缓存保持旧值即可。
	if pushWorthyTask(name) {
		refreshAccountBeans(id)
	}

	_ = acc
	writeJSON(w, result)
}

// handleNoVNC 把 /vnc/ 反向代理到本机的 noVNC（websockify :6080）。
//
// 为什么需要它：用户要在**浏览器里直接**操作服务器上的浏览器画面
// （过滑块验证码）。原生 VNC 要装客户端 + 开 SSH 隧道，对普通用户太重。
//
// 路径映射（关键：/websockify 必须原样保留）：
//
//	/vnc/            -> http://127.0.0.1:6080/vnc.html
//	/vnc/app/...     -> http://127.0.0.1:6080/app/...
//	/vnc/websockify  -> http://127.0.0.1:6080/websockify   ← WebSocket 升级点
//
// 踩过的坑：一开始把 /vnc 前缀整个剥掉，于是 /vnc/websockify 变成 /，
// websockify 认不出这个路径，直接 404，noVNC 报「无法连接到服务器」。
// 它的 WebSocket 端点固定是 /websockify，不能改也不能剥。
func (s *Server) handleNoVNC(w http.ResponseWriter, r *http.Request) {
	target := &url.URL{Scheme: "http", Host: "127.0.0.1:6080"}

	path := strings.TrimPrefix(r.URL.Path, "/vnc")
	// /websockify 挂在站点根上，没有 /vnc 前缀，TrimPrefix 不会动它
	if path == "" || path == "/" {
		path = "/vnc.html"
	}
	target.Path = path
	target.RawQuery = r.URL.RawQuery
	// 首页默认自动连接 + 自适应缩放，省得用户再点一次「连接」
	if path == "/vnc.html" && target.RawQuery == "" {
		target.RawQuery = "autoconnect=1&resize=scale&reconnect=1&reconnect_delay=2000"
	}

	proxy := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL = target
			req.Host = target.Host
			// WebSocket 升级依赖这两个头原样透传。
			// ReverseProxy 默认会处理 Upgrade，但 Director 里重建 URL 后
			// 必须保证 Connection/Upgrade 没被清掉。
			if req.Header.Get("Upgrade") != "" {
				req.Header.Set("Connection", "Upgrade")
			}
		},
		FlushInterval: -1, // WebSocket / 流式画面必须立即刷，不能缓冲
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			writeJSONStatus(w, http.StatusBadGateway, map[string]any{
				"error": "noVNC 未运行：" + err.Error(),
				"hint":  "在服务器执行 systemctl start hwcloud-novnc",
			})
		},
	}
	proxy.ServeHTTP(w, r)
}

// 为什么需要这个接口：GitCode 登录要过滑块，而浏览器跑在服务器的 Xvfb 上。
// 用户看不到画面就无从操作，也不知道端口和密码。以前这些信息只写在
// docs/VNC与验证码.md 里，用户卡住时根本想不到去翻文档。
//
// 返回字段：
//
//	available   VNC 是否可用（x11vnc 在监听）
//	port        端口（默认 5901）
//	password    密码明文。x11vnc 的 -rfbauth 文件是 DES 加密的，
//	            无法反解，所以这里读的是部署时写在环境变量或文件里的明文副本
//	password_source  密码从哪来（方便排障）
//	tunnel_cmd  SSH 隧道命令，前端直接展示给用户复制
//	display     对应的 X display
//
// 安全：这个接口在 requireAuth 后面，只有登录面板的管理员能读。
// VNC 本身只监听 127.0.0.1，外部必须经 SSH 隧道，所以密码即使泄露
// 也需要先有服务器 SSH 权限才能用。
func (s *Server) handleVNCInfo(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{
		"available": false,
		"port":      5901,
		"display":   ":99",
	}

	port := 5901
	if v := os.Getenv("HWLOGIN_VNC_PORT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			port = n
		}
	}
	out["port"] = port

	// 探测是否真的有进程在监听
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	conn, err := net.DialTimeout("tcp", addr, 800*time.Millisecond)
	if err != nil {
		out["hint"] = "VNC 未运行。在服务器上执行：systemctl start hwcloud-vnc"
		writeJSON(w, out)
		return
	}
	// 读 RFB 版本串确认是 VNC 而不是别的服务占了端口
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 12)
	n, _ := conn.Read(buf)
	_ = conn.Close()
	if n >= 4 && string(buf[:4]) != "RFB " {
		out["hint"] = fmt.Sprintf("端口 %d 被非 VNC 服务占用", port)
		writeJSON(w, out)
		return
	}
	out["available"] = true

	// 密码：优先环境变量，其次明文副本文件。
	// x11vnc.pass 是 DES 加密的，不能反解，所以部署脚本会另存一份明文。
	pass := os.Getenv("VNC_PASSWORD")
	src := "env:VNC_PASSWORD"
	if pass == "" {
		for _, p := range []string{
			"/etc/x11vnc.pass.txt",
			filepath.Join(config.Root(), "state", "vnc_password.txt"),
		} {
			if b, err := os.ReadFile(p); err == nil {
				pass = strings.TrimSpace(string(b))
				src = "file:" + p
				break
			}
		}
	}
	if pass != "" {
		out["password"] = pass
		out["password_source"] = src
	} else {
		out["password_source"] = "unknown"
		out["hint"] = "找不到 VNC 明文密码。可在服务器执行 " +
			"`x11vnc -storepasswd 新密码 /etc/x11vnc.pass` 重设，" +
			"并把明文写入 /etc/x11vnc.pass.txt 供面板读取"
	}

	// SSH 隧道命令。用 r.Host 的主机名部分，避免写死 IP。
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	out["tunnel_cmd"] = fmt.Sprintf("ssh -L %d:127.0.0.1:%d root@%s", port, port, host)
	out["connect_to"] = fmt.Sprintf("127.0.0.1:%d", port)
	// 浏览器直连地址：不用装客户端、不用开隧道
	out["web_url"] = "/vnc/"
	// 探测 noVNC 是否在跑
	if c2, err := net.DialTimeout("tcp", "127.0.0.1:6080", 500*time.Millisecond); err == nil {
		_ = c2.Close()
		out["web_available"] = true
	} else {
		out["web_available"] = false
		out["web_hint"] = "网页版 VNC 未运行：在服务器执行 systemctl start hwcloud-novnc"
	}

	writeJSON(w, out)
}

// handleCaptcha 取一张新的图片验证码。
func (s *Server) handleCaptcha(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "missing id", 400)
		return
	}
	acc, ok := s.store.Get(id)
	if !ok {
		writeJSON(w, map[string]any{"error": "账号不存在"})
		return
	}
	// 必须包在 withAccount 里：FetchCaptcha 内部会写 cookies/meta/fp，
	// 而写入路径走 config.StateDir()，读的是进程级全局的当前账号 ID。
	// 不包的话 cookie 会落到全局 state/ 或别的账号目录，覆盖别人的会话。
	var res any
	var fetchErr error
	s.withAccount(id, func() any {
		res, fetchErr = task.FetchCaptcha(id, acc.Phone, acc.Password)
		return nil
	})
	if fetchErr != nil {
		writeJSON(w, map[string]any{"error": fetchErr.Error()})
		return
	}
	writeJSON(w, res)
}

// handleCaptchaImage 代理验证码图片，避免前端直连华为域名。
func (s *Server) handleCaptchaImage(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "missing id", 400)
		return
	}
	data, ct, err := task.CaptchaImage(id)
	if err != nil {
		http.Error(w, err.Error(), 404)
		return
	}
	if ct == "" {
		ct = "image/png"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-store")
	w.Write(data)
}

// handleCaptchaSubmit 校验图片验证码，通过后完成登录（含信任设备）。
// handleCaptchaAuto 用打码服务自动识别图片验证码。
func (s *Server) handleCaptchaAuto(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "missing id", 400)
		return
	}
	var res *task.PureLoginResult
	raw := s.withAccount(id, func() any {
		rr, err := task.AutoSolveCaptcha(id)
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		res = rr
		return nil
	})
	if m, ok := raw.(map[string]any); ok {
		if e, ok := m["error"]; ok {
			writeJSON(w, map[string]any{"error": e})
			return
		}
	}
	if res == nil {
		writeJSON(w, map[string]any{"error": "自动识别失败"})
		return
	}
	writeJSON(w, res)
}

func (s *Server) handleCaptchaSubmit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req struct {
		ID      string `json:"id"`
		Code    string `json:"code"`
		SMSCode string `json:"sms_code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if req.ID == "" {
		writeJSON(w, map[string]any{"error": "missing id"})
		return
	}

	// 下面所有 task 调用都必须包在 withAccount 里。
	// CaptchaSubmit / LoginWithCaptcha 内部会写 cookies/meta/hwid_cas_sid，
	// 写入路径读的是进程级全局的当前账号 ID —— 不包就会串号。

	// 第一次：只校验图片码
	if req.SMSCode == "" {
		var res any
		var err1 error
		s.withAccount(req.ID, func() any {
			res, err1 = task.CaptchaSubmit(req.ID, req.Code)
			return nil
		})
		if err1 != nil {
			writeJSON(w, map[string]any{"error": err1.Error()})
			return
		}
		if r, ok := res.(*task.PureLoginResult); ok && r.Stage != "captcha_ok" {
			writeJSON(w, res)
			return
		}
		// 图片码过了，接着提交账密（可能返回 need_sms）
		var login any
		var err2 error
		s.withAccount(req.ID, func() any {
			login, err2 = task.LoginWithCaptcha(req.ID, "")
			return nil
		})
		if err2 != nil {
			writeJSON(w, map[string]any{"error": err2.Error()})
			return
		}
		writeJSON(w, login)
		return
	}

	// 第二次：带短信码完成登录
	var login *task.PureLoginResult
	var err3 error
	s.withAccount(req.ID, func() any {
		login, err3 = task.LoginWithCaptcha(req.ID, req.SMSCode)
		return nil
	})
	if err3 != nil {
		writeJSON(w, map[string]any{"error": err3.Error()})
		return
	}
	if login.Stage == "done" {
		s.store.MarkChecked(req.ID, true, login.Username, 0, "")
		_ = s.store.Update(req.ID, func(a *account.Account) {
			a.Trusted = true
			a.TrustedAt = time.Now().Format("2006-01-02 15:04:05")
			a.HwidCasSid = login.Sid
		})
	}
	writeJSON(w, login)
}

// ===== csc 滑块验证 =====

// handleCsc 取滑块验证参数。
func (s *Server) handleCsc(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "missing id", 400)
		return
	}
	// 优先用待定账号，其次用已入库账号
	var phone, password string
	if p, ok := s.pendingGet(id); ok {
		phone, password = p.LoginAccount, p.Password
		if phone == "" {
			phone = p.Phone
		}
	} else if acc, ok := s.store.Get(id); ok {
		phone, password = resolveLoginTarget(*acc), acc.Password
	} else {
		writeJSON(w, map[string]any{"error": "账号不存在"})
		return
	}
	// 在账号上下文里执行，保证指纹/cookie 落到 accounts/<id>/state/
	var res *task.CscChallenge
	raw := s.withAccount(id, func() any {
		r, err := task.FetchCsc(id, phone, password)
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		res = r
		return nil
	})
	if m, ok := raw.(map[string]any); ok {
		if e, ok := m["error"]; ok {
			writeJSON(w, map[string]any{"error": e})
			return
		}
	}
	if res == nil {
		writeJSON(w, map[string]any{"error": "获取验证参数失败"})
		return
	}
	writeJSON(w, res)
}

// handleCscSDK 代理华为验证码 SDK，避免前端跨域。
func (s *Server) handleCscSDK(w http.ResponseWriter, r *http.Request) {
	data, ct, err := task.CscSDK()
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Write(data)
}

// handleCscSubmit 用滑块 validate 完成登录。
func (s *Server) handleCscSubmit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req struct {
		ID       string `json:"id"`
		Validate string `json:"validate"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if req.ID == "" || req.Validate == "" {
		writeJSON(w, map[string]any{"error": "缺少 id 或 validate"})
		return
	}

	// 在账号上下文里执行，cookie / sid 才会写到 accounts/<id>/state/
	var res *task.PureLoginResult
	raw := s.withAccount(req.ID, func() any {
		r, err := task.CscSubmit(req.ID, req.Validate)
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		res = r
		return nil
	})
	if m, ok := raw.(map[string]any); ok {
		if e, ok := m["error"]; ok {
			writeJSON(w, map[string]any{"error": e})
			return
		}
	}
	if res == nil {
		writeJSON(w, map[string]any{"error": "登录未返回结果"})
		return
	}
	if res.Stage == "done" {
		// 登录成功：如果这是待定账号，现在才真正入库
		id, err := s.completePendingLogin(req.ID, res.Username)
		if err != nil {
			writeJSONStatus(w, http.StatusInternalServerError, map[string]any{"error": "保存登录会话失败: " + err.Error()})
			return
		}
		req.ID = id
		s.store.MarkChecked(req.ID, true, res.Username, 0, "")
		_ = s.store.Update(req.ID, func(a *account.Account) {
			a.Trusted = true
			a.TrustedAt = time.Now().Format("2006-01-02 15:04:05")
			a.HwidCasSid = res.Sid
		})
		writeJSON(w, res)
		return
	}

	// 滑块已过、需要短信：直接自动发码，用户不用再点「发送短信」
	if res.Stage == "need_sms" {
		var smsRes *task.PureLoginResult
		s.withAccount(req.ID, func() any {
			r, err := task.CscSendSMS(req.ID)
			if err == nil {
				smsRes = r
			}
			return nil
		})
		msg := "验证通过，短信已发送"
		sent := false
		if smsRes != nil {
			sent = smsRes.NeedSMS
			if !sent {
				msg = "验证通过，但短信发送失败：" + smsRes.Message
			}
		}
		writeJSON(w, map[string]any{
			"stage":    "need_sms",
			"need_sms": true,
			"sms_sent": sent,
			"message":  msg,
		})
		return
	}

	writeJSON(w, res)
}

// handleCscSMS 滑块通过后发送短信。
func (s *Server) handleCscSMS(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	smsCode := r.URL.Query().Get("sms_code")
	if id == "" {
		http.Error(w, "missing id", 400)
		return
	}

	if smsCode != "" {
		// 在账号上下文里执行，cookie / sid 才会写到 accounts/<id>/state/
		var res *task.PureLoginResult
		raw := s.withAccount(id, func() any {
			r, err := task.CscSubmitSMS(id, smsCode)
			if err != nil {
				return map[string]any{"error": err.Error()}
			}
			res = r
			return nil
		})
		if m, ok := raw.(map[string]any); ok {
			if e, ok := m["error"]; ok {
				writeJSON(w, map[string]any{"error": e})
				return
			}
		}
		if res == nil {
			writeJSON(w, map[string]any{"error": "登录未返回结果"})
			return
		}
		if res.Stage == "done" {
			s.store.MarkChecked(id, true, res.Username, 0, "")
			_ = s.store.Update(id, func(a *account.Account) {
				a.Trusted = true
				a.TrustedAt = time.Now().Format("2006-01-02 15:04:05")
				a.HwidCasSid = res.Sid
			})
		}
		writeJSON(w, res)
		return
	}

	var res2 *task.PureLoginResult
	raw2 := s.withAccount(id, func() any {
		r, err := task.CscSendSMS(id)
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		res2 = r
		return nil
	})
	if m, ok := raw2.(map[string]any); ok {
		if e, ok := m["error"]; ok {
			writeJSON(w, map[string]any{"error": e})
			return
		}
	}
	if res2 == nil {
		writeJSON(w, map[string]any{"error": "发送短信失败"})
		return
	}
	writeJSON(w, res2)
}

// handleSystem 返回系统信息。
func (s *Server) handleSystem(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{
		"time":     time.Now().Format("2006-01-02 15:04:05"),
		"platform": runtime.GOOS + "/" + runtime.GOARCH,
		"root":     config.Root(),
	}
	if st, err := os.Stat(config.CookieFile()); err == nil {
		out["cookies_mtime"] = st.ModTime().Format("2006-01-02 15:04:05")
	}
	writeJSON(w, out)
}

// handleLogs 返回日志内容。
func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	id := r.URL.Query().Get("id")
	if name == "" {
		name = "service.log"
	}
	if strings.Contains(name, "..") || strings.ContainsAny(name, "/\\") {
		http.Error(w, "invalid name", 400)
		return
	}

	var base string
	if id != "" {
		base = filepath.Join(s.store.AccountDir(id), "logs")
	} else {
		base = filepath.Join(config.Root(), "logs")
	}
	p := filepath.Join(base, name)

	data, err := os.ReadFile(p)
	if err != nil {
		writeJSON(w, map[string]any{"lines": []string{}, "entries": recentStructuredLogs(300), "error": "日志文件不存在: " + name})
		return
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) > 300 {
		lines = lines[len(lines)-300:]
	}
	writeJSON(w, map[string]any{"lines": lines, "entries": recentStructuredLogs(300), "file": name})
}

// handleTimers 返回定时任务信息。
func (s *Server) handleTimers(w http.ResponseWriter, r *http.Request) {
	// 现在使用内置调度器V2，不再依赖 systemd timer
	status := s.schedulerV2.GetStatus()
	status["platform"] = runtime.GOOS
	status["note"] = "使用面板内置调度器（支持多账号独立调度）"
	writeJSON(w, status)
}

// ===== 认证接口 =====

// handleAuthState 返回认证状态。
func (s *Server) handleAuthState(w http.ResponseWriter, r *http.Request) {
	// 账号表损坏时如实报告，前端显示修复提示而不是「请创建管理员」。
	// 如果这里回 need_setup=true，用户会以为可以重新初始化，
	// 而 setup 接口其实会拒绝 —— 前后端行为不一致。
	if err := s.auth.broken(); err != nil {
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{
			"error":  "面板账号数据损坏：" + err.Error(),
			"broken": true,
		})
		return
	}

	setup := s.auth.hasUsers()
	username := ""
	expire := ""
	if c, err := r.Cookie(cookieName); err == nil {
		if u, ok := s.auth.lookup(c.Value); ok {
			username = u
			if t, ok := s.auth.expireInfo(c.Value); ok {
				expire = t.Format("2006-01-02 15:04:05")
			}
		}
	}
	writeJSON(w, map[string]any{
		"need_setup": !setup,
		"logged_in":  username != "",
		"username":   username,
		"expire_at":  expire,
	})
}

// handleAuthSetup 首次创建管理员账号。
func (s *Server) handleAuthSetup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	// 账号表损坏时拒绝初始化（fail closed），不能把损坏当成「没有用户」
	if err := s.auth.broken(); err != nil {
		http.Error(w, "面板账号数据损坏，拒绝初始化："+err.Error(),
			http.StatusInternalServerError)
		return
	}

	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if len(req.Username) < 3 {
		writeJSONStatus(w, http.StatusBadRequest,
			map[string]any{"error": "用户名至少 3 位"})
		return
	}
	if len(req.Password) < 6 {
		writeJSONStatus(w, http.StatusBadRequest,
			map[string]any{"error": "密码至少 6 位"})
		return
	}

	// setup 内部用 setupMu 串行化「检查 + 创建」，消除 TOCTOU：
	// 原来 hasUsers() 与 addUser() 是两次独立加锁，两个并发请求都能通过检查。
	if err := s.auth.setup(req.Username, req.Password); err != nil {
		writeJSONStatus(w, http.StatusConflict, map[string]any{"error": err.Error()})
		return
	}

	tok := s.auth.issue(req.Username)
	setCookie(w, r, tok)
	svcLog("[auth] 管理员账号已创建: %s（来自 %s）", req.Username, clientIP(r))
	writeJSON(w, map[string]any{"ok": true, "username": req.Username})
}

// handleAuthLogin 登录。
func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	if !s.auth.hasUsers() {
		writeJSON(w, map[string]any{"error": "未初始化", "need_setup": true})
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if !s.auth.check(req.Username, req.Password) {
		fmt.Printf("[auth] 登录失败: %s（来自 %s）\n", req.Username, clientIP(r))
		writeJSON(w, map[string]any{"error": "账号或密码错误"})
		return
	}
	tok := s.auth.issue(req.Username)
	setCookie(w, r, tok)
	fmt.Printf("[auth] 登录成功: %s（来自 %s）\n", req.Username, clientIP(r))
	writeJSON(w, map[string]any{"ok": true, "username": req.Username})
}

// handleAuthLogout 退出登录。
func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		s.auth.revoke(c.Value)
	}
	name, _, _, _, path, _ := cookieOpts()
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: "", Path: path, MaxAge: -1, HttpOnly: true,
	})
	writeJSON(w, map[string]any{"ok": true})
}

// handleAuthUsers 管理面板用户（仅登录后可用）。
func (s *Server) handleAuthUsers(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		s.auth.mu.RLock()
		names := make([]string, 0, len(s.auth.users))
		for k := range s.auth.users {
			names = append(names, k)
		}
		s.auth.mu.RUnlock()
		writeJSON(w, map[string]any{"users": names})
		return
	}

	// POST：新增用户
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if len(req.Username) < 3 || len(req.Password) < 6 {
		writeJSON(w, map[string]any{"error": "用户名至少 3 位，密码至少 6 位"})
		return
	}
	if err := s.auth.addUser(req.Username, req.Password); err != nil {
		writeJSON(w, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func setCookie(w http.ResponseWriter, r *http.Request, tok string) {
	name, maxAge, httpOnly, secure, path, sameSite := cookieOpts()
	isHTTPS := r != nil && (r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"))
	if !isHTTPS {
		secure = false
		sameSite = http.SameSiteLaxMode
	}
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    tok,
		Path:     path,
		MaxAge:   maxAge,
		HttpOnly: httpOnly,
		Secure:   secure,
		SameSite: sameSite,
	})
}

// ---------- Camoufox 浏览器登录 ----------
//
// 纯协议那条路（handleCsc）在真实风控下过不了：fp 是每次会话动态生成的，
// 复用旧值会被判「设备不安全」。这里改成调服务器上的 Camoufox 服务，
// 用真实 Firefox 生成指纹，实测能跳过滑块、直接走短信。

// handleCamoufoxHealth 探测 Camoufox 服务是否可用。
func (s *Server) handleCamoufoxHealth(w http.ResponseWriter, r *http.Request) {
	ok, info := task.CamoufoxHealth()
	writeJSON(w, map[string]any{
		"ok":     ok,
		"info":   info,
		"target": task.CamoufoxBase(),
	})
}

// handleCamoufoxLogout 关闭某个账号在 Camoufox 里开着的浏览器。
//
// 触发场景：用户关掉登录弹窗。典型是「等短信验证码等到一半不想等了」，
// 或者点错了账号。不关的话浏览器会一直占着 LOCK 和内存，
// 后续所有登录请求都排队，最终报「连接 Camoufox 服务失败」。
//
// 这是个清理动作，失败也不该让用户看到错误 —— 前端本来就不等它。
// 但日志要留痕，否则下次排查「为什么浏览器没退」又得猜。
func (s *Server) handleCamoufoxLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req struct {
		ID    string `json:"id"`
		Phone string `json:"phone"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}

	// 手机号优先从账号库里取，避免前端传错或传空
	phone := req.Phone
	if phone == "" && req.ID != "" {
		if acc, ok := s.store.Get(req.ID); ok {
			phone = resolveLoginTarget(*acc)
		}
	}
	if phone == "" {
		phone = req.ID
	}
	if phone == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "缺少账号"})
		return
	}

	if err := task.CamoufoxLogout(phone); err != nil {
		svcLog("[logout] %s 关闭 Camoufox 会话失败: %v", phone, err)
		// 仍然返回 ok：前端是 fire-and-forget，报错只会干扰用户。
		writeJSON(w, map[string]any{"ok": true, "warning": err.Error()})
		return
	}
	svcLog("[logout] %s 已关闭 Camoufox 会话", phone)
	writeJSON(w, map[string]any{"ok": true})
}

// handleCamoufoxLogin 用 Camoufox 提交账密 / 短信码。
//
// 请求：{"id":"账号ID","password":"可选，覆盖","sms_code":"可选"}
// 返回：{"stage":"need_sms"|"done"|"failed", ...}
func (s *Server) handleCamoufoxLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req struct {
		ID       string `json:"id"`
		Phone    string `json:"phone"`
		Password string `json:"password"`
		SMSCode  string `json:"sms_code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}

	// 账号来源：待定账号优先，其次已入库账号，最后用请求里直接给的
	var phone, password string
	if p, ok := s.pendingGet(req.ID); ok {
		phone, password = p.LoginAccount, p.Password
		if phone == "" {
			phone = p.Phone
		}
	} else if acc, ok := s.store.Get(req.ID); ok {
		phone, password = resolveLoginTarget(*acc), acc.Password
	}
	if req.Phone != "" {
		phone = req.Phone
	}
	if req.Password != "" {
		password = req.Password
	}
	if phone == "" {
		writeJSON(w, map[string]any{"error": "缺少手机号"})
		return
	}
	if password == "" && req.SMSCode == "" {
		// 走到这里说明账号在库里但没有存密码（早期加的账号可能为空）。
		// 前端「重新登录」按钮会先检查 password_saved，正常不会到这。
		writeJSON(w, map[string]any{"error": "该账号没有保存密码，请用「添加账号」重新添加"})
		return
	}

	res, err := task.CamoufoxLogin(phone, password, req.SMSCode)
	if err != nil && (res == nil || res.Stage == "") {
		writeJSON(w, map[string]any{"error": err.Error()})
		return
	}
	if res == nil {
		writeJSON(w, map[string]any{"error": "登录服务未返回结果"})
		return
	}

	// 需要短信：这一轮先不落盘，等用户填码
	if res.Stage == "need_sms" {
		writeJSON(w, map[string]any{
			"stage":    "need_sms",
			"need_sms": true,
			"message":  "验证码已发送到手机",
		})
		return
	}

	// 到了短信环节但没观察到发码请求：不能骗用户说「已发送」，
	// 否则用户会一直等一条不存在的短信（实测踩过：单渠道账号
	// 没有「选择其他验证方式」链接，代码跳过切通道后直接报已发送）。
	if res.Stage == "sms_not_sent" {
		writeJSON(w, map[string]any{
			"stage": "sms_not_sent",
			"error": "短信未发出：页面没触发发码请求，请重试",
			"retry": true,
		})
		return
	}

	// 滑块没通过
	if res.Stage == "slider_failed" {
		writeJSON(w, map[string]any{
			"stage": "slider_failed",
			"error": "滑块验证未通过，请重试",
			"retry": true,
		})
		return
	}

	names := task.CamoufoxCookieNames(res)
	done := names["SSOTGC"] || names["CASTGC"]
	if !done {
		writeJSON(w, map[string]any{
			"stage":   "failed",
			"error":   "登录未完成（缺少 SSOTGC/CASTGC）",
			"missing": missingCookies(names),
		})
		return
	}

	// 成功：产物写进账号 state。
	//
	// 这里绝不能吞错。原来写的是 `if err != nil { _ = err }` —— 磁盘满或
	// 权限错误时用户看到「登录成功」，下一次任务却因为 state 里没有 cookie
	// 全部 401，而 service.log 里没有任何痕迹可查。
	// 登录成功但存不下来 = 登录失败，必须让用户看见。
	var saveArtifactErr error
	s.withAccount(req.ID, func() any {
		saveArtifactErr = task.SaveCamoufoxArtifacts(res)
		return nil
	})
	if saveArtifactErr != nil {
		svcLog("[login] %s 登录成功但保存会话失败: %v", req.ID, saveArtifactErr)
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{
			"stage": "failed",
			"error": "登录成功但保存会话失败: " + saveArtifactErr.Error(),
		})
		return
	}

	// 待定账号这时才真正入库
	id, completeErr := s.completePendingLogin(req.ID, "")
	if completeErr != nil {
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{"error": "保存登录会话失败: " + completeErr.Error()})
		return
	}
	req.ID = id
	// 用户名必须从会话里取，不能写手机号。
	//
	// 早先这里写的是 phone，于是 account.json 里 username 变成
	// 「13800138000」这种手机号，而面板卡片和「检查」按钮读的是
	// cookie 里的真实身份（yd_xxxxxxxxx）—— 两处对不上，用户看到
	// 一个号显示两种用户名，以为是串号。
	//
	// res 里没有 username，所以这里取一次 SessionInfo；取不到就留空，
	// 让下一次「检查」去填，不要拿手机号冒充。
	if uname := s.currentUsername(req.ID); uname != "" {
		s.store.MarkChecked(req.ID, true, uname, 0, "")
	} else {
		s.store.MarkChecked(req.ID, true, "", 0, "")
	}
	// Trusted 按 updateTrustBrowser 的真实结果写，不能无条件置 true：
	// 设备没被真正信任的话，下次登录还会弹验证码，界面却显示「已信任」，
	// 排查时会严重误导。
	_ = s.store.Update(req.ID, func(a *account.Account) {
		if res.Trusted {
			a.Trusted = true
			a.TrustedAt = time.Now().Format("2006-01-02 15:04:05")
		}
	})

	writeJSON(w, map[string]any{
		"stage":   "done",
		"message": "登录成功",
		"cookies": len(res.Cookies),
		"trusted": res.Trusted,
	})
}

// missingCookies 返回缺少的关键 cookie，便于前端提示。
func missingCookies(have map[string]bool) []string {
	var out []string
	for _, n := range []string{"SSOTGC", "CASTGC", "JSESSIONID", "hwid_cas_sid"} {
		if !have[n] {
			out = append(out, n)
		}
	}
	return out
}

// currentUsername 在账号上下文里读一次真实用户名。
//
// 必须走 withAccountTry：SessionInfo → huawei.New("") → config.CookieFile()
// 读的是进程级全局 accountID，不切上下文就会读到别的账号。
// 拿不到锁返回空串，调用方应把用户名留空，绝不用手机号顶替。
func (s *Server) currentUsername(id string) string {
	var uname string
	s.withAccountTry(id, func() any {
		if info, err := task.SessionInfo(); err == nil {
			if v, ok := info["username"].(string); ok {
				uname = v
			}
		}
		return nil
	})
	return uname
}

// autoLogin 用账号里存的凭据自动登录（外部入口，获取 loginMu）。
func (s *Server) autoLogin(id, reason string) (bool, string) {
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	return s.autoLoginLocked(id, reason)
}

// autoLoginLocked 在调用方已持有 loginMu 的前提下执行账密自动登录。
// Windows / 无 Camoufox 环境下走本机 Chrome 持久化 profile；
// Linux 显式配置了 HWCLOUD_CAMOUFOX 时走 Camoufox 服务。
func (s *Server) autoLoginLocked(id, reason string) (bool, string) {
	acc, ok := s.store.Get(id)
	if !ok {
		return false, "账号不存在"
	}
	if acc.Password == "" {
		return false, "未保存密码，无法自动登录"
	}
	if !acc.AutoKeepAliveOn() {
		svcLog("[自动登录] %s 已关闭自动保活，跳过账密重登", id)
		return false, "该账号已关闭自动保活，请手动点「Chrome 重登」"
	}

	if s.probeAccountTry(id) {
		return true, "会话已恢复"
	}

	// 失败冷却：同一账号 3 分钟内不连环重试
	s.loginFailMu.Lock()
	if t, ok := s.loginFailAt[id]; ok && time.Since(t) < 3*time.Minute {
		s.loginFailMu.Unlock()
		return false, "自动登录刚失败过，3 分钟后再试"
	}
	s.loginFailMu.Unlock()

	svcLog("[自动登录] %s 触发账密重登（%s）", id, reason)
	start := time.Now()

	markFail := func(msg string) (bool, string) {
		elapsed := time.Since(start).Round(time.Second)
		s.loginFailMu.Lock()
		s.loginFailAt[id] = time.Now()
		s.loginFailMu.Unlock()
		_ = s.store.Update(id, func(a *account.Account) {
			a.LastError = "自动登录失败: " + msg
		})
		svcLog("[自动登录] %s 失败（%s）：%s", id, elapsed, msg)
		return false, msg
	}

	// Linux 服务端显式配置 Camoufox 时走原 Camoufox；Windows 默认走本地 Chrome 账密登录。
	if runtime.GOOS != "windows" && strings.TrimSpace(os.Getenv("HWCLOUD_CAMOUFOX")) != "" {
		res, err := task.CamoufoxLogin(resolveLoginTarget(*acc), acc.Password, "")
		if err != nil && (res == nil || res.Stage == "") {
			return markFail(err.Error())
		}
		if res == nil {
			return markFail("登录服务未返回结果")
		}
		switch res.Stage {
		case "need_sms":
			return markFail("触发短信验证码，请手动登录")
		case "sms_not_sent":
			return markFail("短信未发出，请手动登录")
		case "slider_failed":
			return markFail("触发滑块验证，请手动登录")
		}
		names := task.CamoufoxCookieNames(res)
		if !names["SSOTGC"] && !names["CASTGC"] {
			return markFail("登录未完成（缺少会话凭据）")
		}
		var saveErr error
		saved := false
		for i := 0; i < 40; i++ {
			if s.withAccountTry(id, func() any {
				saveErr = task.SaveCamoufoxArtifacts(res)
				return nil
			}) {
				saved = true
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		if !saved {
			return markFail("保存会话失败：账号上下文正忙")
		}
		if saveErr != nil {
			return markFail("保存会话失败: " + saveErr.Error())
		}
		s.store.MarkChecked(id, true, s.currentUsername(id), 0, "")
		if res.Trusted {
			_ = s.store.Update(id, func(a *account.Account) {
				a.Trusted = true
				a.TrustedAt = time.Now().Format("2006-01-02 15:04:05")
			})
		}
		s.clearLoginCooldown(id)
		svcLog("[自动登录] %s 成功（耗时 %s）", id, time.Since(start).Round(time.Second))
		return true, "自动登录成功"
	}

	var cres *task.ChromeAutoLoginResult
	var cerr error
	ran := false
	target := resolveLoginTarget(*acc)
	for i := 0; i < 20; i++ {
		if s.withAccountTry(id, func() any {
			cres, cerr = task.ChromePasswordLogin(target, acc.Password, true, acc.Username)
			return nil
		}) {
			ran = true
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !ran {
		return markFail("账号上下文被其他任务占用")
	}
	if cerr != nil {
		return markFail(cerr.Error())
	}
	if cres == nil || !cres.OK {
		msg := "自动登录未成功"
		if cres != nil && cres.Message != "" {
			msg = cres.Message
		}
		return markFail(msg)
	}

	uname := cres.Username
	if uname == "" {
		uname = s.currentUsername(id)
	}
	s.store.MarkChecked(id, true, uname, 0, "")
	s.markAccountLiveCache(id, uname, "自动重登恢复成功", 0)
	_ = s.store.Update(id, func(a *account.Account) {
		if !a.Trusted {
			a.Trusted = true
			a.TrustedAt = time.Now().Format("2006-01-02 15:04:05")
		}
	})
	s.clearLoginCooldown(id)
	svcLog("[自动登录] %s 账密重登成功（%s，耗时 %s）", id, uname, time.Since(start).Round(time.Second))
	return true, "已通过账密自动重登"
}

// ensureAlive 在执行任务前确保账号在线；离线先试无感续期，仍失败再尝试自动账密登录。
func (s *Server) ensureAlive(id, reason string) (bool, string) {
	t0 := time.Now()
	alive, _, _ := s.probeAccount(id)
	if alive {
		return true, ""
	}
	var kaRes *task.KeepAliveResult
	var kaErr error
	s.loginMu.Lock()
	// 二次复核：排队等待 loginMu 期间，可能已被其他并发检查恢复在线。
	if aliveNow, _, _ := s.probeAccount(id); aliveNow {
		s.loginMu.Unlock()
		return true, ""
	}
	svcLog("[保活] %s 离线，先尝试续期恢复…", id)
	s.withAccount(id, func() any {
		kaRes, kaErr = task.KeepAliveActive(true, true, 0)
		return nil
	})
	s.loginMu.Unlock()
	if kaErr == nil && kaRes != nil && kaRes.After == "alive" {
		s.store.MarkChecked(id, true, kaRes.Username, 0, "")
		s.markAccountLiveCache(id, kaRes.Username, "续期恢复成功", 0)
		s.setOfflineAlerted(id, false)
		svcLog("[保活] %s 续期恢复成功（耗时 %s）", id, time.Since(t0).Round(time.Second))
		return true, ""
	}
	ok, msg := s.autoLogin(id, reason)
	if ok {
		s.setOfflineAlerted(id, false)
	}
	return ok, msg
}

func (s *Server) runMonthlyGallery() map[string]any {
	if !s.taskAllowed(config.AccountID(), huawei.TagPublishGallery) {
		return disabledTaskResult("展览馆发布")
	}
	r, err := task.RunGalleryPublish(task.GalleryOptions{})
	if err != nil {
		return map[string]any{
			"label": taskLabel("monthly"),
			"ok":    false,
			"msg":   err.Error(),
			"steps": []map[string]any{{"name": "展览馆发布", "ok": false, "msg": err.Error()}},
		}
	}
	return map[string]any{
		"label": taskLabel("monthly"),
		"ok":    true,
		"msg":   "作品已发布：" + r.WorkName,
		"steps": []map[string]any{{"name": "展览馆发布", "ok": true, "msg": r.WorkName + " → " + r.WorkURL, "detail": r}},
	}
}

func (s *Server) recordCycleSuccess(id, name string) {
	p := cycleGuardPath(s, id)
	g := loadCycleGuard(p)
	now := time.Now()
	switch name {
	case "weekly":
		if !s.allCycleTasksEnabled(id, "weekly") {
			return
		}
		g.WeeklyAttemptDay = now.Format("2006-01-02")
		g.WeeklyDoneISOWeek = isoWeekKey(now)
	case "monthly", "gallery-publish":
		if !s.taskAllowed(id, huawei.TagPublishGallery) {
			return
		}
		g.MonthlyAttemptDay = now.Format("2006-01-02")
		g.MonthlySubmittedMonth = now.Format("2006-01")
	default:
		return
	}
	_ = saveCycleGuard(p, g)
}

type catchupOutcome struct {
	Executed bool
	OK       bool
	Steps    []string
	Summary  string
}

func (s *Server) runPeriodicCatchup(accID string) catchupOutcome {
	out := catchupOutcome{OK: true}
	runWeekly := s.schedulerV2 == nil || s.schedulerV2.IsAutoSyncWeekly()
	runMonthly := s.schedulerV2 == nil || s.schedulerV2.IsAutoSyncMonthly()
	runWeekly = runWeekly && !s.cycleDisabled(accID, "weekly")
	runMonthly = runMonthly && !s.cycleDisabled(accID, "monthly")
	if !runWeekly && !runMonthly {
		return out
	}

	guardPath := cycleGuardPath(s, accID)
	guard := loadCycleGuard(guardPath)
	now := time.Now()
	today := now.Format("2006-01-02")
	parts := []string{}

	// 1) 周常检查与补齐
	if runWeekly {
		wDone, wHit, wTotal, wErr := s.accountBatchDone(accID, "weekly")
		if wErr != nil {
			svcLog("[周常] %s 状态查询失败，跳过顺带补跑：%v", accID, wErr)
		} else if wDone {
			svcLog("[周常] %s 本周任务已完成（%d/%d），跳过", accID, wHit, wTotal)
		} else if allow, why := shouldAutoRunWeekly(guard, now); !allow {
			svcLog("[周常] %s %s", accID, why)
		} else {
			out.Executed = true
			guard.WeeklyAttemptDay = today
			_ = saveCycleGuard(guardPath, guard)
			svcLog("[周常] %s 检测到本周有未完成项（%d/%d），开始顺带补齐…", accID, wHit, wTotal)
			res := s.withAccount(accID, func() any { return s.runWeekly() }).(map[string]any)
			msg, _ := res["msg"].(string)
			ok, _ := res["ok"].(bool)
			if ok {
				if s.allCycleTasksEnabled(accID, "weekly") {
					guard.WeeklyDoneISOWeek = isoWeekKey(now)
				}
				_ = saveCycleGuard(guardPath, guard)
				svcLog("[周常] %s 顺带补齐完成：%s", accID, msg)
				out.Steps = append(out.Steps, "✓ 周常补齐："+msg)
				parts = append(parts, "周常已补齐")
			} else {
				out.OK = false
				svcLog("[周常] %s 顺带补齐未完成：%s", accID, msg)
				out.Steps = append(out.Steps, "✗ 周常补齐："+msg)
				parts = append(parts, "周常未完成")
			}
		}
	}

	// 2) 月度展览馆发布检查与补齐
	if runMonthly {
		mDone, mHit, mTotal, mErr := s.accountBatchDone(accID, "monthly")
		if mErr != nil {
			svcLog("[月度] %s 状态查询失败，跳过顺带补跑：%v", accID, mErr)
		} else if mDone {
			svcLog("[月度] %s 本月展览馆发布已完成（%d/%d），跳过", accID, mHit, mTotal)
		} else if allow, why := shouldAutoRunMonthly(guard, now); !allow {
			svcLog("[月度] %s %s", accID, why)
		} else {
			out.Executed = true
			guard.MonthlyAttemptDay = today
			_ = saveCycleGuard(guardPath, guard)
			svcLog("[月度] %s 检测到本月展览馆发布未完成，开始顺带补齐…", accID)
			res := s.withAccount(accID, func() any { return s.runMonthlyGallery() }).(map[string]any)
			msg, _ := res["msg"].(string)
			ok, _ := res["ok"].(bool)
			if ok {
				guard.MonthlySubmittedMonth = now.Format("2006-01")
				_ = saveCycleGuard(guardPath, guard)
				svcLog("[月度] %s 顺带补齐完成：%s", accID, msg)
				out.Steps = append(out.Steps, "✓ 月度发布："+msg)
				parts = append(parts, "月度已提交")
			} else {
				out.OK = false
				svcLog("[月度] %s 顺带补齐失败：%s", accID, msg)
				out.Steps = append(out.Steps, "✗ 月度发布："+msg)
				parts = append(parts, "月度发布失败")
			}
		}
	}

	out.Summary = strings.Join(parts, "，")
	return out
}

// loadIssueFeatureMarkdown 优先读取自定义 data/issue_feature.md；
// 干净部署包若未提供该文件，自动回退内置默认模板（带当日日期避免标题重复），开箱即用。
func loadIssueFeatureMarkdown() string {
	candidates := []string{
		filepath.Join(config.DataDir(), "issue_feature.md"),
		filepath.Join(config.Root(), "data", "issue_feature.md"),
	}
	for _, p := range candidates {
		if raw, err := os.ReadFile(p); err == nil {
			if txt := strings.TrimSpace(string(raw)); txt != "" {
				return txt
			}
		}
	}
	today := time.Now().Format("2006-01-02")
	return fmt.Sprintf(`# 建议：完善开发者实践案例文档与示例体验 (%s)

## 背景
在开发者实践中心学习并复现案例时，整体指引清晰，但在部分环境初始化与参数说明上仍有进一步提升空间。

## 期望功能
1. 在案例 README 中补充关键环境版本要求与常见报错排查说明
2. 增加更多开箱即用的运行示例与预期输出截图
3. 优化页面加载与步骤引导提示，方便新手快速上手

## 使用场景
开发者每周通过实践中心体验新特性并快速搭建 Demo 验证业务想法时，更详尽的文档和示例能显著节省排障时间。

## 补充说明
感谢团队持续维护优质开源案例，期待后续带来更多实用场景！`, today)
}

// parseBlogMarkdown 从 Markdown 里拆出标题和正文。
//
// 约定：第一个 `# xxx` 是标题，其余全部算正文（标题行本身不进正文）。
// 这和 CLI 里 deriveTitle/stripLeadingTitle 的行为保持一致。
func parseBlogMarkdown(raw string) (title, body string) {
	lines := strings.Split(raw, "\n")
	var out []string
	found := false
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if !found && strings.HasPrefix(t, "# ") {
			title = strings.TrimSpace(strings.TrimPrefix(t, "# "))
			found = true
			continue
		}
		out = append(out, ln)
	}
	return title, strings.TrimSpace(strings.Join(out, "\n"))
}

// summarize 取正文前 n 个字符做摘要（去掉 Markdown 标记和换行）。
func summarize(content string, n int) string {
	r := strings.NewReplacer(
		"#", " ", "*", " ", "`", " ", ">", " ",
		"[", " ", "]", " ", "(", " ", ")", " ",
		"\n", " ", "\r", " ", "\t", " ",
	)
	s := strings.Join(strings.Fields(r.Replace(content)), " ")
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// runDaily 一键做所有日常任务。
//
// 日常 = 每天重置的任务：
//   - 签到（每日签到）
//   - 每日体验 AI DevSpace (+30)
//   - 每日发布文章 (+60)
//
// 顺序有讲究：先签到再 DevSpace 再发文章。签到是纯 API 调用最快，
// 发文最慢（要起浏览器），放最后免得拖慢整体反馈。
// RunDailyForCLI 供命令行调用的一键日常。
//
// 为什么需要它：定时任务 hwcloud-daily.sh 原来只跑 sign + devspace +
// 查文章状态，不碰鸿蒙浏览 / 鸿蒙 Star —— 那两个是后来才加的，
// 加在 runDaily 里但脚本没调 runDaily，所以定时跑了却「每日任务没做」。
//
// 这里把 runDaily 包一层导出，CLI 就能复用同一份逻辑，
// 不用在 shell 里重写一遍（重写必然两边不同步）。
func RunDailyForCLI() (result map[string]any) {
	started := time.Now()
	defer func() { NotifyCLIResult("daily", config.AccountID(), result, time.Since(started)) }()
	s, err := NewServer("")
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	return s.runDaily()
}

// RunWeeklyForCLI 同上，供命令行调用一键周常。
func RunWeeklyForCLI() (result map[string]any) {
	started := time.Now()
	defer func() { NotifyCLIResult("weekly", config.AccountID(), result, time.Since(started)) }()
	s, err := NewServer("")
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	return s.runWeekly()
}

// RunBatchForCLI 对全部账号串行执行一个任务，供命令行/定时任务调用。
//
// name 取值：daily / weekly / gallery-publish / keepalive。
//
// 和面板「全部账号」按钮走同一套逻辑，区别只在出口：
// 面板把结果写进 job 供前端轮询，这里直接返回聚合结果。
//
// 为什么 CLI 也要有：定时任务（hwcloud-daily.sh）是 shell 调 CLI 跑的，
// 面板按钮和定时脚本不能各写一套批量逻辑 —— 那样迟早不同步
// （历史上 runDaily 加了鸿蒙任务、脚本没跟着改，就漏跑过一整轮）。
func RunBatchForCLI(name string) (result map[string]any) {
	started := time.Now()
	defer func() { NotifyCLIResult(name, batchAllID, result, time.Since(started)) }()
	s, err := NewServer("")
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	list := s.store.List()
	if len(list) == 0 {
		return map[string]any{"error": "没有账号"}
	}

	results := make([]batchAcctResult, 0, len(list))
	succeeded := 0

	for i, acc := range list {
		label := acc.ID
		if acc.Remark != "" {
			label = acc.Remark + "(" + acc.ID + ")"
		}
		svcLog("[batch-cli] [%d/%d] %s 执行中…", i+1, len(list), label)

		ar := batchAcctResult{ID: acc.ID, Remark: acc.Remark}
		func() {
			defer func() {
				if r := recover(); r != nil {
					ar.OK = false
					ar.Msg = fmt.Sprintf("内部错误: %v", r)
				}
			}()

			if s.cycleDisabled(acc.ID, name) {
				ar.OK = true
				ar.Msg = "本周期任务全部已关闭，跳过"
				return
			}
			// 会话检查必须在预检之前：预检要用 cookie 调接口，
			// 会话过期会直接 403（同 startBatchJob 的说明）。
			if ok, msg := s.ensureAlive(acc.ID, "批量「"+taskLabel(name)+"」时发现离线"); !ok {
				ar.OK = false
				ar.Msg = "账号离线：" + msg
				return
			}

			// 账号级预检：本轮任务全做完就整号跳过（同 startBatchJob）。
			if _, hasMustDo := batchMustDo[name]; hasMustDo {
				done, hit, total, derr := s.accountBatchDone(acc.ID, name)
				if derr != nil {
					svcLog("[batch-cli] %s 状态查询失败（继续执行）: %v", label, derr)
				} else if done {
					ar.OK = true
					ar.Msg = fmt.Sprintf("本轮 %s 已全部完成（%d/%d），跳过", taskLabel(name), hit, total)
					svcLog("[batch-cli] %s %s", label, ar.Msg)
					return
				}
			}

			if name == "keepalive" {
				ar.OK = true
				ar.Msg = "会话已就绪"
				return
			}

			res := s.withAccount(acc.ID, func() any {
				switch name {
				case "daily":
					return s.runDaily()
				case "weekly":
					return s.runWeekly()
				case "gallery-publish":
					r, e := task.RunGalleryPublish(task.GalleryOptions{})
					if e != nil {
						return map[string]any{"error": e.Error()}
					}
					return map[string]any{
						"ok":    true,
						"msg":   "作品已发布：" + r.WorkName,
						"steps": []map[string]any{{"name": "作品发布", "ok": true, "msg": r.WorkURL}},
					}
				}
				return map[string]any{"error": "不支持的批量任务: " + name}
			}).(map[string]any)

			if e, ok := res["error"].(string); ok && e != "" {
				ar.OK = false
				ar.Msg = e
				return
			}
			ar.OK, _ = res["ok"].(bool)
			ar.Msg, _ = res["msg"].(string)
			if steps, ok := res["steps"].([]map[string]any); ok {
				ar.TaskSteps = steps
				for _, st := range steps {
					nm, _ := st["name"].(string)
					sm, _ := st["msg"].(string)
					okv, _ := st["ok"].(bool)
					mark := "✓"
					if !okv {
						mark = "✗"
					}
					ar.Steps = append(ar.Steps, mark+" "+nm+"："+sm)
				}
			}
		}()

		if ar.OK {
			succeeded++
		}
		results = append(results, ar)
		svcLog("[batch-cli] %s → ok=%v %s", label, ar.OK, clipStr(ar.Msg, 100))

		// 2026-11-23：每个账号跑完后现查积分写缓存（显式更新时机）。
		// CLI 是独立进程，写进 points_cache.json 后面板进程直接能读到新值。
		// keepalive 不产积分，跳过。
		if name != "keepalive" {
			refreshAccountBeans(acc.ID)
		}

		if i < len(list)-1 {
			gap := 8
			if name == "keepalive" {
				gap = 3
			}
			time.Sleep(time.Duration(gap) * time.Second)
		}
	}

	return map[string]any{
		"ok":       succeeded == len(results),
		"msg":      fmt.Sprintf("全部账号 · %s：全部成功账号 %d，部分失败账号 %d", taskLabel(name), succeeded, len(results)-succeeded),
		"accounts": results,
	}
}

// runHarmonyStarBrowserWithRelogin 浏览器版 Star，GitCode 会话失效时自动重登一次。
//
// 为什么要单独包一层：浏览器版会在页面上直接点 Star，会话失效时表现是
// 页面显示未登录、按钮点不动（而不是像纯协议那样返回 401），
// 所以这里在开始前先探一次 GitCode 会话是否有效，失效就先重登。
func (s *Server) runHarmonyStarBrowserWithRelogin(sess *huawei.Session, stateDir string) (map[string]any, error) {
	res, err := task.RunHarmonyStarBrowser(sess, stateDir, false)
	if err == nil {
		return res, nil
	}
	// 只有明确的 GitCode 过期信号才重登；其它错误直接返回
	if !task.IsGitCodeExpired(err) && !strings.Contains(strings.ToLower(err.Error()), "gitcode") {
		return res, err
	}

	svcLog("[daily] GitCode 会话异常，尝试自动重登…")
	acc, ok := s.store.Get(config.AccountID())
	if !ok || acc.GitCodeUser == "" || acc.GitCodePass == "" {
		return nil, fmt.Errorf("GitCode 会话过期，且未保存账密无法自动重登")
	}
	if _, lerr := task.LoginGitCodeAuto(acc.GitCodeUser, acc.GitCodePass, 180); lerr != nil {
		return nil, fmt.Errorf("GitCode 会话过期，自动重登失败: %v", lerr)
	}
	svcLog("[daily] GitCode 重登成功，重试 Star")
	return task.RunHarmonyStarBrowser(sess, stateDir, false)
}

// runHarmonyStarWithRelogin 跑鸿蒙 Star，GitCode 会话过期时自动重登一次。
//
// 为什么必须在这里重登：
//
//	GITCODE_ACCESS_TOKEN 是 exp - iat = 24h 的 JWT，每天定时跑必然过期。
//	实测 2026-11-05 09:35 的定时任务四个账号全部
//	`star 接口 HTTP 401: {"error_code":420,"error_code_name":"NOT_LOGIN_ERROR"}`。
//
// 为什么不能在 RunHarmonyStar 里重登：
//
//	那个函数是从无锁分支调进来的，而 LoginGitCodeAuto 走的是
//	config.GitCodeProfileDir()（进程级全局）。全局账号没设置时会写到
//	错误账号的 profile 里（见 hwcloud-account-context-leak）。
//	runDaily 是在 withAccount 内执行的，此时全局账号是对的，可以安全重登。
//
// 重登失败不阻塞其它任务 —— 只把失败信息带回去。
func (s *Server) runHarmonyStarWithRelogin(sess *huawei.Session, stateDir string) (map[string]any, error) {
	res, err := task.RunHarmonyStar(sess, stateDir)
	if err == nil || !task.IsGitCodeExpired(err) {
		return res, err
	}

	svcLog("[daily] GitCode 会话已过期，尝试自动重登…")

	acc, ok := s.store.Get(config.AccountID())
	if !ok || acc.GitCodeUser == "" || acc.GitCodePass == "" {
		return nil, fmt.Errorf("GitCode 会话过期，且未保存账密无法自动重登")
	}

	if _, lerr := task.LoginGitCodeAuto(acc.GitCodeUser, acc.GitCodePass, 180); lerr != nil {
		return nil, fmt.Errorf("GitCode 会话过期，自动重登失败: %v", lerr)
	}
	svcLog("[daily] GitCode 重登成功，重试 Star")

	// 重登后 gitcode_state.json 已更新，重新拼 Cookie 再试
	return task.RunHarmonyStar(sess, stateDir)
}

func formatStarFailureReason(res map[string]any) string {
	var parts []string
	if s := strings.TrimSpace(strOf(res["msg"])); s != "" {
		parts = append(parts, s)
	}
	if r := strings.TrimSpace(strOf(res["reason"])); r != "" && !strings.Contains(strings.Join(parts, " "), r) {
		parts = append(parts, "原因="+r)
	}
	if m, ok := res["missing"].([]string); ok && len(m) > 0 {
		parts = append(parts, fmt.Sprintf("未同步项=%s", strings.Join(m, ",")))
	}
	if f, ok := res["failed"].([]string); ok && len(f) > 0 {
		parts = append(parts, fmt.Sprintf("失败项=%s", strings.Join(f, ",")))
	}
	if len(parts) == 0 {
		return "核验未通过"
	}
	return strings.Join(parts, "；")
}

func (s *Server) runDaily() map[string]any {
	if s.cycleDisabled(config.AccountID(), "daily") {
		return disabledTaskResult("每日任务")
	}
	steps := []map[string]any{}
	acctID := config.AccountID()

	// 注意：不要在这里调 ensureAlive/autoLogin。
	// 本函数是在 s.withAccount 内部执行的（持有 s.mu），而 autoLogin 也要
	// 用 withAccount 保存会话 —— sync.Mutex 不可重入，会直接自锁死。
	// 会话检查已由 startJob/startBatchJob 在进入 withAccount 之前完成。
	growState := loadGrowState()
	needBlog := false
	if growState.OK {
		dailyTotal := len(s.selectedTags(acctID, "daily"))
		dailyDone := 0
		var pendingNames []string
		for _, tag := range s.selectedTags(acctID, "daily") {
			if growState.growDone(tag) {
				dailyDone++
			} else {
				pendingNames = append(pendingNames, huawei.GrowTagTitle(tag))
			}
		}
		for tag, t := range growState.Tasks {
			if strings.Contains(strings.ToLower(tag), "blog") || strings.Contains(t.Title, "发布文章") {
				if !t.Finished() {
					needBlog = true
				}
				break
			}
		}
		if len(pendingNames) > 0 {
			svcLog("[日常] %s 今日进度 %d/%d 项已完成，待执行：%s", acctID, dailyDone, dailyTotal, strings.Join(pendingNames, "、"))
		} else {
			svcLog("[日常] %s 今日进度 %d/%d 项已完成", acctID, dailyDone, dailyTotal)
		}
	} else {
		svcLog("[日常] %s 成长中心进度查询失败（%s），将逐项检查执行", acctID, growState.Err)
	}

	totalSteps := len(s.selectedTags(acctID, "daily"))
	if s.taskAllowed(acctID, task.CodeArtsDailySign) {
		totalSteps++
	}
	if needBlog && s.legacyTasksAllowed(acctID) {
		totalSteps++
	}
	stepNo := 0
	nextStep := func() int {
		stepNo++
		return stepNo
	}
	skipIfDone := func(idx int, stepName, displayName, tag string) bool {
		if s.skipDisabledStep(&steps, tag, stepName) {
			stepNo--
			return true
		}
		if growState.OK && growState.growDone(tag) {
			svcLog("[日常] [%d/%d] %s：今日已完成，跳过", idx, totalSteps, displayName)
			steps = append(steps, map[string]any{"name": stepName, "ok": true, "msg": "今日已完成，跳过"})
			return true
		}
		return false
	}

	// 1. 每日签到
	if !s.skipDisabledStep(&steps, huawei.TagDailyLogin, "签到") {
		idx := nextStep()
		t0 := time.Now()
		svcLog("[日常] [%d/%d] 每日签到…", idx, totalSteps)
		if res, err := s.growSign(); err != nil {
			svcLog("[日常]   ✗ 每日签到失败：%v", err)
			steps = append(steps, map[string]any{"name": "签到", "ok": false, "msg": err.Error()})
		} else if already, _ := res["already"].(bool); already {
			svcLog("[日常]   ✓ 每日签到：今日已签到，跳过")
			steps = append(steps, map[string]any{"name": "签到", "ok": true, "msg": "今日已签到"})
		} else if signed, _ := res["signed"].(bool); signed {
			msg, _ := res["msg"].(string)
			svcLog("[日常]   ✓ 每日签到：%s（%s）", msg, time.Since(t0).Round(time.Second))
			steps = append(steps, map[string]any{"name": "签到", "ok": true, "msg": msg})
		} else {
			svcLog("[日常]   ✗ 每日签到未生效")
			steps = append(steps, map[string]any{"name": "签到", "ok": false, "msg": "签到未生效"})
		}
	}

	// 2. AI DevSpace 体验（+30）
	{
		idx := nextStep()
		if !skipIfDone(idx, "DevSpace", "AI DevSpace 体验", huawei.TagDevSpace) {
			t0 := time.Now()
			svcLog("[日常] [%d/%d] AI DevSpace 体验（浏览器）…", idx, totalSteps)
			if res, err := task.RunDevSpaceBrowser(nil, false); err != nil {
				svcLog("[日常]   ✗ AI DevSpace 体验失败：%v", err)
				steps = append(steps, map[string]any{"name": "DevSpace", "ok": false, "msg": err.Error()})
			} else {
				svcLog("[日常]   ✓ AI DevSpace：已完成体验 +30（%s）", time.Since(t0).Round(time.Second))
				steps = append(steps, map[string]any{"name": "DevSpace", "ok": true, "msg": "已体验 +30", "detail": res})
			}
		}
	}

	// 可选：发文章（仅当任务清单中明确存在发文章任务时才执行）
	if needBlog && s.legacyTasksAllowed(acctID) {
		idx := nextStep()
		t0 := time.Now()
		svcLog("[日常] [%d/%d] 发布博客文章（浏览器）…", idx, totalSteps)
		if raw, err := os.ReadFile(filepath.Join(config.DataDir(), "blog_post.md")); err != nil {
			svcLog("[日常]   ✗ 发文章失败：缺少 data/blog_post.md")
			steps = append(steps, map[string]any{"name": "发文章", "ok": false, "msg": "缺少 data/blog_post.md"})
		} else if title, content := parseBlogMarkdown(string(raw)); title == "" {
			svcLog("[日常]   ✗ 发文章失败：文章缺少 # 标题")
			steps = append(steps, map[string]any{"name": "发文章", "ok": false, "msg": "文章缺少 # 标题"})
		} else if res, err := task.PublishBlog(task.BlogOptions{
			Title:    title,
			Summary:  summarize(content, 100),
			Content:  content,
			Headless: false,
		}); err != nil {
			svcLog("[日常]   ✗ 发文章失败：%v", err)
			steps = append(steps, map[string]any{"name": "发文章", "ok": false, "msg": err.Error()})
		} else {
			svcLog("[日常]   ✓ 发文章成功（%s）", time.Since(t0).Round(time.Second))
			steps = append(steps, map[string]any{"name": "发文章", "ok": true, "msg": "已发布", "detail": res})
		}
	}

	stateDir := filepath.Join(config.Root(), "accounts", acctID, "state")

	// 3. 鸿蒙浏览案例（+10）
	{
		idx := nextStep()
		if !skipIfDone(idx, "鸿蒙浏览案例", "鸿蒙浏览案例", huawei.TagHMDailyCaseView) {
			t0 := time.Now()
			svcLog("[日常] [%d/%d] 鸿蒙浏览案例（浏览器）…", idx, totalSteps)
			if sess, err := huawei.NewForAccount(stateDir); err != nil {
				svcLog("[日常]   ✗ 鸿蒙浏览失败（建立会话）：%v", err)
				steps = append(steps, map[string]any{"name": "鸿蒙浏览案例", "ok": false, "msg": err.Error()})
			} else if res, err := task.RunHarmonyDwellBrowser(sess, false, 60); err != nil {
				svcLog("[日常]   ✗ 鸿蒙浏览失败：%v", err)
				steps = append(steps, map[string]any{"name": "鸿蒙浏览案例", "ok": false, "msg": err.Error()})
			} else if done, _ := res["done"].(bool); done || res["already"] == true {
				svcLog("[日常]   ✓ 鸿蒙浏览案例：已完成 +10（%s）", time.Since(t0).Round(time.Second))
				steps = append(steps, map[string]any{"name": "鸿蒙浏览案例", "ok": true, "msg": "已完成 +10", "detail": res})
			} else {
				msg, _ := res["msg"].(string)
				svcLog("[日常]   ✗ 鸿蒙浏览未完成：%s", msg)
				steps = append(steps, map[string]any{"name": "鸿蒙浏览案例", "ok": false, "msg": msg, "detail": res})
			}
		}
	}

	// 4. 鸿蒙代码仓 Star（+30）
	{
		idx := nextStep()
		if !skipIfDone(idx, "鸿蒙Star", "鸿蒙代码仓 Star", huawei.TagHMStarCaseRepo) {
			t0 := time.Now()
			svcLog("[日常] [%d/%d] 鸿蒙代码仓 Star（浏览器）…", idx, totalSteps)
			if sess, err := huawei.NewForAccount(stateDir); err != nil {
				svcLog("[日常]   ✗ 鸿蒙 Star 失败（建立会话）：%v", err)
				steps = append(steps, map[string]any{"name": "鸿蒙Star", "ok": false, "msg": err.Error()})
			} else if res, err := s.runHarmonyStarBrowserWithRelogin(sess, stateDir); err != nil {
				svcLog("[日常]   ✗ 鸿蒙 Star 失败：%v", err)
				steps = append(steps, map[string]any{"name": "鸿蒙Star", "ok": false, "msg": err.Error()})
			} else if done, _ := res["completed"].(bool); done || res["already"] == true {
				svcLog("[日常]   ✓ 鸿蒙代码仓 Star：已完成 +30（%s）", time.Since(t0).Round(time.Second))
				steps = append(steps, map[string]any{"name": "鸿蒙Star", "ok": true, "msg": "已完成 +30", "detail": res})
			} else if need, _ := res["need_binding"].(bool); need {
				svcLog("[日常]   ✗ 鸿蒙代码仓 Star：需要先绑定 GitCode 账号")
				steps = append(steps, map[string]any{"name": "鸿蒙Star", "ok": false, "msg": "需要先绑定 GitCode"})
			} else if boolOf(res["pending_sync"]) || boolOf(res["pending_check"]) {
				// Star 已点击成功并写入本地记录，华为云同步存在 5~15 分钟异步延迟，属于正常完成。
				repo := strings.TrimSpace(strOf(res["repo"]))
				msg := "已点击 Star，等待华为云同步（5~15 分钟）"
				if repo != "" {
					svcLog("[日常]   ⏳ 鸿蒙代码仓 Star：已点击 Star（%s），等待华为云同步（%s）", repo, time.Since(t0).Round(time.Second))
				} else {
					svcLog("[日常]   ⏳ 鸿蒙代码仓 Star：%s（%s）", msg, time.Since(t0).Round(time.Second))
				}
				steps = append(steps, map[string]any{
					"name":         "鸿蒙Star",
					"ok":           true,
					"pending_sync": true,
					"msg":          msg,
					"detail":       res,
				})
			} else {
				reason := formatStarFailureReason(res)
				svcLog("[日常]   ✗ 鸿蒙代码仓 Star 未完成：%s（尝试 %d 次）", reason, lenAnySlice(res["tried"]))
				steps = append(steps, map[string]any{"name": "鸿蒙Star", "ok": false, "msg": reason, "detail": res})
			}
		}
	}

	// 5. AI 云原生浏览案例（+30）
	{
		idx := nextStep()
		if !skipIfDone(idx, "AI云原生浏览案例", "AI 云原生浏览案例", huawei.TagAIDevDailyCaseView) {
			t0 := time.Now()
			svcLog("[日常] [%d/%d] AI 云原生浏览案例（浏览器）…", idx, totalSteps)
			if sess, err := huawei.NewForAccount(stateDir); err != nil {
				svcLog("[日常]   ✗ AI 云原生浏览失败（建立会话）：%v", err)
				steps = append(steps, map[string]any{"name": "AI云原生浏览案例", "ok": false, "msg": err.Error()})
			} else if res, err := task.RunAidevCaseView(sess, false, 60); err != nil {
				svcLog("[日常]   ✗ AI 云原生浏览失败：%v", err)
				steps = append(steps, map[string]any{"name": "AI云原生浏览案例", "ok": false, "msg": err.Error()})
			} else if done, _ := res["done"].(bool); done || res["already"] == true {
				svcLog("[日常]   ✓ AI 云原生浏览案例：已完成 +30（%s）", time.Since(t0).Round(time.Second))
				steps = append(steps, map[string]any{"name": "AI云原生浏览案例", "ok": true, "msg": "已完成 +30", "detail": res})
			} else if boolOf(res["pending_sync"]) {
				msg := strOf(res["msg"])
				svcLog("[日常]   ⏳ AI 云原生案例：%s", msg)
				steps = append(steps, map[string]any{"name": "AI云原生浏览案例", "ok": true, "pending_sync": true, "msg": msg, "detail": res})
			} else {
				msg, _ := res["msg"].(string)
				svcLog("[日常]   ✗ AI 云原生浏览未完成：%s", msg)
				steps = append(steps, map[string]any{"name": "AI云原生浏览案例", "ok": false, "msg": msg, "detail": res})
			}
		}
	}

	if !s.skipDisabledStep(&steps, task.CodeArtsDailySign, "码道签到") {
		idx := nextStep()
		t0 := time.Now()
		svcLog("[日常] [%d/%d] 码道签到…", idx, totalSteps)
		if sess, err := huawei.New(""); err != nil {
			svcLog("[日常] 码道签到建立会话失败：%v", err)
			steps = append(steps, map[string]any{"name": "码道签到", "ok": false, "msg": err.Error()})
		} else if res, err := task.RunCodeArtsSign(sess); err != nil {
			svcLog("[日常] 码道签到失败：%v", err)
			steps = append(steps, map[string]any{"name": "码道签到", "ok": false, "msg": err.Error()})
		} else {
			okv := boolOf(res["ok"])
			msg := strOf(res["msg"])
			svcLog("[日常] 码道签到：%s（ok=%t，%s）", msg, okv, time.Since(t0).Round(time.Second))
			steps = append(steps, map[string]any{"name": "码道签到", "ok": okv, "msg": msg, "detail": res})
		}
	}

	s.recordDailySteps(acctID, steps)
	s.invalidateGrowSnapshot(acctID)
	out := summarizeSteps("日常", steps)
	return out
}

// runWeekly 一键做所有周常任务。
//
// 周常 = 每周重置、且能自动化的任务：
//   - 每周实践一个实验 (+50)
//   - 每周给代码仓提 Issue (+60)
//
// 不做的（需要人工参与，无法自动化）：
//   - 每周通过一项微认证 (+200)：要真的去学堂考试
//   - 在开发者作品展览馆发布作品 (+200)：要提交作品审核
//   - 每周参与开发者赛事 (+100) / 开发者赛事晋级 (+200)：要报名比赛
//   - 建议被采纳/被实现 (+60/+200)：取决于官方是否采纳
//   - 每周Star一个代码仓 (+50)：接口未实现（已手动完成过）
func (s *Server) runWeekly() map[string]any {
	if s.cycleDisabled(config.AccountID(), "weekly") {
		return disabledTaskResult("每周任务")
	}
	steps := []map[string]any{}
	wStart := time.Now()
	acctID := config.AccountID()

	// 注意：不要在这里调 ensureAlive/autoLogin（会在 s.mu 内自锁死）。
	// 会话检查已由 startJob/startBatchJob 在进入 withAccount 之前完成。
	st := loadGrowState()
	if st.OK {
		weeklyDone := 0
		for _, tag := range s.selectedTags(acctID, "weekly") {
			if st.growDone(tag) {
				weeklyDone++
			}
		}
		svcLog("[周常] %s 本周核心进度 %d/%d 项已完成，开始检查执行", acctID, weeklyDone, len(s.selectedTags(acctID, "weekly")))
	} else {
		svcLog("[周常] %s 成长中心进度查询失败（%s），将逐项检查执行", acctID, st.Err)
	}

	// 1. 云实验（旧任务「每周实践一个实验」，仅当新清单存在时运行）
	if s.legacyTasksAllowed(acctID) && (!st.OK || st.Tasks["weekly_lab_practice"].TaskTag != "") {
		if st.OK {
			if _, exists := st.Tasks["weekly_lab_practice"]; !exists {
				goto issueStep
			}
		}
		svcLog("[周常] 云实验：检查并执行…")
		if raw, err := os.ReadFile(filepath.Join(config.DataDir(), "lab_record.txt")); err != nil {
			svcLog("[周常]   ✗ 云实验失败：缺少 data/lab_record.txt")
			steps = append(steps, map[string]any{"name": "云实验", "ok": false, "msg": "缺少 data/lab_record.txt"})
		} else {
			labID := config.DefaultLabID
			picked := ""
			if lab, perr := task.PickFreeLab(false, config.CookieFile(), config.DefaultLabID); perr == nil {
				labID = lab.ID
				picked = fmt.Sprintf("%s（id=%d，%d分钟，名额%d）",
					lab.Title, lab.ID, lab.Times/60, lab.FreeNum)
				svcLog("[周常]   选中实验：%s", picked)
			} else {
				svcLog("[周常]   自动挑实验失败，回退默认 %d：%v", labID, perr)
			}

			if res, err := task.RunLabTask(task.LabOptions{
				LabID:      labID,
				RecordText: strings.TrimSpace(string(raw)),
				Headless:   true,
				End:        true,
				Timeout:    600,
			}); err != nil {
				svcLog("[周常]   ✗ 云实验失败：%v", err)
				steps = append(steps, map[string]any{"name": "云实验", "ok": false,
					"msg": err.Error(), "picked": picked})
			} else {
				svcLog("[周常]   ✓ 云实验完成：%s", picked)
				res["picked"] = picked
				steps = append(steps, map[string]any{"name": "云实验", "ok": true,
					"msg": "已完成：" + picked, "detail": res})
			}
		}
	}

issueStep:

	// 核心周常与一次性检查共 6 项
	totalWeekly := len(s.selectedTags(acctID, "weekly"))
	if s.legacyTasksAllowed(acctID) {
		totalWeekly += 2
	}
	wStep := 0
	nextW := func() int {
		wStep++
		return wStep
	}

	// 1/6 提 Issue
	{
		idx := nextW()
		if !(s.taskAllowed(acctID, huawei.TagIssuePracticeRepo)) {
			wStep--
			steps = append(steps, map[string]any{"name": huawei.GrowTagTitle(huawei.TagIssuePracticeRepo), "ok": true, "disabled": true, "skipped": true, "msg": "已关闭，跳过"})
		} else if st.OK && st.growDone(huawei.TagIssuePracticeRepo) {
			svcLog("[周常] [%d/%d] 提 Issue：本周已完成，跳过", idx, totalWeekly)
			steps = append(steps, map[string]any{"name": "提Issue", "ok": true, "msg": "本周已完成，跳过"})
		} else {
			svcLog("[周常] [%d/%d] 提 Issue…", idx, totalWeekly)
			raw := loadIssueFeatureMarkdown()
			if title, body := parseBlogMarkdown(raw); title == "" {
				steps = append(steps, map[string]any{"name": "提Issue", "ok": false, "msg": "内容缺少 # 标题"})
			} else if res, err := task.CreateIssue(title, body, "feature", true, false); err == nil {
				svcLog("[周常]   ✓ 提 Issue 成功：%v", res["url"])
				steps = append(steps, map[string]any{"name": "提Issue", "ok": true, "msg": "已提交", "detail": res})
			} else if acc, ok := s.store.Get(acctID); ok && acc.GitCodeUser != "" && acc.GitCodePass != "" {
				svcLog("[周常]   提 Issue 首次失败（%v），尝试 GitCode 自动重登…", err)
				if _, lerr := task.LoginGitCodeAuto(acc.GitCodeUser, acc.GitCodePass, 180); lerr != nil {
					svcLog("[周常]   ✗ GitCode 重登失败：%v", lerr)
					steps = append(steps, map[string]any{
						"name": "提Issue", "ok": false,
						"msg": "提交失败(" + err.Error() + ")，GitCode 自动重登也失败: " + lerr.Error(),
					})
				} else if res, err2 := task.CreateIssue(title, body, "feature", true, false); err2 != nil {
					svcLog("[周常]   ✗ 重登后提 Issue 仍失败：%v", err2)
					steps = append(steps, map[string]any{
						"name": "提Issue", "ok": false,
						"msg": "重登后仍失败: " + err2.Error(),
					})
				} else {
					svcLog("[周常]   ✓ 重登后提 Issue 成功：%v", res["url"])
					steps = append(steps, map[string]any{"name": "提Issue", "ok": true, "msg": "已提交（重登后）", "detail": res})
				}
			} else {
				svcLog("[周常]   ✗ 提 Issue 失败：%v", err)
				steps = append(steps, map[string]any{"name": "提Issue", "ok": false, "msg": err.Error()})
			}
		}
	}

	// 2/6 Star 实践中心代码仓
	{
		idx := nextW()
		if !(s.taskAllowed(acctID, huawei.TagStarPracticeRepo)) {
			wStep--
			steps = append(steps, map[string]any{"name": huawei.GrowTagTitle(huawei.TagStarPracticeRepo), "ok": true, "disabled": true, "skipped": true, "msg": "已关闭，跳过"})
		} else if st.OK && st.growDone(huawei.TagStarPracticeRepo) {
			svcLog("[周常] [%d/%d] Star 代码仓：本周已完成，跳过", idx, totalWeekly)
			steps = append(steps, map[string]any{"name": "Star仓库", "ok": true, "msg": "本周已完成，跳过"})
		} else {
			svcLog("[周常] [%d/%d] Star 代码仓…", idx, totalWeekly)
			res, err := task.StarRepo(false)
			if err != nil && looksLikeSessionExpired(err) {
				if acc, ok := s.store.Get(acctID); ok && acc.GitCodeUser != "" && acc.GitCodePass != "" {
					svcLog("[周常]   Star 代码仓会话异常（%v），尝试 GitCode 自动重登…", err)
					if _, lerr := task.LoginGitCodeAuto(acc.GitCodeUser, acc.GitCodePass, 180); lerr != nil {
						err = fmt.Errorf("Star 失败(%v)，GitCode 自动重登也失败: %v", err, lerr)
					} else {
						res, err = task.StarRepo(false)
					}
				}
			}
			if err != nil {
				svcLog("[周常]   ✗ Star 代码仓失败：%v", err)
				steps = append(steps, map[string]any{"name": "Star仓库", "ok": false, "msg": err.Error()})
			} else if ok, _ := res["ok"].(bool); ok {
				svcLog("[周常]   ✓ Star 代码仓成功：%v", res["repo"])
				steps = append(steps, map[string]any{"name": "Star仓库", "ok": true, "msg": "已 Star " + fmt.Sprint(res["repo"]), "detail": res})
			} else {
				svcLog("[周常]   ✗ Star 代码仓未完成：%v", res["result"])
				steps = append(steps, map[string]any{"name": "Star仓库", "ok": false, "msg": fmt.Sprint(res["result"])})
			}
		}
	}

	// 3/6 鸿蒙每周实践案例
	{
		idx := nextW()
		if !(s.taskAllowed(acctID, huawei.TagHMWeeklyCase)) {
			wStep--
			steps = append(steps, map[string]any{"name": huawei.GrowTagTitle(huawei.TagHMWeeklyCase), "ok": true, "disabled": true, "skipped": true, "msg": "已关闭，跳过"})
		} else if st.OK && st.growDone(huawei.TagHMWeeklyCase) {
			svcLog("[周常] [%d/%d] 鸿蒙每周实践：本周已完成，跳过", idx, totalWeekly)
			steps = append(steps, map[string]any{"name": "鸿蒙每周实践", "ok": true, "msg": "本周已完成，跳过"})
		} else {
			svcLog("[周常] [%d/%d] 鸿蒙每周实践案例…", idx, totalWeekly)
			if res, err := task.RunCloudPractice(true); err != nil {
				svcLog("[周常]   ✗ 鸿蒙每周实践失败：%v", err)
				steps = append(steps, map[string]any{"name": "鸿蒙每周实践", "ok": false, "msg": err.Error()})
			} else if ok, _ := res["ok"].(bool); ok {
				msg, _ := res["msg"].(string)
				if msg == "" {
					msg = "环境已就绪"
				}
				svcLog("[周常]   ✓ 鸿蒙每周实践完成：%s", msg)
				steps = append(steps, map[string]any{"name": "鸿蒙每周实践", "ok": true, "msg": msg, "detail": res})
			} else if ps, _ := res["pending_sync"].(bool); ps {
				msg, _ := res["msg"].(string)
				svcLog("[周常]   ⏳ 鸿蒙每周实践：%s", msg)
				steps = append(steps, map[string]any{"name": "鸿蒙每周实践", "ok": true, "pending_sync": true, "msg": msg, "detail": res})
			} else if nm, _ := res["need_manual"].(bool); nm {
				msg, _ := res["msg"].(string)
				svcLog("[周常]   ⚠ 鸿蒙每周实践待人工：%s", msg)
				steps = append(steps, map[string]any{"name": "鸿蒙每周实践", "ok": false, "msg": msg, "detail": res})
			} else {
				msg, _ := res["msg"].(string)
				svcLog("[周常]   ✗ 鸿蒙每周实践未完成：%s", msg)
				steps = append(steps, map[string]any{"name": "鸿蒙每周实践", "ok": false, "msg": msg, "detail": res})
			}
		}
	}

	// 4/6 AI 云原生提 Issue（每周 +60）
	{
		idx := nextW()
		if !(s.taskAllowed(acctID, huawei.TagAIDevWeeklyIssue)) {
			wStep--
			steps = append(steps, map[string]any{"name": huawei.GrowTagTitle(huawei.TagAIDevWeeklyIssue), "ok": true, "disabled": true, "skipped": true, "msg": "已关闭，跳过"})
		} else if st.OK && st.growDone(huawei.TagAIDevWeeklyIssue) {
			svcLog("[周常] [%d/%d] AI 云原生提 Issue：本周已完成，跳过", idx, totalWeekly)
			steps = append(steps, map[string]any{"name": "AI云原生提Issue", "ok": true, "msg": "本周已完成，跳过"})
		} else {
			svcLog("[周常] [%d/%d] AI 云原生提 Issue…", idx, totalWeekly)
			stateDir := filepath.Join(config.Root(), "accounts", acctID, "state")
			if sess, err := huawei.NewForAccount(stateDir); err != nil {
				svcLog("[周常]   ✗ AI 云原生提 Issue 失败（建立会话）：%v", err)
				steps = append(steps, map[string]any{"name": "AI云原生提Issue", "ok": false, "msg": err.Error()})
			} else if res, err := task.RunAidevIssue(sess, false); err != nil {
				if acc, ok := s.store.Get(acctID); ok && acc.GitCodeUser != "" && acc.GitCodePass != "" {
					svcLog("[周常]   AI 云原生提 Issue 首次失败（%v），尝试 GitCode 自动重登…", err)
					if _, lerr := task.LoginGitCodeAuto(acc.GitCodeUser, acc.GitCodePass, 180); lerr != nil {
						svcLog("[周常]   ✗ GitCode 重登失败：%v", lerr)
						steps = append(steps, map[string]any{"name": "AI云原生提Issue", "ok": false, "msg": "提交失败(" + err.Error() + ")，GitCode 重登也失败: " + lerr.Error()})
					} else if res2, err2 := task.RunAidevIssue(sess, false); err2 != nil {
						svcLog("[周常]   ✗ 重登后 AI 云原生提 Issue 仍失败：%v", err2)
						steps = append(steps, map[string]any{"name": "AI云原生提Issue", "ok": false, "msg": err2.Error()})
					} else if done2, _ := res2["done"].(bool); done2 || res2["already"] == true {
						svcLog("[周常]   ✓ 重登后 AI 云原生提 Issue 完成 +60")
						steps = append(steps, map[string]any{"name": "AI云原生提Issue", "ok": true, "msg": "+60（重登后）", "detail": res2})
					} else {
						msg, _ := res2["msg"].(string)
						svcLog("[周常]   ✗ 重登后 AI 云原生提 Issue 未完成：%s", msg)
						steps = append(steps, map[string]any{"name": "AI云原生提Issue", "ok": false, "msg": msg, "detail": res2})
					}
				} else {
					svcLog("[周常]   ✗ AI 云原生提 Issue 失败：%v", err)
					steps = append(steps, map[string]any{"name": "AI云原生提Issue", "ok": false, "msg": err.Error()})
				}
			} else if done, _ := res["done"].(bool); done || res["already"] == true {
				svcLog("[周常]   ✓ AI 云原生提 Issue 完成 +60")
				steps = append(steps, map[string]any{"name": "AI云原生提Issue", "ok": true, "msg": "+60", "detail": res})
			} else {
				msg, _ := res["msg"].(string)
				svcLog("[周常]   ✗ AI 云原生提 Issue 未完成：%s", msg)
				steps = append(steps, map[string]any{"name": "AI云原生提Issue", "ok": false, "msg": msg, "detail": res})
			}
		}
	}

	// 5/6 Star Grape 开源仓（一次性）
	{
		idx := nextW()
		if !(s.legacyTasksAllowed(acctID)) {
			wStep--
			steps = append(steps, map[string]any{"name": huawei.GrowTagTitle(huawei.TagGrapeOpenSource), "ok": true, "disabled": true, "skipped": true, "msg": "已关闭，跳过"})
		} else if st.OK && st.growDone(huawei.TagGrapeOpenSource) {
			svcLog("[周常] [%d/%d] Star Grape（一次性）：已完成，跳过", idx, totalWeekly)
			steps = append(steps, map[string]any{"name": "Star Grape", "ok": true, "msg": "已完成，跳过"})
		} else {
			svcLog("[周常] [%d/%d] Star Grape 开源仓（一次性）…", idx, totalWeekly)
			if res, err := task.StarGrapeRepo(false); err != nil {
				svcLog("[周常]   ✗ Star Grape 失败：%v", err)
				steps = append(steps, map[string]any{"name": "Star Grape", "ok": false, "msg": err.Error()})
			} else if ok, _ := res["ok"].(bool); ok {
				svcLog("[周常]   ✓ Star Grape 成功：%v", res["repo"])
				steps = append(steps, map[string]any{"name": "Star Grape", "ok": true, "msg": "已 Star " + fmt.Sprint(res["repo"]), "detail": res})
			} else {
				msg, _ := res["msg"].(string)
				if needBind, _ := res["need_bind"].(bool); needBind {
					res["need_manual"] = true
				}
				svcLog("[周常]   ⚠ Star Grape 待人工/未完成：%s", msg)
				steps = append(steps, map[string]any{"name": "Star Grape", "ok": false, "msg": msg, "detail": res})
			}
		}
	}

	// 6/6 ICT 大赛创新赛（一次性探测）
	{
		idx := nextW()
		if !(s.legacyTasksAllowed(acctID)) {
			wStep--
			steps = append(steps, map[string]any{"name": huawei.GrowTagTitle(huawei.TagICTInnovation), "ok": true, "disabled": true, "skipped": true, "msg": "已关闭，跳过"})
		} else if st.OK && st.growDone(huawei.TagICTInnovation) {
			svcLog("[周常] [%d/%d] ICT 创新赛（一次性）：已报名，跳过", idx, totalWeekly)
			steps = append(steps, map[string]any{"name": "ICT创新赛", "ok": true, "msg": "已完成，跳过"})
		} else {
			svcLog("[周常] [%d/%d] ICT 大赛创新赛（状态探测）…", idx, totalWeekly)
			if res, err := task.ICTInnovationStatus(false); err != nil {
				svcLog("[周常]   ✗ ICT 创新赛探测失败：%v", err)
				steps = append(steps, map[string]any{"name": "ICT创新赛", "ok": false, "msg": err.Error()})
			} else if ok, _ := res["ok"].(bool); ok {
				steps = append(steps, map[string]any{"name": "ICT创新赛", "ok": true, "msg": "已处理", "detail": res})
			} else {
				msg, _ := res["msg"].(string)
				res["need_manual"] = true
				svcLog("[周常]   ⚠ ICT 创新赛待人工：%s", msg)
				steps = append(steps, map[string]any{"name": "ICT创新赛", "ok": false, "msg": msg, "detail": res})
			}
		}
	}

	// 兼容旧任务：开发者活动（仅清单包含时执行）
	if s.legacyTasksAllowed(acctID) && st.OK && hasGrowTaskLike(st, nil, "event", "活动") {
		svcLog("[周常] 开发者活动（按清单触发）…")
		if res, err := task.JoinEvent(false); err != nil {
			svcLog("[周常]   ✗ 开发者活动失败：%v", err)
			steps = append(steps, map[string]any{"name": "开发者活动", "ok": false, "msg": err.Error()})
		} else if ok, _ := res["ok"].(bool); ok {
			svcLog("[周常]   ✓ 开发者活动报名成功：%v", res["activity"])
			steps = append(steps, map[string]any{"name": "开发者活动", "ok": true, "msg": "已报名", "detail": res})
		} else {
			if tr, ok := res["traces"].([]map[string]any); ok && len(tr) > 0 {
				for _, t := range tr {
					svcLog("[周常]   卡片%v：%v", t["idx"], t["skip"])
				}
			}
			svcLog("[周常]   ✗ 开发者活动未完成：%v", res["result"])
			steps = append(steps, map[string]any{"name": "开发者活动", "ok": false, "msg": fmt.Sprint(res["result"])})
		}
	}

	out := summarizeSteps("周常", steps)
	svcLog("[周常] ──── %s 小结：%s（耗时 %s）────", acctID, out["msg"], time.Since(wStart).Round(time.Second))
	return out
}

// summarizeSteps 把多步执行结果汇总成一句话 + 明细。
//
// 「待人工」与「失败」必须分开统计：
// 新清单里 ICT 创新赛要实名认证、Grape Star 要绑 GitHub，这类步骤
// 自动化只能如实回报卡点，永远不可能返回 ok=true。若把它们算失败，
// 周常会每周固定报「失败」并推 task_fail —— 用户看到的是红叉，
// 但实际该做的自动化步骤全做完了，属于误报。
func summarizeSteps(label string, steps []map[string]any) map[string]any {
	okN, pendingN, failN, manualN := 0, 0, 0, 0
	disabledN := 0
	for _, st := range steps {
		if boolOf(st["disabled"]) {
			disabledN++
			continue
		}
		if b, _ := st["ok"].(bool); b {
			okN++
			if p, _ := st["pending_sync"].(bool); p {
				pendingN++
			}
			continue
		}
		if m, _ := st["manual"].(bool); m || needsManual(st) {
			manualN++
			continue
		}
		failN++
	}
	msg := fmt.Sprintf("%s：成功 %d", label, okN)
	if disabledN > 0 {
		msg += fmt.Sprintf("，已关闭 %d", disabledN)
	}
	if pendingN > 0 {
		msg += fmt.Sprintf("（含 %d 项待同步）", pendingN)
	}
	if manualN > 0 {
		msg += fmt.Sprintf("，待人工 %d", manualN)
	}
	if failN > 0 {
		msg += fmt.Sprintf("，失败 %d", failN)
	}
	return map[string]any{
		"ok":     failN == 0,
		"label":  label,
		"msg":    msg,
		"manual": manualN > 0,
		"steps":  steps,
	}
}

// needsManual 判断某步是否属于「必须人去页面上做」的卡点。
//
// 判据用步骤自带的 detail 里由 task 层显式给出的 need_manual，
// 不做关键词猜测 —— 之前用字符串匹配标题/文案，误伤过正常失败。
func needsManual(st map[string]any) bool {
	if d, ok := st["detail"].(map[string]any); ok {
		if v, ok := d["need_manual"].(bool); ok && v {
			return true
		}
	}
	return false
}

var verifyGitCodeCredentials = task.VerifyGitCodeCredentials

// handleGitCodeCreds verifies a fresh login before committing any credentials.
//
// 为什么存账密而不是只存 token：
//
//	GitCode 的 access token 会被服务端不定期作废（cookie 里 expires
//	写着 2027 年，实际已经 401）。只存 token 的话失效就得人工重登；
//	存账密才能在失效时自动重登，提 Issue 这种周常任务才不会断。
func (s *Server) handleGitCodeCreds(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req struct {
		ID       string `json:"id"`
		User     string `json:"user"`
		Password string `json:"password"`
	}
	if !sameOrigin(r) {
		writeJSONStatus(w, http.StatusForbidden, map[string]any{"error": "跨站请求被拒绝"})
		return
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	// 同样清洗：GitCode 用户名从别处复制时也会带不可见字符，
	// 导致「登录成功」但「绑定失败」（用户名对不上）。
	req.User = textutil.CleanUsername(req.User)
	req.Password = textutil.CleanPassword(req.Password)
	if req.ID == "" || req.User == "" {
		writeJSON(w, map[string]any{"error": "缺少 id 或用户名"})
		return
	}
	acc, ok := s.store.Get(req.ID)
	if !ok {
		writeJSON(w, map[string]any{"error": "账号不存在"})
		return
	}
	if req.Password == "" && req.User != acc.GitCodeUser {
		writeJSON(w, map[string]any{"error": "更换 GitCode 用户名时请同时输入密码"})
		return
	}
	// Serialize with account tasks and verification requests. Do not publish the
	// candidate password to account.json before the remote login accepts it.
	var result map[string]any
	if !s.withAccountTry(req.ID, func() any {
		current, exists := s.store.Get(req.ID)
		if !exists {
			result = map[string]any{"error": "账号不存在"}
			return nil
		}
		password := req.Password
		if password == "" {
			password = current.GitCodePass
		}
		if password == "" {
			result = map[string]any{"error": "请输入 GitCode 密码"}
			return nil
		}
		login, err := verifyGitCodeCredentials(req.User, password, 180)
		if err != nil {
			result = map[string]any{"error": err.Error(), "credentials_saved": false}
			return nil
		}
		storage, valid := login["verified_storage_state"].([]byte)
		if !valid || !json.Valid(storage) {
			result = map[string]any{"error": "GitCode 登录验证未返回有效会话，凭据未保存", "credentials_saved": false}
			return nil
		}
		username, _ := login["username"].(string)
		username = textutil.CleanUsername(strings.TrimPrefix(username, "@"))
		if username == "" {
			username = req.User
		}
		// Only the successful, isolated login is allowed to replace active state.
		if err := fsutil.WriteFileAtomic(config.GitCodeStateFile(), storage, 0o600); err != nil {
			result = map[string]any{"error": "GitCode 会话保存失败，凭据未更新", "credentials_saved": false}
			return nil
		}
		if err := s.store.Update(req.ID, func(a *account.Account) {
			if a.GitCodeUser != username {
				a.GitCodeBindState = ""
				a.GitCodeBindMsg = ""
				a.GitCodeBindAt = ""
			}
			a.GitCodeUser = username
			a.GitCodePass = password
		}); err != nil {
			result = map[string]any{"error": "GitCode 凭据保存失败", "credentials_saved": false}
			return nil
		}
		s.gcBindMu.Lock()
		delete(s.gcBindCache, req.ID)
		s.gcBindMu.Unlock()
		result = map[string]any{"ok": true, "credentials_verified": true, "credentials_saved": true, "gitcode_username": username, "msg": "GitCode 登录验证成功，凭据已保存"}
		return nil
	}) {
		result = map[string]any{"error": "有账号任务正在执行，请稍后重试；本次凭据未保存", "credentials_saved": false}
	}
	writeJSON(w, result)
}

// handleGitCodeBindState 查询某个账号的 GitCode → 华为云三站绑定状态：
//  1. Agent 实践中心 (hands-on-agent)
//  2. AI 云原生实践中心 (aidevbp)
//  3. 鸿蒙实践中心 (harmonybp)
type gitCodeBindEval struct {
	State string
	Msg   string
}

type siteBindInput struct {
	Label string
	Hint  string
	Bound bool
	User  string
	Err   error
}

var bindHTTPStatusRE = regexp.MustCompile(`(?i)\bHTTP(?:/[0-9.]+)?\s+([1-5][0-9]{2})\b`)
var bindUnauthorizedRE = regexp.MustCompile(`(?i)\bunauthorized\b`)

func formatBindErrMsg(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	// Cached site errors may already be formatted before aggregation. Keep this
	// formatter idempotent so refreshes cannot repeatedly wrap the same message.
	for _, prefix := range []string{"目标站点服务暂时不可用", "目标站点接口响应超时", "目标站点认证失败"} {
		if strings.HasPrefix(msg, prefix) {
			return msg
		}
	}
	low := strings.ToLower(msg)
	// Classify transport/server failures before authentication. “会话接口” is
	// an endpoint name, not evidence that the Huawei Cloud login has expired.
	status := bindHTTPStatusRE.FindStringSubmatch(msg)
	if len(status) > 1 && strings.HasPrefix(status[1], "5") {
		return fmt.Sprintf("目标站点服务暂时不可用（HTTP %s），请稍后重试；原始错误：%s", status[1], msg)
	}
	if strings.Contains(low, "deadline exceeded") || strings.Contains(low, "timeout") || strings.Contains(msg, "超时") {
		return "目标站点接口响应超时，请稍后重试；原始错误：" + msg
	}
	if strings.Contains(low, "bad gateway") || strings.Contains(low, "service unavailable") || strings.Contains(low, "gateway timeout") {
		return "目标站点服务暂时不可用，请稍后重试；原始错误：" + msg
	}
	if (len(status) > 1 && status[1] == "401") || bindUnauthorizedRE.MatchString(msg) ||
		strings.Contains(low, "invalid_token") || strings.Contains(low, "token expired") ||
		strings.Contains(msg, "会话失效") || strings.Contains(msg, "会话过期") || strings.Contains(msg, "未登录") {
		return "目标站点认证失败，请核对该站点登录状态（不据此判定华为云主站登录状态）；原始错误：" + msg
	}
	return msg
}

func evaluateGitCodeBindSites(localUser string, sites []siteBindInput) gitCodeBindEval {
	localUser = strings.TrimSpace(localUser)
	var boundNames, unboundNames, errNames []string
	for _, s := range sites {
		if s.Bound {
			u := strings.TrimSpace(s.User)
			if localUser != "" && u != "" && !strings.EqualFold(u, localUser) {
				return gitCodeBindEval{
					State: "mismatch",
					Msg:   fmt.Sprintf("%s绑定的 GitCode 是 %s，但本账号存的是 %s，请核对是否用错号", s.Label, u, localUser),
				}
			}
			boundNames = append(boundNames, s.Label)
		} else if s.Err != nil {
			errNames = append(errNames, s.Label)
		} else {
			unboundNames = append(unboundNames, s.Label)
		}
	}

	// The handler aggregates only completed sites. Fewer than three results
	// means the remaining checks are still pending, never “all sites bound”.
	if len(sites) < 3 {
		parts := []string{fmt.Sprintf("正在核对三站绑定状态（已完成 %d/3）", len(sites))}
		if len(boundNames) > 0 {
			parts = append(parts, "已确认绑定："+strings.Join(boundNames, "、"))
		}
		if len(unboundNames) > 0 {
			parts = append(parts, "已确认未绑定："+strings.Join(unboundNames, "、"))
		}
		if len(errNames) > 0 {
			parts = append(parts, "查询异常："+strings.Join(errNames, "、")+"（请重试查询）")
		}
		return gitCodeBindEval{State: "info", Msg: strings.Join(parts, "；")}
	}
	if len(boundNames) == len(sites) && len(sites) > 0 {
		return gitCodeBindEval{
			State: "bound",
			Msg:   "Agent、AI 云原生、鸿蒙三处实践中心均已绑定",
		}
	}
	if len(boundNames) > 0 {
		var missing []string
		if len(unboundNames) > 0 {
			missing = append(missing, "未绑定："+strings.Join(unboundNames, "、")+"（仅这些站点需点对应「OAuth 绑定」补齐）")
		}
		if len(errNames) > 0 {
			missing = append(missing, "查询异常："+strings.Join(errNames, "、")+"（状态暂未知，请重试查询，无需据此重复绑定）")
		}
		return gitCodeBindEval{
			State: "partial",
			Msg:   fmt.Sprintf("已绑定 %s；%s", strings.Join(boundNames, "、"), strings.Join(missing, "；")),
		}
	}
	if len(errNames) > 0 {
		var firstErr error
		for _, s := range sites {
			if s.Err != nil {
				firstErr = s.Err
				break
			}
		}
		msg := fmt.Sprintf("绑定状态查询异常（%s：%s），请重试查询", strings.Join(errNames, "、"), formatBindErrMsg(firstErr))
		if len(unboundNames) > 0 {
			msg += "；已确认未绑定：" + strings.Join(unboundNames, "、") + "（仅这些站点需点对应「OAuth 绑定」补齐）"
		}
		return gitCodeBindEval{State: "error", Msg: msg}
	}
	return gitCodeBindEval{
		State: "unbound",
		Msg:   "三处实践中心均未绑定 GitCode —— 对应平台的 Issue / Star 不会计入成长中心",
	}
}

func (s *Server) runSiteOAuthBind(id string, acc *account.Account, bindFn func(*huawei.Session, string, bool) (map[string]any, error)) map[string]any {
	stateDir := filepath.Join(config.Root(), "accounts", id, "state")
	sess, err := task.PreparePracticeSession(stateDir)
	if err != nil {
		return map[string]any{"error": "读取华为云会话失败: " + err.Error()}
	}
	// 若尚未保存过 gitcode_state.json 且已存账密，先自动登录 GitCode。
	if _, statErr := os.Stat(filepath.Join(stateDir, "gitcode_state.json")); statErr != nil {
		if acc.GitCodeUser == "" || acc.GitCodePass == "" {
			return map[string]any{"error": "请先在下方填写 GitCode 用户名与密码并点「保存并登录」"}
		}
		if _, lerr := task.LoginGitCodeAuto(acc.GitCodeUser, acc.GitCodePass, 180); lerr != nil {
			return map[string]any{"error": "GitCode 自动登录失败: " + lerr.Error()}
		}
	}

	res, err := bindFn(sess, stateDir, false)
	if err != nil && task.IsGitCodeOAuthNeedLogin(err) && acc.GitCodeUser != "" && acc.GitCodePass != "" {
		if _, lerr := task.LoginGitCodeAuto(acc.GitCodeUser, acc.GitCodePass, 180); lerr == nil {
			res, err = bindFn(sess, stateDir, false)
		}
	}
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	if okVal, hasOK := res["ok"].(bool); hasOK && !okVal {
		msg := strings.TrimSpace(strOf(res["msg"]))
		if msg == "" {
			msg = "OAuth 绑定未完成"
		}
		res["error"] = msg
	}
	return res
}

func (s *Server) snapshotGitCodeDetail(id string) map[string]any {
	s.gcBindMu.RLock()
	snap, ok := s.gcBindCache[id]
	s.gcBindMu.RUnlock()
	if !ok || (!snap.Hoh.Done && !snap.Aidev.Done && !snap.Harmony.Done) {
		return nil
	}
	return map[string]any{
		"at":            snap.At,
		"hoh_done":      snap.Hoh.Done,
		"hoh_bound":     snap.Hoh.Bound,
		"hoh_user":      snap.Hoh.User,
		"hoh_err":       snap.Hoh.Err,
		"aidev_done":    snap.Aidev.Done,
		"aidev_bound":   snap.Aidev.Bound,
		"aidev_user":    snap.Aidev.User,
		"aidev_err":     snap.Aidev.Err,
		"harmony_done":  snap.Harmony.Done,
		"harmony_bound": snap.Harmony.Bound,
		"harmony_user":  snap.Harmony.User,
		"harmony_err":   snap.Harmony.Err,
	}
}

func (s *Server) handleGitCodeBindState(w http.ResponseWriter, r *http.Request) {
	const bindCheckTimeout = 20 * time.Second
	const aidevBindCheckTimeout = 40 * time.Second
	id := r.URL.Query().Get("id")
	if id == "" {
		writeJSON(w, map[string]any{"error": "缺少 id"})
		return
	}
	site := strings.TrimSpace(r.URL.Query().Get("site"))
	round := strings.TrimSpace(r.URL.Query().Get("round"))
	switch site {
	case "", "hoh", "aidev", "harmony":
	default:
		http.Error(w, "unknown site", http.StatusBadRequest)
		return
	}
	acc, ok := s.store.Get(id)
	if !ok {
		writeJSON(w, map[string]any{"error": "账号不存在"})
		return
	}
	if acc.GitCodeUser == "" {
		writeJSON(w, map[string]any{
			"state": "unknown",
			"msg":   "还没有设置 GitCode 用户名",
		})
		return
	}

	if round != "" {
		s.gcBindMu.Lock()
		if s.gcBindCache == nil {
			s.gcBindCache = map[string]gcBindSnapshot{}
		}
		cur := s.gcBindCache[id]
		if cur.Round != round {
			cur.Round = round
			cur.Hoh.Done = false
			cur.Aidev.Done = false
			cur.Harmony.Done = false
			s.gcBindCache[id] = cur
		}
		s.gcBindMu.Unlock()
	}

	// 支持单站独立快速查询（site=hoh|aidev|harmony），避免某一站点官方超时拖慢全部三站结果。
	checkHoh := site == "" || site == "hoh"
	checkAidev := site == "" || site == "aidev"
	checkHarmony := site == "" || site == "harmony"

	stateDir := filepath.Join(config.Root(), "accounts", id, "state")
	var (
		hohRes     map[string]any
		hohErr     error
		aidevBound bool
		aidevUser  string
		aidevErr   error
		hmBound    bool
		hmUser     string
		hmErr      error
		wg         sync.WaitGroup
	)
	if checkHoh {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sess, serr := task.PreparePracticeSession(stateDir)
			if serr != nil {
				hohErr = serr
				return
			}
			hohRes, hohErr = task.HohStatusForSessionTimeout(sess, bindCheckTimeout)
		}()
	}
	if checkAidev {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sess, serr := task.PreparePracticeSession(stateDir)
			if serr != nil {
				aidevErr = serr
				return
			}
			aidevBound, aidevUser, aidevErr = task.AidevBindStatusTimeout(sess, aidevBindCheckTimeout)
		}()
	}
	if checkHarmony {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sess, serr := task.PreparePracticeSession(stateDir)
			if serr != nil {
				hmErr = serr
				return
			}
			hmBound, hmUser, hmErr = task.HarmonyBindStatusTimeout(sess, bindCheckTimeout)
		}()
	}
	wg.Wait()

	now := time.Now().Format("2006-01-02 15:04:05")

	s.gcBindMu.Lock()
	if s.gcBindCache == nil {
		s.gcBindCache = map[string]gcBindSnapshot{}
	}
	snap := s.gcBindCache[id]
	if checkHoh {
		hohBound := false
		hohUser := ""
		var hohUsername any
		var hohBinding any
		if hohErr == nil && hohRes != nil {
			hohBound, _ = hohRes["bound"].(bool)
			hohUsername = hohRes["username"]
			hohBinding = hohRes["binding"]
			if b, ok := hohRes["binding"].(map[string]any); ok {
				hohUser, _ = b["gitcode_username"].(string)
			}
		}
		snap.Hoh = gcSiteResult{Done: true, Bound: hohBound, User: hohUser, Err: formatBindErrMsg(hohErr)}
		snap.HohName = hohUsername
		snap.HohBind = hohBinding
	}
	if checkAidev {
		snap.Aidev = gcSiteResult{Done: true, Bound: aidevBound, User: aidevUser, Err: formatBindErrMsg(aidevErr)}
	}
	if checkHarmony {
		snap.Harmony = gcSiteResult{Done: true, Bound: hmBound, User: hmUser, Err: formatBindErrMsg(hmErr)}
	}

	var inputs []siteBindInput
	toErr := func(msg string) error {
		if msg == "" {
			return nil
		}
		return fmt.Errorf("%s", msg)
	}
	if snap.Hoh.Done {
		inputs = append(inputs, siteBindInput{Label: "Agent 实践中心", Bound: snap.Hoh.Bound, User: snap.Hoh.User, Err: toErr(snap.Hoh.Err)})
	}
	if snap.Aidev.Done {
		inputs = append(inputs, siteBindInput{Label: "AI 云原生实践中心", Bound: snap.Aidev.Bound, User: snap.Aidev.User, Err: toErr(snap.Aidev.Err)})
	}
	if snap.Harmony.Done {
		inputs = append(inputs, siteBindInput{Label: "鸿蒙实践中心", Bound: snap.Harmony.Bound, User: snap.Harmony.User, Err: toErr(snap.Harmony.Err)})
	}
	eval := evaluateGitCodeBindSites(acc.GitCodeUser, inputs)
	snap.At = now
	snap.Eval = eval
	allDone := snap.Hoh.Done && snap.Aidev.Done && snap.Harmony.Done
	s.gcBindCache[id] = snap
	s.gcBindMu.Unlock()

	if allDone {
		_ = s.store.Update(id, func(a *account.Account) {
			a.GitCodeBindState = eval.State
			a.GitCodeBindMsg = eval.Msg
			a.GitCodeBindAt = now
		})
	}
	writeJSON(w, map[string]any{
		"site":          site,
		"all_done":      allDone,
		"state":         eval.State,
		"msg":           eval.Msg,
		"at":            now,
		"username":      snap.HohName,
		"binding":       snap.HohBind,
		"hoh_done":      snap.Hoh.Done,
		"hoh_bound":     snap.Hoh.Bound,
		"hoh_user":      snap.Hoh.User,
		"hoh_err":       snap.Hoh.Err,
		"aidev_done":    snap.Aidev.Done,
		"aidev_bound":   snap.Aidev.Bound,
		"aidev_user":    snap.Aidev.User,
		"aidev_err":     snap.Aidev.Err,
		"harmony_done":  snap.Harmony.Done,
		"harmony_bound": snap.Harmony.Bound,
		"harmony_user":  snap.Harmony.User,
		"harmony_err":   snap.Harmony.Err,
	})
}

// ===== 调度器管理接口 =====

// handleSchedulerConfig 获取或更新调度器配置
func (s *Server) handleSchedulerConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		config := s.schedulerV2.GetConfig()
		writeJSON(w, config)
		return
	}

	if r.Method == http.MethodPost {
		var config SchedulerConfigV2
		if err := json.NewDecoder(r.Body).Decode(&config); err != nil {
			writeJSON(w, map[string]any{"error": "无效的配置格式: " + err.Error()})
			return
		}

		if err := s.schedulerV2.UpdateConfig(&config); err != nil {
			writeJSON(w, map[string]any{"error": "更新配置失败: " + err.Error()})
			return
		}

		writeJSON(w, map[string]any{"success": true, "msg": "配置已更新"})
		return
	}

	http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
}

// handleSchedulerStatus 获取调度器状态
func (s *Server) handleSchedulerStatus(w http.ResponseWriter, r *http.Request) {
	status := s.schedulerV2.GetStatus()
	writeJSON(w, status)
}

// handleSchedulerAddSchedule 添加调度
func (s *Server) handleSchedulerAddSchedule(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		TaskName string         `json:"task_name"`
		Schedule ScheduleConfig `json:"schedule"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"error": "无效的请求格式"})
		return
	}

	if err := s.schedulerV2.AddSchedule(req.TaskName, req.Schedule); err != nil {
		writeJSON(w, map[string]any{"error": err.Error()})
		return
	}

	writeJSON(w, map[string]any{"success": true, "msg": "调度已添加"})
}

// handleSchedulerUpdateSchedule 更新调度
func (s *Server) handleSchedulerUpdateSchedule(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		TaskName   string         `json:"task_name"`
		ScheduleID string         `json:"schedule_id"`
		Schedule   ScheduleConfig `json:"schedule"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"error": "无效的请求格式"})
		return
	}

	if err := s.schedulerV2.UpdateSchedule(req.TaskName, req.ScheduleID, req.Schedule); err != nil {
		writeJSON(w, map[string]any{"error": err.Error()})
		return
	}

	writeJSON(w, map[string]any{"success": true, "msg": "调度已更新"})
}

// handleSchedulerDeleteSchedule 删除调度
func (s *Server) handleSchedulerDeleteSchedule(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		TaskName   string `json:"task_name"`
		ScheduleID string `json:"schedule_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"error": "无效的请求格式"})
		return
	}

	if err := s.schedulerV2.DeleteSchedule(req.TaskName, req.ScheduleID); err != nil {
		writeJSON(w, map[string]any{"error": err.Error()})
		return
	}

	writeJSON(w, map[string]any{"success": true, "msg": "调度已删除"})
}

// handleSchedulerToggleSchedule 切换调度启用状态
func (s *Server) handleSchedulerToggleSchedule(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		TaskName   string `json:"task_name"`
		ScheduleID string `json:"schedule_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"error": "无效的请求格式"})
		return
	}

	if err := s.schedulerV2.ToggleSchedule(req.TaskName, req.ScheduleID); err != nil {
		writeJSON(w, map[string]any{"error": err.Error()})
		return
	}

	writeJSON(w, map[string]any{"success": true, "msg": "调度状态已切换"})
}

func (s *Server) handleSchedulerPeriodic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		AutoSyncPeriodic   *bool `json:"auto_sync_periodic"`
		AutoSyncWeekly     *bool `json:"auto_sync_weekly"`
		AutoSyncMonthly    *bool `json:"auto_sync_monthly"`
		SilentOnAllSkipped *bool `json:"silent_on_all_skipped"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048)).Decode(&req); err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"error": "无效的请求格式"})
		return
	}
	wPtr, mPtr := req.AutoSyncWeekly, req.AutoSyncMonthly
	if wPtr == nil && mPtr == nil && req.AutoSyncPeriodic != nil {
		v := *req.AutoSyncPeriodic
		wPtr = &v
		mPtr = &v
	}
	if err := s.schedulerV2.SetCruiseOptions(wPtr, mPtr, req.SilentOnAllSkipped); err != nil {
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	svcLog("[定时] 巡航配置已更新（自动补齐周常=%v，月度投稿=%v，全跳过静默=%v）",
		s.schedulerV2.IsAutoSyncWeekly(), s.schedulerV2.IsAutoSyncMonthly(), s.schedulerV2.IsSilentOnAllSkipped())
	writeJSON(w, map[string]any{
		"success":               true,
		"auto_sync_periodic":    s.schedulerV2.IsAutoSyncPeriodic(),
		"auto_sync_weekly":      s.schedulerV2.IsAutoSyncWeekly(),
		"auto_sync_monthly":     s.schedulerV2.IsAutoSyncMonthly(),
		"silent_on_all_skipped": s.schedulerV2.IsSilentOnAllSkipped(),
	})
}
