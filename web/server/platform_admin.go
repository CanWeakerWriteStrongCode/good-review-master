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

// registerPlatformAdminRoutes 在已挂 AuthMiddleware 的 /api 分组下挂载 /api/platform/* 管理端接口。
// 受 platform.enabled 开关控制；关闭时不注册，与 P5 前行为完全一致。
func (s *Server) registerPlatformAdminRoutes(group *gin.RouterGroup) {
	startup := s.cfg()
	if !startup.Platform.Enabled {
		return
	}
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
// 页面本身是纯静态 HTML（无任何敏感数据），所有数据请求都走 /api/platform/* 的 JWT 鉴权。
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
