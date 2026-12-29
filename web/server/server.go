package server

import (
	"context"
	"fmt"
	"mime"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"good-review-master/apppath"
	"good-review-master/config"
	"good-review-master/config/store"
	"good-review-master/knowledge"
	"good-review-master/logutil"
	"good-review-master/onebot"
	platformbackend "good-review-master/platform/backend"
	platformquota "good-review-master/platform/quota"
	platformsecret "good-review-master/platform/secret"
	platformsession "good-review-master/platform/session"
	webhookservice "good-review-master/platform/webhook"
	"good-review-master/state"
	"good-review-master/workspace"

	"github.com/gin-gonic/gin"
)

// Server Web 管理面板服务器
type Server struct {
	cfg          config.Snapshot
	locales      *Locales // 错误文案；改文件后整体热替换，见 RunLocaleWatch
	engine       *gin.Engine
	httpServer   *http.Server
	obClient     *onebot.Client
	workspaces   *workspace.Manager // nil = 旧测试路径，退回进程级默认缓存
	groupNames   map[string]string  // groupID → groupName 缓存
	groupNamesMu sync.RWMutex
	loginLimiter *loginRateLimiter
	draining     atomic.Bool // 优雅关闭开始后置位，/readyz 据此返回 503
	startedAt    time.Time   // 供 /api/diagnostics 报运行时长
	// localeReload 盯着 locales/ 目录，一变就重读。生命周期由 RunLocaleWatch 接住。
	localeReload *store.Observer
	// pullKnowledgeSvc 供 harness 按需拉取云文档/仓库凭据的内部接口复用。
	pullKnowledgeOnce sync.Once
	pullKnowledgeSvc  *knowledge.Service

	// 云 Harness 平台会话服务（平台随主程序始终启动，按需构建）。
	platformMu          sync.Mutex
	platformSessionSvc  *platformsession.Service
	platformBackend     platformbackend.Backend
	platformWebhookDisp *webhookservice.Dispatcher
	platformStore       *state.Store // 测试可注入；空则用 workspaces.StateStore()
	platformQuotaSvc    *platformquota.Service
	platformBroker      *platformsecret.Broker

	// 平台 reply 事件消费分发（沙箱上报回复事件 → 应用层渠道投递）。
	platformReplyOnce  sync.Once
	platformReplyMu    sync.RWMutex
	channelReplySender ChannelReplySender

	// localHarnessMu 保护本地 harness 在线保障器（local 模式 LocalBackend.Start 调用）。
	localHarnessMu      sync.RWMutex
	localHarnessEnsurer platformbackend.LocalHarnessEnsurer

	// 沙箱内 DSH Web UI 反向代理（/harness-ui/*，管理员 JWT/票据鉴权）。
	dshMgrOnce sync.Once
	dshMgr     *dshProxyManager

	// 平台管理台应用作用域凭证（一次性票据 + scoped Cookie 签名密钥）。
	platformConsoleAuthOnce sync.Once
	platformConsoleAuthInst *platformConsoleAuth
}

// New 创建 Web 服务器实例。
//
// 这里体现了一条分界：**面板的"形状"是启动期决定的，面板展示的"内容"才是可热更新的**。
// 监听端口、路由表、CORS 白名单、鉴权密钥、pprof 开关都必须在 New 时定下来
// （监听器已经绑定、中间件已经装好、注册表已经建好），所以下面统一取一份启动快照来做这些决定；
// 而 /api/status、/api/groups 返回的内容每次请求都重新取快照，改了配置下一次请求就能看到。
func New(cfg config.Snapshot, obClient *onebot.Client, workspaces *workspace.Manager) *Server {
	startup := cfg()

	// 错误文案住在二进制外面（locales/ 目录），改一句不用重新编译。
	// 首跑时目录不存在，NewLocales 会把内嵌的出厂版本写出去。
	localeDir := apppath.GetWorkPath(localeDirName)
	locales := NewLocales(localeDir)

	gin.SetMode(gin.ReleaseMode)
	engine := gin.New()

	// 不信任任何代理头：gin 默认会采信 X-Forwarded-For，那样 c.ClientIP() 就成了
	// 请求方完全可控的值，登录限流只要每次换个假 IP 就能绕过。
	// 面板默认直连（内嵌同源 H5），这样最安全。
	// 若将来确实放在反代后面，要改成 SetTrustedProxies([]string{"反代IP"}) 而不是放开全部。
	_ = engine.SetTrustedProxies(nil)

	// 全局中间件。顺序有讲究：
	// Recovery 必须最外层——它得罩住后面所有中间件与处理器的 panic；
	// Telemetry 排在 Logger 前面，日志才能带上 trace_id（ctx 由 Telemetry 注入）。
	engine.Use(RecoveryMiddleware(locales))
	engine.Use(TelemetryMiddleware())
	engine.Use(LoggerMiddleware())
	engine.Use(CORSMiddleware(startup.CorsOrigins))

	s := &Server{
		cfg:          cfg,
		locales:      locales,
		engine:       engine,
		obClient:     obClient,
		workspaces:   workspaces,
		groupNames:   make(map[string]string),
		loginLimiter: newLoginRateLimiter(),
		startedAt:    time.Now(),
		localeReload: store.NewObserver(newLocalePoller(localeDir, localeWatchInterval), locales.Reload),
	}

	// 探针：无鉴权，注册在 engine 根上（不走 /api 的鉴权中间件）
	engine.GET("/healthz", s.handleHealthz())
	engine.GET("/readyz", s.handleReadyz())

	// harness 插件回调的内部接口（/internal/*，Bearer harness_token，仅回环使用）
	s.registerHarnessInternalRoutes(engine)
	// git smart HTTP 凭证代理（/gitproxy/*）：沙箱内原生 git 通过短期代理令牌访问项目代码仓库
	s.registerGitProxyRoute(engine)
	// 云 Harness 平台 API（/v1，随主程序始终挂载）
	s.registerPlatformRoutes(engine)
	// 平台管理端 API（/api/platform/*，独立鉴权：管理员 JWT 或应用作用域 Cookie）
	s.registerPlatformAPIRoutes(engine)

	// API 路由
	apiGroup := engine.Group("/api")
	// 统一错误出口挂在最前：鉴权失败也是通过 c.Error 上报的，挂晚了就接不住。
	// 它只处理错，接住之后按码和语言包写响应，业务 handler 里不再出现任何提示文案。
	apiGroup.Use(ErrorHandler(locales))
	apiGroup.POST("/login", handleLogin(startup.WebUsername, startup.WebPassword, startup.JWTSecret, s.loginLimiter))
	apiGroup.Use(AuthMiddleware(startup.JWTSecret))
	{
		apiGroup.GET("/status", s.handleAPIStatus())
		apiGroup.GET("/workspaces", s.handleAPIWorkspaces())
		// 全部账号的会话平铺（面板「全部会话」视图）
		apiGroup.GET("/sessions", s.handleAPISessions())
		// 异常现场：窗口太小、节点重试超限等（alerts 表）
		apiGroup.GET("/alerts", s.handleAPIAlerts())
		apiGroup.GET("/workspaces/:wid/groups", s.handleAPIWorkspaceGroups())
		apiGroup.GET("/workspaces/:wid/groups/:gid", s.handleAPIWorkspaceMessages())
		// 管理端「项目」页：项目 CRUD、归档、知识来源与云文档发布配置、群映射与派活管理员
		apiGroup.GET("/projects", s.handleAPIProjects())
		apiGroup.POST("/projects", s.handleAPICreateProject())
		apiGroup.GET("/projects/:pid", s.handleAPIProject())
		apiGroup.PUT("/projects/:pid", s.handleAPIUpdateProject())
		apiGroup.POST("/projects/:pid/archive", s.handleAPIArchiveProject())
		apiGroup.DELETE("/projects/:pid", s.handleAPIDeleteProject())
		apiGroup.POST("/object-storage/test", s.handleAPIObjectStorageTest())
		apiGroup.GET("/gitproxy/audits", s.handleAPIGitProxyAudits())
		apiGroup.POST("/projects/:pid/groups", s.handleAPIMapGroup())
		apiGroup.DELETE("/projects/:pid/groups/:wid/:gid", s.handleAPIUnmapGroup())
		// 管理端「机器人与群」页：群级开关 / 管理指令管理员 / 根会话 / 项目归属，账号只记录开关
		apiGroup.GET("/group-settings", s.handleAPIGroupSettings())
		apiGroup.GET("/group-settings/:wid/:gid/members", s.handleAPIGroupMembers())
		apiGroup.PUT("/group-settings/:wid/:gid", s.handleAPIUpdateGroupSettings())
		apiGroup.GET("/workspace-settings", s.handleAPIWorkspaceSettings())
		apiGroup.PUT("/workspace-settings/:wid", s.handleAPIUpdateWorkspaceSettings())
		// 旧接口：仅单工作空间时保留（多工作空间下返回 400，避免两个账号的数据混排）
		apiGroup.GET("/groups", s.handleAPIGroups())
		apiGroup.GET("/groups/:id", s.handleAPIMessages())
		apiGroup.POST("/logout", handleLogout())

		// 运行时诊断：恒定可用，不受 enable_pprof 影响。
		// goroutine 概览走 runtime.Stack 自取，没有采样式开销，没必要跟着 pprof 一起关。
		apiGroup.GET("/diagnostics", handleDiagnostics(startup, s.startedAt))

		if startup.EnablePprof {
			registerPprof(apiGroup.Group("/debug"))
			logutil.Warn("pprof 已开放", "path", "/api/debug/pprof/", "提示", "需 JWT；用完建议关掉 runtime.enable_pprof")
		}
	}

	// SPA fallback：非 /api/* 路径返回前端静态文件
	engine.NoRoute(s.serveFrontend)

	addr := fmt.Sprintf(":%d", startup.WebPort)
	s.httpServer = &http.Server{
		Addr:         addr,
		Handler:      engine,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	logutil.Info("Web API 服务已就绪", "addr", fmt.Sprintf("http://localhost%s", addr))
	return s
}

// frontendFilePath 将请求路径映射到嵌入文件系统中的实际路径
func frontendFilePath(requestPath string) string {
	p := strings.TrimPrefix(requestPath, "/")
	if p == "" {
		p = "index.html"
	}
	return "static/frontend/" + p
}

// serveFrontend 提供前端 SPA 静态文件服务
func (s *Server) serveFrontend(c *gin.Context) {
	filePath := frontendFilePath(c.Request.URL.Path)

	data, err := frontendFS.ReadFile(filePath)
	if err != nil {
		// 文件不存在，fallback 到 index.html（SPA 路由）
		data, err = frontendFS.ReadFile("static/frontend/index.html")
		if err != nil {
			c.String(http.StatusOK, "前端资源未构建。开发模式请启动 Vite dev server，访问 http://localhost:8080/api/status 查看 API。")
			return
		}
		c.Data(http.StatusOK, "text/html; charset=utf-8", data)
		return
	}

	// 根据实际文件扩展名检测 MIME 类型
	contentType := mime.TypeByExtension(filepath.Ext(filePath))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	c.Data(http.StatusOK, contentType, data)
}

// Start 启动 Web 服务（阻塞执行）
func (s *Server) Start() error {
	if err := s.httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

// RunLocaleWatch 阻塞监听 locales/ 目录的变化，直到 ctx 取消。
//
// 生命周期归调用方（app 的生命周期 ctx）：它不退出会拖住优雅关闭。
// 单独一个方法而不是塞进 Start：Start 是 httpServer.ListenAndServe，阻塞在那里，
// 再起一个循环只能靠新的 goroutine，而那正是调用方（app）该决定的事。
func (s *Server) RunLocaleWatch(ctx context.Context) error {
	return s.localeReload.Run(ctx)
}

// Shutdown 优雅关闭 Web 服务，顺序对优雅下线是本质的：
//
//  1. 置 draining → /readyz 立刻转 503
//  2. 等 shutdown_delay_sec（默认 0）
//  3. 才停监听、等在途请求收尾
//
// 第 2 步不能省：http.Server.Shutdown 会**立即关闭监听器**，之后再来的探针
// 连连接都建不起来，503 就没有任何观察窗口——等于白标。只有先亮出"我不ready了"、
// 留出时间让调用方（k8s endpoints、LB、nginx upstream）把流量摘走，再停监听，
// 顺序才成立。
//
// 所以这个等待**只在有调用方观察时才有意义**（k8s/LB 后面）。
// 直连单机跑的时候没有观察者，等待纯属拖慢退出，因此默认 0 = 不等待、行为与改造前一致。
func (s *Server) Shutdown(ctx context.Context) error {
	s.draining.Store(true)

	// 关闭延迟实时读：它在"开始关闭"这一刻才被用到，读最新的比读启动时的更贴合意图
	if delay := s.cfg().ShutdownDelay; delay > 0 {
		logutil.Info("已置为 not-ready，等待流量摘除后再停监听", "等待", delay.String())
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			// 上层给的关闭预算用完了，跳过等待直接关，不要卡住整个退出流程
			logutil.Warn("等待流量摘除被取消，直接关闭监听", "err", ctx.Err())
		}
	}

	logutil.Info("正在关闭 Web 管理面板...")
	s.platformMu.Lock()
	disp := s.platformWebhookDisp
	s.platformMu.Unlock()
	if disp != nil {
		disp.Close()
	}
	return s.httpServer.Shutdown(ctx)
}

// HasFrontend 检查前端构建产物是否已嵌入
func (s *Server) HasFrontend() bool {
	_, err := frontendFS.ReadFile("static/frontend/index.html")
	return err == nil
}
