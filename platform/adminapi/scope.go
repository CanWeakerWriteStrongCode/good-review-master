package adminapi

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// 平台接口身份上下文键：由服务端平台鉴权中间件写入，禁止从 query/body 读取作用域。
const (
	ctxKeyPlatformScoped      = "platform_scoped"
	ctxKeyPlatformScopeTenant = "platform_scope_tenant"
	ctxKeyPlatformScopeApp    = "platform_scope_app"
	ctxKeyPlatformScopeExpiry = "platform_scope_expires_at"
)

// AccessScope 平台侧访问身份作用域。
// Scoped=false 表示平台管理员 JWT（scope=all）；Scoped=true 表示应用作用域凭证，仅允许访问绑定租户/App 的云 Harness 会话能力。
type AccessScope struct {
	Scoped    bool
	TenantID  string
	AppID     string
	ExpiresAt int64
}

// SetAccessScope 由平台独立鉴权中间件调用，把已验证身份写入请求上下文。
func SetAccessScope(c *gin.Context, scoped bool, tenantID, appID string, expiresAt int64, username string) {
	c.Set(ctxKeyPlatformScoped, scoped)
	c.Set(ctxKeyPlatformScopeTenant, tenantID)
	c.Set(ctxKeyPlatformScopeApp, appID)
	c.Set(ctxKeyPlatformScopeExpiry, expiresAt)
	if username != "" {
		c.Set("username", username)
	}
}

// AccessScopeOf 读取当前请求的平台身份作用域。无上下文时按管理员处理以兼容未挂中间件的内部调用。
func AccessScopeOf(c *gin.Context) AccessScope {
	scopedVal, _ := c.Get(ctxKeyPlatformScoped)
	scoped, _ := scopedVal.(bool)
	tenantVal, _ := c.Get(ctxKeyPlatformScopeTenant)
	tenantID, _ := tenantVal.(string)
	appVal, _ := c.Get(ctxKeyPlatformScopeApp)
	appID, _ := appVal.(string)
	expVal, _ := c.Get(ctxKeyPlatformScopeExpiry)
	expiresAt, _ := expVal.(int64)
	return AccessScope{Scoped: scoped, TenantID: tenantID, AppID: appID, ExpiresAt: expiresAt}
}

// AllowsSession 判断当前身份能否操作指定归属的会话/Run。
func (s AccessScope) AllowsSession(tenantID, appID string) bool {
	if !s.Scoped {
		return true
	}
	if s.TenantID == "" || s.AppID == "" {
		return false
	}
	return s.TenantID == tenantID && s.AppID == appID
}

// FilterScope 返回列表查询最终使用的过滤条件：scoped 身份强制覆盖请求值，管理员保留请求值。
func (s AccessScope) FilterScope(requestedTenant, requestedApp string) (string, string) {
	if s.Scoped {
		return s.TenantID, s.AppID
	}
	return requestedTenant, requestedApp
}

// RequireAdmin 拒绝应用作用域凭证访问平台管理接口（403），管理员 JWT 放行。
func RequireAdmin() gin.HandlerFunc {
	return func(c *gin.Context) {
		if AccessScopeOf(c).Scoped {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"error": "当前应用作用域无权访问平台管理接口",
				"code":  "SCOPE_FORBIDDEN",
			})
			return
		}
		c.Next()
	}
}
