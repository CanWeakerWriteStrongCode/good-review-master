package server

import (
	"good-review-master/logutil"
	platformapi "good-review-master/platform/api"

	"github.com/gin-gonic/gin"
)

// registerPlatformRoutes 按 platform.enabled 挂载云 Harness 平台 /v1 接口。
// 关闭时不注册任何 /v1 路由；开启时若数据库未就绪只记日志并跳过默认租户 seed（health 仍可用）。
func (s *Server) registerPlatformRoutes(engine *gin.Engine) {
	startup := s.cfg()
	if !startup.Platform.Enabled {
		return
	}

	st := s.harnessStore()
	if st == nil {
		logutil.Error("平台已启用但 state Store 未初始化，跳过默认租户/App seed")
	}
	if err := platformapi.RegisterRoutes(engine, platformapi.Options{
		Enabled:       startup.Platform.Enabled,
		BasePath:      startup.Platform.BasePath,
		DefaultTenant: startup.Platform.DefaultTenant,
		DefaultApp:    startup.Platform.DefaultApp,
		JWTSecret:     startup.JWTSecret,
		Store:         st,
	}); err != nil {
		logutil.Error("平台路由注册失败（默认租户/App seed 出错）", "err", err)
		return
	}
	logutil.Info("平台 API 已挂载",
		"base_path", startup.Platform.BasePath,
		"default_tenant", startup.Platform.DefaultTenant,
		"default_app", startup.Platform.DefaultApp)
}
