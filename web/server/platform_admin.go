package server

import (
	"net/http"

	"good-review-master/logutil"
	platformadmin "good-review-master/platform/adminapi"
	platformapikey "good-review-master/platform/apikey"
	templatesvc "good-review-master/platform/template"
	webhookservice "good-review-master/platform/webhook"

	"github.com/gin-gonic/gin"
)

// registerPlatformAPIRoutes 挂载 /api/platform/* 平台接口（独立鉴权，不经过 /api 主面板 AuthMiddleware）。
// 票据兑换接口是唯一无需既有登录态的入口（凭证即一次性票据）；其余接口统一走平台鉴权中间件。
func (s *Server) registerPlatformAPIRoutes(engine *gin.Engine) {
	startup := s.cfg()
	group := engine.Group("/api/platform")
	group.POST("/console-exchange", s.handlePlatformConsoleExchange)
	group.Use(PlatformAuthMiddleware(startup.JWTSecret, s.getPlatformConsoleAuth()))
	group.GET("/console-session", s.handlePlatformConsoleSession)
	group.POST("/console-ticket", platformadmin.RequireAdmin(), s.handlePlatformConsoleTicket)
	s.registerPlatformAdminRoutes(group)
}

// registerPlatformAdminRoutes 在已挂平台鉴权中间件的 /api/platform 分组下挂载管理端与会话能力接口。
// 平台管理端接口随平台始终挂载（平台层随软件启动，应用是否使用由 app_harness 控制）。
func (s *Server) registerPlatformAdminRoutes(group *gin.RouterGroup) {
	startup := s.cfg()
	st := s.platformStoreRef()
	if st == nil {
		return
	}
	svc := s.getPlatformService(st)
	passphrase := startup.CredentialKey
	if passphrase == "" {
		passphrase = startup.JWTSecret
	}
	broker, _ := s.getPlatformBroker(passphrase)
	quotaSvc := s.getPlatformQuotaService(st)
	platformadmin.RegisterRoutes(group, platformadmin.Options{
		Store:         st,
		DefaultTenant: startup.Platform.DefaultTenant,
		DefaultApp:    startup.Platform.DefaultApp,
		Templates:     templatesvc.NewService(st),
		APIKeys:       platformapikey.NewService(st),
		Webhooks:      webhookservice.NewManager(st, broker),
		Broker:        broker,
		Quota:         quotaSvc,
		Sessions:      svc,
		RuntimeLabel:  startup.Platform.Runtime,
	})
	s.registerPlatformDSHAdminRoutes(group)
	logutil.Info("平台管理端 API 已挂载", "base_path", "/api/platform")
}

// registerPlatformConsole 挂载内嵌平台管理台（/platform-console 与 /platform-console/）。
// 页面本身是纯静态 HTML（无任何敏感数据），所有数据请求都走 /api/platform/* 的平台独立鉴权
// （管理员 JWT 或一次性入口票据兑换的应用作用域 Cookie）。
func (s *Server) registerPlatformConsole(engine *gin.Engine) {
	handler := func(c *gin.Context) {
		data, err := platformConsoleFS.ReadFile("static/platform/index.html")
		if err != nil {
			c.String(http.StatusInternalServerError, "platform console asset missing")
			return
		}
		c.Header("Cache-Control", "no-cache")
		c.Data(http.StatusOK, "text/html; charset=utf-8", data)
	}
	engine.GET("/platform-console", handler)
	engine.GET("/platform-console/", handler)
	s.registerPlatformDSHProxyRoutes(engine)
}
