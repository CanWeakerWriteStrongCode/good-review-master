// Package adminapi 实现云 Harness 平台管理端接口（挂载在 /api/platform，由平台独立鉴权中间件注入身份：
// 管理员 JWT 拥有全局管理能力；应用作用域 Cookie 仅可访问绑定租户/App 的云 Harness 会话能力）。
//
// 与对外 /v1（面向外部接入方，使用 API Key scopes 隔离）区分：
// 这里面向平台管理员，可跨租户查看/管理租户、App、API Key、模板、配额、会话、审计与用量，
// 所有写操作均写入 platform_audit_logs 审计表（actor 取 JWT sub）。
package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"good-review-master/logutil"
	platformapikey "good-review-master/platform/apikey"
	platformquota "good-review-master/platform/quota"
	platformsecret "good-review-master/platform/secret"
	templatesvc "good-review-master/platform/template"
	webhookservice "good-review-master/platform/webhook"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
)

// SessionAdmin 管理端需要的会话生命周期操作（由 platform/session.Service 满足）。
type SessionAdmin interface {
	StopSession(ctx context.Context, tenantID, id string) (state.PlatformSession, error)
	CancelRun(ctx context.Context, tenantID, runID string) (state.PlatformRun, error)
}

// Options 管理端路由依赖。
type Options struct {
	Store         *state.Store
	DefaultTenant string
	DefaultApp    string
	Templates     *templatesvc.Service
	APIKeys       *platformapikey.Service
	Webhooks      *webhookservice.Manager
	Broker        *platformsecret.Broker
	Quota         *platformquota.Service
	Sessions      SessionAdmin
	RuntimeLabel  string // 运行模式标签（local / opensandbox），用于概览展示
}

// RegisterRoutes 在给定 group（已挂平台独立鉴权中间件，路径为 /api/platform）下注册管理端接口。
func RegisterRoutes(group *gin.RouterGroup, opts Options) {
	if opts.DefaultTenant == "" {
		opts.DefaultTenant = "default"
	}
	if opts.DefaultApp == "" {
		opts.DefaultApp = "default"
	}
	// 管理接口只允许平台管理员 JWT；scoped 应用凭证一律 403。
	g := group.Group("", RequireAdmin())
	// 云 Harness 会话相关接口允许 scoped 凭证，但处理函数内强制校验归属/过滤。
	harness := group

	g.GET("/overview", func(c *gin.Context) {
		overview(c, opts)
	})

	// ---------- 租户与 App ----------
	g.GET("/tenants", func(c *gin.Context) {
		rows, err := opts.Store.ListPlatformTenants(c.Request.Context())
		if err != nil {
			fail(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"items": rows})
	})
	g.POST("/tenants", func(c *gin.Context) {
		var req struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Status string `json:"status"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.ID) == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "id 必填且请求体须为合法 JSON"})
			return
		}
		row, created, err := opts.Store.CreatePlatformTenant(c.Request.Context(), state.PlatformTenant{
			ID: strings.TrimSpace(req.ID), Name: strings.TrimSpace(req.Name), Status: strings.TrimSpace(req.Status),
		})
		if err != nil {
			fail(c, err)
			return
		}
		audit(c, opts, "tenant", row.ID, "tenant.create", map[string]any{"name": row.Name})
		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		c.JSON(status, row)
	})
	g.PUT("/tenants/:id", func(c *gin.Context) {
		id := c.Param("id")
		var req struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体不是合法 JSON"})
			return
		}
		if id == opts.DefaultTenant && req.Status == "suspended" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "不能停用平台默认租户（避免把管理端默认上下文锁死）"})
			return
		}
		row, ok, err := opts.Store.UpdatePlatformTenant(c.Request.Context(), id, strings.TrimSpace(req.Name), strings.TrimSpace(req.Status))
		if err != nil {
			fail(c, err)
			return
		}
		if !ok {
			c.JSON(http.StatusNotFound, gin.H{"error": "租户不存在"})
			return
		}
		audit(c, opts, "tenant", id, "tenant.update", map[string]any{"name": row.Name, "status": row.Status})
		c.JSON(http.StatusOK, row)
	})
	g.GET("/apps", func(c *gin.Context) {
		rows, err := opts.Store.ListPlatformApps(c.Request.Context(), c.Query("tenant_id"))
		if err != nil {
			fail(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"items": rows})
	})
	g.POST("/apps", func(c *gin.Context) {
		var req struct {
			TenantID    string `json:"tenant_id"`
			ID          string `json:"id"`
			Name        string `json:"name"`
			Description string `json:"description"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.TenantID) == "" || strings.TrimSpace(req.ID) == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "tenant_id 与 id 必填"})
			return
		}
		row, created, err := opts.Store.CreatePlatformApp(c.Request.Context(), state.PlatformApp{
			TenantID: strings.TrimSpace(req.TenantID), ID: strings.TrimSpace(req.ID),
			Name: strings.TrimSpace(req.Name), Description: strings.TrimSpace(req.Description),
		})
		if err != nil {
			fail(c, err)
			return
		}
		audit(c, opts, row.TenantID, row.ID, "app.create", map[string]any{"name": row.Name})
		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		c.JSON(status, row)
	})
	g.PUT("/apps/:tenant/:app", func(c *gin.Context) {
		tenantID, appID := c.Param("tenant"), c.Param("app")
		var req struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Status      string `json:"status"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体不是合法 JSON"})
			return
		}
		if tenantID == opts.DefaultTenant && appID == opts.DefaultApp && req.Status == "suspended" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "不能停用平台默认 App"})
			return
		}
		row, ok, err := opts.Store.UpdatePlatformApp(c.Request.Context(), tenantID, appID,
			strings.TrimSpace(req.Name), strings.TrimSpace(req.Description), strings.TrimSpace(req.Status))
		if err != nil {
			fail(c, err)
			return
		}
		if !ok {
			c.JSON(http.StatusNotFound, gin.H{"error": "App 不存在"})
			return
		}
		audit(c, opts, tenantID, appID, "app.update", map[string]any{"name": row.Name, "status": row.Status})
		c.JSON(http.StatusOK, row)
	})

	// ---------- API Key ----------
	g.GET("/api-keys", func(c *gin.Context) {
		if opts.APIKeys == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "API Key 服务未初始化"})
			return
		}
		rows, err := opts.APIKeys.List(c.Request.Context(), c.Query("tenant_id"), c.Query("app_id"))
		if err != nil {
			fail(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"items": rows})
	})
	g.POST("/api-keys", func(c *gin.Context) {
		if opts.APIKeys == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "API Key 服务未初始化"})
			return
		}
		var req struct {
			TenantID      string   `json:"tenant_id"`
			AppID         string   `json:"app_id"`
			Name          string   `json:"name"`
			Scopes        []string `json:"scopes"`
			ExpiresInDays int      `json:"expires_in_days"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体不是合法 JSON"})
			return
		}
		if strings.TrimSpace(req.TenantID) == "" {
			req.TenantID = opts.DefaultTenant
		}
		if strings.TrimSpace(req.AppID) == "" {
			req.AppID = opts.DefaultApp
		}
		created, err := opts.APIKeys.Create(c.Request.Context(), req.TenantID, req.AppID, req.Name, req.Scopes, req.ExpiresInDays)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		audit(c, opts, "apikey", created.Info.ID, "apikey.create", map[string]any{"tenant_id": req.TenantID, "app_id": req.AppID, "scopes": created.Info.Scopes})
		c.JSON(http.StatusCreated, created)
	})
	g.DELETE("/api-keys/:id", func(c *gin.Context) {
		if opts.APIKeys == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "API Key 服务未初始化"})
			return
		}
		tenantID := c.Query("tenant_id")
		if tenantID == "" {
			tenantID = opts.DefaultTenant
		}
		if err := opts.APIKeys.Revoke(c.Request.Context(), tenantID, c.Param("id")); err != nil {
			fail(c, err)
			return
		}
		audit(c, opts, "apikey", c.Param("id"), "apikey.revoke", map[string]any{"tenant_id": tenantID})
		c.JSON(http.StatusOK, gin.H{"revoked": true})
	})

	// ---------- 模板 ----------
	g.GET("/templates", func(c *gin.Context) {
		if opts.Templates == nil {
			c.JSON(http.StatusOK, gin.H{"items": []any{}})
			return
		}
		rows, err := opts.Templates.ListLatest(c.Request.Context(), c.Query("tenant_id"))
		if err != nil {
			fail(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"items": rows})
	})
	g.POST("/templates", func(c *gin.Context) {
		if opts.Templates == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "模板服务未初始化"})
			return
		}
		var in templatesvc.Input
		if err := c.ShouldBindJSON(&in); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "模板 JSON 不合法"})
			return
		}
		if strings.TrimSpace(in.TenantID) == "" {
			in.TenantID = c.Query("tenant_id")
		}
		v, err := opts.Templates.CreateVersion(c.Request.Context(), in.TenantID, in)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		audit(c, opts, "template", v.ID, "template.create_version", map[string]any{"name": v.Name, "version": v.Version})
		c.JSON(http.StatusCreated, v)
	})
	g.POST("/templates/:id/rollback", func(c *gin.Context) {
		if opts.Templates == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "模板服务未初始化"})
			return
		}
		v, err := opts.Templates.Rollback(c.Request.Context(), c.Query("tenant_id"), c.Param("id"))
		if err != nil {
			fail(c, err)
			return
		}
		audit(c, opts, "template", v.ID, "template.rollback", map[string]any{"new_version": v.Version})
		c.JSON(http.StatusCreated, v)
	})

	// ---------- Webhook ----------
	g.GET("/webhooks", func(c *gin.Context) {
		if opts.Webhooks == nil {
			c.JSON(http.StatusOK, gin.H{"items": []any{}})
			return
		}
		rows, err := opts.Webhooks.List(c.Request.Context(), c.Query("tenant_id"), c.Query("app_id"))
		if err != nil {
			fail(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"items": rows})
	})
	g.POST("/webhooks", func(c *gin.Context) {
		if opts.Webhooks == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Webhook 服务未初始化"})
			return
		}
		var req struct {
			TenantID    string   `json:"tenant_id"`
			AppID       string   `json:"app_id"`
			URL         string   `json:"url"`
			Events      []string `json:"events"`
			MaxAttempts int      `json:"max_attempts"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体不是合法 JSON"})
			return
		}
		if strings.TrimSpace(req.TenantID) == "" {
			req.TenantID = opts.DefaultTenant
		}
		created, err := opts.Webhooks.CreateWithOptions(c.Request.Context(), req.TenantID, req.AppID, req.URL, req.Events, req.MaxAttempts)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		audit(c, opts, "webhook", created.Info.ID, "webhook.create", map[string]any{"url": req.URL, "max_attempts": req.MaxAttempts})
		c.JSON(http.StatusCreated, created)
	})
	g.DELETE("/webhooks/:id", func(c *gin.Context) {
		if opts.Webhooks == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Webhook 服务未初始化"})
			return
		}
		tenantID := c.Query("tenant_id")
		if tenantID == "" {
			tenantID = opts.DefaultTenant
		}
		if err := opts.Webhooks.Delete(c.Request.Context(), tenantID, c.Param("id")); err != nil {
			fail(c, err)
			return
		}
		audit(c, opts, "webhook", c.Param("id"), "webhook.delete", map[string]any{"tenant_id": tenantID})
		c.JSON(http.StatusOK, gin.H{"deleted": true})
	})

	// ---------- 配额 ----------
	g.GET("/quotas", func(c *gin.Context) {
		rows, err := opts.Store.ListPlatformQuotas(c.Request.Context(), c.Query("tenant_id"))
		if err != nil {
			fail(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"items": rows})
	})
	g.PUT("/quotas", func(c *gin.Context) {
		var q state.PlatformQuota
		if err := c.ShouldBindJSON(&q); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "配额 JSON 不合法"})
			return
		}
		q.TenantID = strings.TrimSpace(q.TenantID)
		q.AppID = strings.TrimSpace(q.AppID)
		if err := platformquota.ValidateQuota(q); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if _, ok, err := opts.Store.GetPlatformTenant(q.TenantID); err != nil {
			fail(c, err)
			return
		} else if !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "租户不存在"})
			return
		}
		saved, err := opts.Store.UpsertPlatformQuota(c.Request.Context(), q)
		if err != nil {
			fail(c, err)
			return
		}
		audit(c, opts, q.TenantID, q.AppID, "quota.upsert", map[string]any{
			"max_concurrent_sessions": q.MaxConcurrentSessions, "api_qps": q.APIQPS,
		})
		c.JSON(http.StatusOK, saved)
	})
	g.DELETE("/quotas", func(c *gin.Context) {
		tenantID := strings.TrimSpace(c.Query("tenant_id"))
		if tenantID == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "tenant_id 必填"})
			return
		}
		if err := opts.Store.DeletePlatformQuota(c.Request.Context(), tenantID, strings.TrimSpace(c.Query("app_id"))); err != nil {
			fail(c, err)
			return
		}
		audit(c, opts, tenantID, c.Query("app_id"), "quota.delete", nil)
		c.JSON(http.StatusOK, gin.H{"deleted": true})
	})

	// ---------- 会话与 Run（支持 scoped 身份，服务端强制过滤与归属校验） ----------
	harness.GET("/sessions", func(c *gin.Context) {
		limit, _ := strconv.Atoi(c.Query("limit"))
		offset, _ := strconv.Atoi(c.Query("offset"))
		tenantID, appID := AccessScopeOf(c).FilterScope(c.Query("tenant_id"), c.Query("app_id"))
		rows, total, err := opts.Store.ListPlatformSessionsAdmin(c.Request.Context(), tenantID, appID, c.Query("status"), limit, offset)
		if err != nil {
			fail(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"items": rows, "total": total, "limit": limit, "offset": offset})
	})
	harness.GET("/sessions/:id", func(c *gin.Context) {
		sid := c.Param("id")
		sess, ok, err := opts.Store.GetPlatformSession(c.Request.Context(), sid)
		if err != nil {
			fail(c, err)
			return
		}
		if !ok || !AccessScopeOf(c).AllowsSession(sess.TenantID, sess.AppID) {
			c.JSON(http.StatusNotFound, gin.H{"error": "会话不存在"})
			return
		}
		sandboxes, _ := opts.Store.ListPlatformSandboxInstancesBySession(c.Request.Context(), sid)
		runs, _ := opts.Store.ListPlatformRunsBySession(c.Request.Context(), sid, 20)
		events, _ := opts.Store.ListPlatformSessionEvents(c.Request.Context(), sid, 0, "", 50)
		c.JSON(http.StatusOK, gin.H{
			"session": sess, "sandboxes": sandboxes, "runs": runs, "events": events,
		})
	})
	harness.DELETE("/sessions/:id", func(c *gin.Context) {
		if opts.Sessions == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "会话服务未初始化"})
			return
		}
		sid := c.Param("id")
		sess, ok, err := opts.Store.GetPlatformSession(c.Request.Context(), sid)
		if err != nil {
			fail(c, err)
			return
		}
		if !ok || !AccessScopeOf(c).AllowsSession(sess.TenantID, sess.AppID) {
			c.JSON(http.StatusNotFound, gin.H{"error": "会话不存在"})
			return
		}
		row, err := opts.Sessions.StopSession(c.Request.Context(), sess.TenantID, sid)
		if err != nil {
			fail(c, err)
			return
		}
		audit(c, opts, sess.TenantID, sid, "session.stop", map[string]any{"status": row.Status})
		c.JSON(http.StatusOK, row)
	})
	harness.POST("/runs/:id/cancel", func(c *gin.Context) {
		if opts.Sessions == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "会话服务未初始化"})
			return
		}
		runID := c.Param("id")
		run, ok, err := opts.Store.GetPlatformRun(c.Request.Context(), runID)
		if err != nil {
			fail(c, err)
			return
		}
		if !ok {
			c.JSON(http.StatusNotFound, gin.H{"error": "Run 不存在"})
			return
		}
		sess, ok, err := opts.Store.GetPlatformSession(c.Request.Context(), run.SessionID)
		if err != nil || !ok || !AccessScopeOf(c).AllowsSession(sess.TenantID, sess.AppID) {
			c.JSON(http.StatusNotFound, gin.H{"error": "Run 所属会话不存在"})
			return
		}
		updated, err := opts.Sessions.CancelRun(c.Request.Context(), sess.TenantID, runID)
		if err != nil {
			fail(c, err)
			return
		}
		audit(c, opts, sess.TenantID, runID, "run.cancel", map[string]any{"session_id": sess.ID})
		c.JSON(http.StatusOK, updated)
	})

	// ---------- 审计与用量 ----------
	g.GET("/audit", func(c *gin.Context) {
		cursorID, _ := strconv.ParseInt(c.Query("cursor_id"), 10, 64)
		limit, _ := strconv.Atoi(c.Query("limit"))
		rows, err := opts.Store.ListPlatformAuditLogsAdmin(c.Request.Context(), c.Query("tenant_id"), c.Query("app_id"), c.Query("session_id"), c.Query("action"), cursorID, limit)
		if err != nil {
			fail(c, err)
			return
		}
		var nextCursor int64
		if len(rows) > 0 {
			nextCursor = rows[len(rows)-1].ID
		}
		c.JSON(http.StatusOK, gin.H{"items": rows, "next_cursor_id": nextCursor})
	})
	g.GET("/usage", func(c *gin.Context) {
		tenantID, appID := c.Query("tenant_id"), c.Query("app_id")
		days, _ := strconv.Atoi(c.Query("days"))
		if days <= 0 || days > 365 {
			days = 7
		}
		since := time.Now().AddDate(0, 0, -days).Unix()
		daily, err := opts.Store.SummarizePlatformUsageDaily(c.Request.Context(), tenantID, appID, since)
		if err != nil {
			fail(c, err)
			return
		}
		var summary []state.PlatformUsageSummary
		if tenantID != "" {
			summary, err = opts.Store.SummarizePlatformUsage(c.Request.Context(), tenantID, appID, "")
			if err != nil {
				fail(c, err)
				return
			}
		} else {
			// 全部租户汇总
			tenants, err := opts.Store.ListPlatformTenants(c.Request.Context())
			if err != nil {
				fail(c, err)
				return
			}
			merged := map[string]state.PlatformUsageSummary{}
			for _, tn := range tenants {
				part, pErr := opts.Store.SummarizePlatformUsage(c.Request.Context(), tn.ID, appID, "")
				if pErr != nil {
					continue
				}
				for _, s := range part {
					key := s.Metric + "|" + s.Unit
					m := merged[key]
					m.Metric, m.Unit = s.Metric, s.Unit
					m.TotalValue += s.TotalValue
					m.Count += s.Count
					merged[key] = m
				}
			}
			summary = make([]state.PlatformUsageSummary, 0, len(merged))
			for _, m := range merged {
				summary = append(summary, m)
			}
		}
		c.JSON(http.StatusOK, gin.H{"summary": summary, "daily": daily, "days": days})
	})

	// ---------- 密钥轮换 ----------
	g.GET("/secrets/status", func(c *gin.Context) {
		if opts.Broker == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Secret Broker 未初始化"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"active_key_id": opts.Broker.ActiveKeyID()})
	})
	g.POST("/secrets/rotate", func(c *gin.Context) {
		if opts.Broker == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Secret Broker 未初始化"})
			return
		}
		rep, err := opts.Broker.RotateStore(c.Request.Context(), opts.Store)
		if err != nil {
			fail(c, err)
			return
		}
		audit(c, opts, "secret", "broker", "secret.rotate", map[string]any{
			"active_key_id": rep.ActiveKeyID, "rotated": rep.Rotated, "already_current": rep.AlreadyCurrent, "failures": len(rep.Failures),
		})
		c.JSON(http.StatusOK, rep)
	})
}

func overview(c *gin.Context, opts Options) {
	ctx := c.Request.Context()
	tenants, _ := opts.Store.ListPlatformTenants(ctx)
	apps, _ := opts.Store.ListPlatformApps(ctx, "")
	sandboxes, _ := opts.Store.ListRunningPlatformSandboxInstances(ctx)
	_, totalSessions, _ := opts.Store.ListPlatformSessionsAdmin(ctx, "", "", "", 1, 0)
	_, activeSessions, _ := opts.Store.ListPlatformSessionsAdmin(ctx, "", "", "ready", 1, 0)
	runningSessCount := int64(0)
	for _, st := range []string{state.PlatformSessionRunning, state.PlatformSessionCreating, state.PlatformSessionIdle} {
		_, n, _ := opts.Store.ListPlatformSessionsAdmin(ctx, "", "", st, 1, 0)
		runningSessCount += n
	}
	activeSessions += runningSessCount
	daily, _ := opts.Store.SummarizePlatformUsageDaily(ctx, "", "", time.Now().AddDate(0, 0, -7).Unix())
	c.JSON(http.StatusOK, gin.H{
		"tenants": len(tenants), "apps": len(apps),
		"sessions_total": totalSessions, "sessions_active": activeSessions,
		"sandboxes_running": len(sandboxes), "usage_daily_7d": daily,
		"runtime_mode": opts.RuntimeMode(), "active_key_id": activeKeyIDOf(opts),
	})
}

// RuntimeMode 可选注入：运行模式标签（local / opensandbox），由外部 Options 字段设置。
func (opts Options) RuntimeMode() string {
	if opts.RuntimeLabel != "" {
		return opts.RuntimeLabel
	}
	return "local"
}

func activeKeyIDOf(opts Options) string {
	if opts.Broker == nil {
		return ""
	}
	return opts.Broker.ActiveKeyID()
}

func audit(c *gin.Context, opts Options, tenantID, target, action string, detail map[string]any) {
	if opts.Store == nil {
		return
	}
	actor, _ := c.Get("username")
	actorStr, _ := actor.(string)
	if actorStr == "" {
		actorStr = "admin-jwt"
	}
	body, _ := json.Marshal(detail)
	if err := opts.Store.AppendPlatformAuditLog(context.Background(), state.PlatformAuditLog{
		TenantID: tenantID, Actor: actorStr, Action: action, Target: target, Status: "success", DetailJSON: string(body),
	}); err != nil {
		logutil.Warn("平台管理端审计落库失败", "action", action, "err", err)
	}
}

func fail(c *gin.Context, err error) {
	var qe *state.PlatformQuotaExceededError
	if errors.As(err, &qe) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": qe.Error(), "code": "QUOTA_EXCEEDED"})
		return
	}
	if errors.Is(err, state.ErrInvalidPlatformScope) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "参数非法或关联租户不存在/状态无效"})
		return
	}
	logutil.Warn("平台管理接口查询失败", "err", err, "path", c.Request.URL.Path)
	c.JSON(http.StatusInternalServerError, gin.H{"error": "平台内部查询失败"})
}
