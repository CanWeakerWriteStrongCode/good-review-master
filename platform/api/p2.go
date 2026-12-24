package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"good-review-master/knowledge"
	platknowledge "good-review-master/platform/knowledge"
	sessionpkg "good-review-master/platform/session"
	templatesvc "good-review-master/platform/template"

	"github.com/gin-gonic/gin"
)

// TemplateServiceAPI 路由层用到的模板服务接口。
type TemplateServiceAPI interface {
	CreateVersion(ctx context.Context, tenantID string, in templatesvc.Input) (templatesvc.View, error)
	ListLatest(ctx context.Context, tenantID string) ([]templatesvc.View, error)
	Get(ctx context.Context, tenantID, id string) (templatesvc.View, error)
	Rollback(ctx context.Context, tenantID, templateID string) (templatesvc.View, error)
}

// KnowledgeSourceManagerAPI 路由层用到的知识源管理接口。
type KnowledgeSourceManagerAPI interface {
	Create(ctx context.Context, tenantID, appID, typ, name string, cfg map[string]any) (platknowledge.View, error)
	Get(ctx context.Context, tenantID, id string) (platknowledge.View, error)
	List(ctx context.Context, tenantID, appID, typ string) ([]platknowledge.View, error)
	Update(ctx context.Context, tenantID, id string, cfg map[string]any, status string) (platknowledge.View, error)
	Delete(ctx context.Context, tenantID, id string) error
}

// GitProxyIssuerAPI 平台会话 Git 代理地址签发接口（*knowledge.Service 实现）。
type GitProxyIssuerAPI interface {
	ProxyURLForPlatformScope(ctx context.Context, scope, proxyBase string) (*knowledge.GitProxyRepoURL, error)
}

func registerP2Routes(auth *gin.RouterGroup, opts Options) {
	if opts.TemplateService != nil {
		auth.GET("/templates", func(c *gin.Context) {
			tenantID, _ := scopeOf(c, opts.DefaultTenant, opts.DefaultApp)
			views, err := opts.TemplateService.ListLatest(c.Request.Context(), tenantID)
			if err != nil {
				writeError(c, http.StatusInternalServerError, "INTERNAL_ERROR", "server_error", "查询模板失败")
				return
			}
			writeOK(c, views)
		})
		auth.POST("/templates", func(c *gin.Context) {
			tenantID, _ := scopeOf(c, opts.DefaultTenant, opts.DefaultApp)
			var in templatesvc.Input
			if err := c.ShouldBindJSON(&in); err != nil {
				writeError(c, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid_request", "请求体不是合法模板 JSON")
				return
			}
			v, err := opts.TemplateService.CreateVersion(c.Request.Context(), tenantID, in)
			if err != nil {
				writeP2Error(c, err)
				return
			}
			writeData(c, http.StatusCreated, v)
		})
		auth.GET("/templates/:id", func(c *gin.Context) {
			tenantID, _ := scopeOf(c, opts.DefaultTenant, opts.DefaultApp)
			v, err := opts.TemplateService.Get(c.Request.Context(), tenantID, c.Param("id"))
			if err != nil {
				writeP2Error(c, err)
				return
			}
			writeOK(c, v)
		})
		auth.POST("/templates/:id/rollback", func(c *gin.Context) {
			tenantID, _ := scopeOf(c, opts.DefaultTenant, opts.DefaultApp)
			v, err := opts.TemplateService.Rollback(c.Request.Context(), tenantID, c.Param("id"))
			if err != nil {
				writeP2Error(c, err)
				return
			}
			writeData(c, http.StatusCreated, v)
		})
	}

	if opts.KnowledgeMgr != nil {
		auth.GET("/knowledge-sources", func(c *gin.Context) {
			tenantID, appID := scopeOf(c, opts.DefaultTenant, opts.DefaultApp)
			if qApp := strings.TrimSpace(c.Query("app_id")); qApp != "" {
				appID = qApp
			}
			views, err := opts.KnowledgeMgr.List(c.Request.Context(), tenantID, appID, c.Query("type"))
			if err != nil {
				writeP2Error(c, err)
				return
			}
			writeOK(c, views)
		})
		auth.POST("/knowledge-sources", func(c *gin.Context) {
			tenantID, appID := scopeOf(c, opts.DefaultTenant, opts.DefaultApp)
			var req struct {
				AppID  string         `json:"app_id"`
				Type   string         `json:"type"`
				Name   string         `json:"name"`
				Config map[string]any `json:"config"`
			}
			if err := c.ShouldBindJSON(&req); err != nil {
				writeError(c, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid_request", "请求体不是合法 JSON")
				return
			}
			if strings.TrimSpace(req.AppID) != "" {
				appID = strings.TrimSpace(req.AppID)
			}
			v, err := opts.KnowledgeMgr.Create(c.Request.Context(), tenantID, appID, strings.TrimSpace(req.Type), strings.TrimSpace(req.Name), req.Config)
			if err != nil {
				writeP2Error(c, err)
				return
			}
			writeData(c, http.StatusCreated, v)
		})
		auth.GET("/knowledge-sources/:id", func(c *gin.Context) {
			tenantID, _ := scopeOf(c, opts.DefaultTenant, opts.DefaultApp)
			v, err := opts.KnowledgeMgr.Get(c.Request.Context(), tenantID, c.Param("id"))
			if err != nil {
				writeP2Error(c, err)
				return
			}
			writeOK(c, v)
		})
		auth.PUT("/knowledge-sources/:id", func(c *gin.Context) {
			tenantID, _ := scopeOf(c, opts.DefaultTenant, opts.DefaultApp)
			var req struct {
				Config map[string]any `json:"config"`
				Status string         `json:"status"`
			}
			if err := c.ShouldBindJSON(&req); err != nil {
				writeError(c, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid_request", "请求体不是合法 JSON")
				return
			}
			v, err := opts.KnowledgeMgr.Update(c.Request.Context(), tenantID, c.Param("id"), req.Config, req.Status)
			if err != nil {
				writeP2Error(c, err)
				return
			}
			writeOK(c, v)
		})
		auth.DELETE("/knowledge-sources/:id", func(c *gin.Context) {
			tenantID, _ := scopeOf(c, opts.DefaultTenant, opts.DefaultApp)
			if err := opts.KnowledgeMgr.Delete(c.Request.Context(), tenantID, c.Param("id")); err != nil {
				writeP2Error(c, err)
				return
			}
			writeOK(c, gin.H{"deleted": true})
		})
	}

	if opts.GitProxyIssuer != nil && opts.SessionService != nil {
		auth.POST("/sessions/:id/git-proxy-url", func(c *gin.Context) {
			tenantID, _ := scopeOf(c, opts.DefaultTenant, opts.DefaultApp)
			sessionID := c.Param("id")
			if _, err := opts.SessionService.GetSession(c.Request.Context(), tenantID, sessionID); err != nil {
				writeSessionError(c, err)
				return
			}
			var body struct {
				SourceID string `json:"source_id"`
			}
			_ = c.ShouldBindJSON(&body)
			scope := "psess~" + sessionID
			if strings.TrimSpace(body.SourceID) != "" {
				scope += "~" + strings.TrimSpace(body.SourceID)
			}
			base := strings.TrimSpace(opts.PublicBaseURLForProxy)
			if base == "" {
				base = proxyBaseOfRequest(c)
			}
			info, err := opts.GitProxyIssuer.ProxyURLForPlatformScope(c.Request.Context(), scope, base)
			if err != nil {
				writeP2Error(c, err)
				return
			}
			writeOK(c, info)
		})
	}

	if opts.Store != nil {
		auth.GET("/audit", func(c *gin.Context) {
			tenantID, _ := scopeOf(c, opts.DefaultTenant, opts.DefaultApp)
			limit, _ := strconv.Atoi(c.Query("limit"))
			if limit <= 0 {
				limit = 100
			}
			rows, err := opts.Store.ListPlatformAuditLogs(c.Request.Context(), tenantID, c.Query("app_id"), c.Query("session_id"), limit)
			if err != nil {
				writeError(c, http.StatusInternalServerError, "INTERNAL_ERROR", "server_error", "查询审计失败")
				return
			}
			writeOK(c, rows)
		})
	}
}

func proxyBaseOfRequest(c *gin.Context) string {
	scheme := "http"
	if c.Request.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + c.Request.Host
}

func writeP2Error(c *gin.Context, err error) {
	switch {
	case errors.Is(err, templatesvc.ErrNotFound), errors.Is(err, platknowledge.ErrNotFound), errors.Is(err, platknowledge.ErrAccessDenied), errors.Is(err, sessionpkg.ErrNotFound):
		writeError(c, http.StatusNotFound, "NOT_FOUND", "not_found", "资源不存在或不可访问")
	case errors.Is(err, platknowledge.ErrInvalidConfig):
		writeError(c, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid_request", err.Error())
	default:
		// 校验类错误（如 repo_url 非法）返回 400；其余按 500 处理，不泄露密钥。
		msg := err.Error()
		if strings.Contains(msg, "repo_url") || strings.Contains(msg, "仓库") || strings.Contains(msg, "必须") || strings.Contains(msg, "name") || strings.Contains(msg, "endpoint") {
			writeError(c, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid_request", msg)
			return
		}
		writeError(c, http.StatusInternalServerError, "INTERNAL_ERROR", "server_error", "操作失败，请稍后重试")
	}
}
