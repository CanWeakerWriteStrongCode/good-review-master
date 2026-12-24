package server

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"

	"good-review-master/logutil"
	platformapi "good-review-master/platform/api"
	platformsandbox "good-review-master/platform/sandbox"
	platformsession "good-review-master/platform/session"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
)

// registerPlatformRoutes 按 platform.enabled 挂载云 Harness 平台 /v1 接口。
func (s *Server) registerPlatformRoutes(engine *gin.Engine) {
	startup := s.cfg()
	if !startup.Platform.Enabled {
		return
	}

	st := s.platformStoreRef()
	var svc *platformsession.Service
	if st != nil {
		svc = s.getPlatformService(st)
	} else {
		logutil.Error("平台已启用但 state Store 未初始化，跳过默认租户/App seed 与 SessionService")
	}
	if err := platformapi.RegisterRoutes(engine, platformapi.Options{
		Enabled:        startup.Platform.Enabled,
		BasePath:       startup.Platform.BasePath,
		DefaultTenant:  startup.Platform.DefaultTenant,
		DefaultApp:     startup.Platform.DefaultApp,
		JWTSecret:      startup.JWTSecret,
		Store:          st,
		SessionService: svc,
	}); err != nil {
		logutil.Error("平台路由注册失败（默认租户/App seed 出错）", "err", err)
		return
	}
	logutil.Info("平台 API 已挂载",
		"base_path", startup.Platform.BasePath,
		"default_tenant", startup.Platform.DefaultTenant,
		"default_app", startup.Platform.DefaultApp)
}

func (s *Server) platformStoreRef() *state.Store {
	if s.platformStore != nil {
		return s.platformStore
	}
	return s.harnessStore()
}

func (s *Server) getPlatformService(st *state.Store) *platformsession.Service {
	s.platformMu.Lock()
	defer s.platformMu.Unlock()
	if s.platformSessionSvc != nil {
		return s.platformSessionSvc
	}
	cfg := s.cfg()
	root := filepath.Join(cfg.Harness.WorkspaceRoot, "platform")
	provider := platformsandbox.NewLocalProcessProvider(root)
	bridge := platformsession.NewHTTPBridge(cfg.Harness.PluginURL, cfg.HarnessToken, nil)
	svc := platformsession.NewService(platformsession.Options{
		Store:         st,
		Provider:      provider,
		Bridge:        bridge,
		DefaultTenant: cfg.Platform.DefaultTenant,
		DefaultApp:    cfg.Platform.DefaultApp,
		WorkspaceRoot: root,
	})
	s.platformSessionSvc = svc
	// 首次构建同步清理上次进程遗留的非终态 Run（同一进程只构建一次）。
	svc.RecoverStaleRuns(context.Background())
	return svc
}

// handleInternalPlatformEvent 接收插件桥接器回传的 Run 事件（Bearer harness_token，挂在 /internal/* 下）。
func (s *Server) handleInternalPlatformEvent(c *gin.Context) {
	st := s.platformStoreRef()
	if st == nil || !s.cfg().Platform.Enabled {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "平台未启用或存储未初始化"})
		return
	}
	var ev platformsession.BridgeEvent
	if err := c.ShouldBindJSON(&ev); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求体不是合法 JSON"})
		return
	}
	svc := s.getPlatformService(st)
	if err := svc.HandleBridgeEvent(c.Request.Context(), ev); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, platformsession.ErrNotFound) {
			status = http.StatusNotFound
		} else if errors.Is(err, platformsession.ErrInvalidInput) {
			status = http.StatusBadRequest
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
