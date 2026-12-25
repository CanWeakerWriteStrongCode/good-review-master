package api

import (
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

func registerP3Routes(auth *gin.RouterGroup, opts Options) {
	// API Key 管理：JWT 管理端或带 apikeys:admin 的 API Key 可管理；普通业务 API Key 无权操作。
	akMiddleware := requireScope("apikeys:admin")
	if opts.APIKeyService != nil {
		auth.GET("/api-keys", akMiddleware, func(c *gin.Context) {
			tenantID, appID := scopeOf(c, opts.DefaultTenant, opts.DefaultApp)
			if !isAPIKeyReq(c) && strings.TrimSpace(c.Query("app_id")) != "" {
				appID = strings.TrimSpace(c.Query("app_id"))
			}
			views, err := opts.APIKeyService.List(c.Request.Context(), tenantID, appID)
			if err != nil {
				writeError(c, http.StatusInternalServerError, "INTERNAL_ERROR", "server_error", "查询 API Key 失败")
				return
			}
			writeOK(c, views)
		})
		auth.POST("/api-keys", akMiddleware, func(c *gin.Context) {
			tenantID, appID := scopeOf(c, opts.DefaultTenant, opts.DefaultApp)
			var req struct {
				AppID        string   `json:"app_id"`
				Name         string   `json:"name"`
				Scopes       []string `json:"scopes"`
				ExpiresInDay int      `json:"expires_in_days"`
			}
			if err := c.ShouldBindJSON(&req); err != nil {
				writeError(c, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid_request", "请求体不是合法 JSON")
				return
			}
			if !isAPIKeyReq(c) && strings.TrimSpace(req.AppID) != "" {
				appID = strings.TrimSpace(req.AppID)
			}
			created, err := opts.APIKeyService.Create(c.Request.Context(), tenantID, appID, req.Name, req.Scopes, req.ExpiresInDay)
			if err != nil {
				writeError(c, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid_request", err.Error())
				return
			}
			writeData(c, http.StatusCreated, created)
		})
		auth.DELETE("/api-keys/:id", akMiddleware, func(c *gin.Context) {
			tenantID, _ := scopeOf(c, opts.DefaultTenant, opts.DefaultApp)
			if err := opts.APIKeyService.Revoke(c.Request.Context(), tenantID, c.Param("id")); err != nil {
				writeError(c, http.StatusInternalServerError, "INTERNAL_ERROR", "server_error", "吊销 API Key 失败")
				return
			}
			writeOK(c, gin.H{"revoked": true})
		})
	}

	if opts.WebhookManager != nil {
		auth.GET("/webhooks", requireScope("webhooks:read"), func(c *gin.Context) {
			tenantID, appID := scopeOf(c, opts.DefaultTenant, opts.DefaultApp)
			if isAPIKeyReq(c) {
				appID = scopeAppIDForWebhook(c, appID)
			} else if strings.TrimSpace(c.Query("app_id")) != "" {
				appID = strings.TrimSpace(c.Query("app_id"))
			} else {
				appID = ""
			}
			views, err := opts.WebhookManager.List(c.Request.Context(), tenantID, appID)
			if err != nil {
				writeError(c, http.StatusInternalServerError, "INTERNAL_ERROR", "server_error", "查询 Webhook 失败")
				return
			}
			writeOK(c, views)
		})
		auth.POST("/webhooks", requireScope("webhooks:write"), func(c *gin.Context) {
			tenantID, appID := scopeOf(c, opts.DefaultTenant, opts.DefaultApp)
			var req struct {
				AppID       string   `json:"app_id"`
				URL         string   `json:"url"`
				Events      []string `json:"events"`
				MaxAttempts int      `json:"max_attempts"`
			}
			if err := c.ShouldBindJSON(&req); err != nil {
				writeError(c, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid_request", "请求体不是合法 JSON")
				return
			}
			if !isAPIKeyReq(c) && strings.TrimSpace(req.AppID) != "" {
				appID = strings.TrimSpace(req.AppID)
			}
			created, err := opts.WebhookManager.CreateWithOptions(c.Request.Context(), tenantID, appID, req.URL, req.Events, req.MaxAttempts)
			if err != nil {
				writeError(c, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid_request", err.Error())
				return
			}
			writeData(c, http.StatusCreated, created)
		})
		auth.DELETE("/webhooks/:id", requireScope("webhooks:write"), func(c *gin.Context) {
			tenantID, _ := scopeOf(c, opts.DefaultTenant, opts.DefaultApp)
			if err := opts.WebhookManager.Delete(c.Request.Context(), tenantID, c.Param("id")); err != nil {
				writeError(c, http.StatusInternalServerError, "INTERNAL_ERROR", "server_error", "删除 Webhook 失败")
				return
			}
			writeOK(c, gin.H{"deleted": true})
		})
	}

	if opts.Store != nil {
		auth.GET("/usage", requireScope("usage:read"), func(c *gin.Context) {
			tenantID, appID := scopeOf(c, opts.DefaultTenant, opts.DefaultApp)
			if !isAPIKeyReq(c) && strings.TrimSpace(c.Query("app_id")) != "" {
				appID = strings.TrimSpace(c.Query("app_id"))
			}
			rows, err := opts.Store.SummarizePlatformUsage(c.Request.Context(), tenantID, appID, c.Query("session_id"))
			if err != nil {
				writeError(c, http.StatusInternalServerError, "INTERNAL_ERROR", "server_error", "查询用量失败")
				return
			}
			writeOK(c, rows)
		})
	}
}

// paginateItems 基于偏移的通用游标分页（cursor 为不透明 base64 offset）。
func paginateItems[T any](items []T, cursor, limitStr string) ([]T, string, error) {
	offset := 0
	if cs := strings.TrimSpace(cursor); cs != "" {
		raw, err := base64.RawURLEncoding.DecodeString(cs)
		if err != nil {
			return nil, "", err
		}
		offset, err = strconv.Atoi(string(raw))
		if err != nil || offset < 0 {
			return nil, "", errInvalidCursorValue()
		}
	}
	limit, _ := strconv.Atoi(strings.TrimSpace(limitStr))
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	if offset >= len(items) {
		return []T{}, "", nil
	}
	end := offset + limit
	if end > len(items) {
		end = len(items)
	}
	page := items[offset:end]
	next := ""
	if end < len(items) {
		next = base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(end)))
	}
	return page, next, nil
}

func scopeAppIDForWebhook(c *gin.Context, defaultApp string) string {
	if !isAPIKeyReq(c) {
		return ""
	}
	return defaultApp
}

func errInvalidCursorValue() error { return strconv.ErrSyntax }
