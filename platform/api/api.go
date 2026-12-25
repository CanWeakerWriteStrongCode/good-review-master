// Package api 实现云 Harness 平台对外 /v1 HTTP 接口与 OpenAPI 契约。
package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	platformapikey "good-review-master/platform/apikey"
	platformquota "good-review-master/platform/quota"
	"good-review-master/platform/secret"
	sessionpkg "good-review-master/platform/session"
	webhookservice "good-review-master/platform/webhook"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/time/rate"
)

const requestIDKey = "platform_request_id"

// Options /v1 路由挂载配置。
type Options struct {
	Enabled        bool
	BasePath       string // 默认 /v1
	DefaultTenant  string
	DefaultApp     string
	JWTSecret      string
	Store          *state.Store      // 可空（仅无 DB 的单测）；非空时 seed 默认租户/App、查询平台审计
	SessionService SessionServiceAPI // 可空：非空时挂载 sessions/runs/events 接口

	TemplateService       TemplateServiceAPI        // 可空：非空时挂载 /templates 接口
	KnowledgeMgr          KnowledgeSourceManagerAPI // 可空：非空时挂载 /knowledge-sources 接口
	GitProxyIssuer        GitProxyIssuerAPI         // 可空：非空时挂载 /sessions/{id}/git-proxy-url 接口
	PublicBaseURLForProxy string                    // 可选：git 代理对外基地址（默认按请求 Host 拼接）

	// P3：API Key / Webhook / 限流。
	APIKeyService    *platformapikey.Service // 空且 Store 非空时自动创建
	WebhookManager   *webhookservice.Manager // 可空：非空时挂载 /webhooks 接口
	SecretBroker     *secret.Broker          // 与 WebhookManager 配套的加密器
	APIKeyRatePerSec float64                 // API Key 限流 QPS（默认 100，burst=2×QPS）
	// P5：多租户配额（非空时启用租户停用校验与租户级 QPS 限流）。
	QuotaService *platformquota.Service
}

// SessionServiceAPI 平台会话服务在路由层用到的接口（便于解耦与测试替身）。
type SessionServiceAPI interface {
	CreateSession(ctx context.Context, tenantID, appID, sessionKey string, opts sessionpkg.CreateSessionOptions) (state.PlatformSession, bool, error)
	GetSession(ctx context.Context, tenantID, id string) (state.PlatformSession, error)
	StopSession(ctx context.Context, tenantID, id string) (state.PlatformSession, error)
	CreateRun(ctx context.Context, tenantID, sessionID string, input map[string]any, idempotencyKey string) (state.PlatformRun, bool, error)
	GetRun(ctx context.Context, tenantID, runID string) (state.PlatformRun, error)
	CancelRun(ctx context.Context, tenantID, runID string) (state.PlatformRun, error)
	WaitRun(ctx context.Context, tenantID, runID string) (state.PlatformRun, error)
	ListEvents(ctx context.Context, tenantID, sessionID string, afterSeq int64, runID string, limit int) ([]state.PlatformSessionEvent, error)
	SubscribeEvents(sessionID string) (<-chan state.PlatformSessionEvent, func())
}

type apiEnvelope struct {
	Data       any    `json:"data"`
	RequestID  string `json:"request_id"`
	NextCursor string `json:"next_cursor,omitempty"`
}

type errorEnvelope struct {
	Code      string `json:"code"`
	Type      string `json:"type"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
}

// RegisterRoutes 挂载平台 /v1 路由。Enabled=false 时什么都不注册。
func RegisterRoutes(engine *gin.Engine, opts Options) error {
	if !opts.Enabled {
		return nil
	}
	base := strings.TrimRight(strings.TrimSpace(opts.BasePath), "/")
	if base == "" {
		base = "/v1"
	}
	if opts.DefaultTenant == "" {
		opts.DefaultTenant = "default"
	}
	if opts.DefaultApp == "" {
		opts.DefaultApp = "good-review"
	}
	if opts.Store != nil {
		if err := opts.Store.EnsurePlatformDefaults(opts.DefaultTenant, opts.DefaultApp); err != nil {
			return err
		}
	}

	if opts.APIKeyService == nil && opts.Store != nil {
		opts.APIKeyService = platformapikey.NewService(opts.Store)
	}

	g := engine.Group(base, requestIDMiddleware(), errorEnvelopeMiddleware())
	{
		g.GET("/health", func(c *gin.Context) {
			writeOK(c, gin.H{"status": "ok", "time": time.Now().Unix()})
		})
		g.GET("/openapi.yaml", func(c *gin.Context) {
			c.Data(200, "application/yaml; charset=utf-8", openAPISpecYAML)
		})
	}

	auth := g.Group("", platformAuthMiddleware(opts), tenantQuotaMiddleware(opts))
	{
		auth.GET("/info", func(c *gin.Context) {
			subject, _ := c.Get("platform_subject")
			sub, _ := subject.(string)
			tenantID, appID := scopeOf(c, opts.DefaultTenant, opts.DefaultApp)
			writeOK(c, gin.H{
				"tenant_id": tenantID,
				"app_id":    appID,
				"subject":   sub,
			})
		})
		if opts.SessionService != nil {
			registerSessionRoutes(auth, opts.DefaultTenant, opts.DefaultApp, opts.SessionService)
		}
		registerP2Routes(auth, opts)
		registerP3Routes(auth, opts)
	}
	return nil
}

func writeOK(c *gin.Context, data any) {
	writeData(c, 200, data)
}

func writePage(c *gin.Context, status int, data any, nextCursor string) {
	c.JSON(status, apiEnvelope{Data: data, RequestID: requestIDOf(c), NextCursor: nextCursor})
}

func writeData(c *gin.Context, status int, data any) {
	c.JSON(status, apiEnvelope{Data: data, RequestID: requestIDOf(c)})
}

func scopeOf(c *gin.Context, defaultTenant, defaultApp string) (string, string) {
	tenant, _ := c.Get("platform_tenant_id")
	t, _ := tenant.(string)
	if strings.TrimSpace(t) == "" {
		t = defaultTenant
	}
	app, _ := c.Get("platform_app_id")
	a, _ := app.(string)
	if strings.TrimSpace(a) == "" {
		a = defaultApp
	}
	return t, a
}

func writeError(c *gin.Context, status int, code, typ, message string) {
	c.AbortWithStatusJSON(status, errorEnvelope{
		Code:      code,
		Type:      typ,
		Message:   message,
		RequestID: requestIDOf(c),
	})
}

func requestIDOf(c *gin.Context) string {
	v, _ := c.Get(requestIDKey)
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return newRequestID()
}

func newRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return hex.EncodeToString([]byte{byte(time.Now().UnixNano())})
	}
	return hex.EncodeToString(b[:])
}

// requestIDMiddleware 透传合法的 X-Request-ID 或生成新 ID，并写入响应头。
func requestIDMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		rid := strings.TrimSpace(c.GetHeader("X-Request-ID"))
		if len(rid) == 0 || len(rid) > 128 || strings.ContainsAny(rid, "\r\n") {
			rid = newRequestID()
		}
		c.Set(requestIDKey, rid)
		c.Header("X-Request-ID", rid)
		c.Next()
	}
}

// errorEnvelopeMiddleware 平台错误统一走 HTTP 状态码 + 错误信封，不复用管理面板 200+code 的信封。
func errorEnvelopeMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()
		if len(c.Errors) > 0 && !c.Writer.Written() {
			writeError(c, 500, "INTERNAL_ERROR", "server_error", "内部服务错误")
		}
	}
}

// tokenBucketMap 按主体维度维护令牌桶限流器。
type tokenBucketMap struct {
	mu    sync.Mutex
	rps   float64
	burst int
	items map[string]*rate.Limiter
}

func newTokenBucketMap(rps float64, burst int) *tokenBucketMap {
	if rps <= 0 {
		rps = 100
	}
	if burst <= 0 {
		burst = int(rps * 2)
		if burst < 1 {
			burst = 1
		}
	}
	return &tokenBucketMap{rps: rps, burst: burst, items: make(map[string]*rate.Limiter)}
}

func (m *tokenBucketMap) allow(key string) bool {
	m.mu.Lock()
	l := m.items[key]
	if l == nil {
		l = rate.NewLimiter(rate.Limit(m.rps), m.burst)
		m.items[key] = l
	}
	m.mu.Unlock()
	return l.Allow()
}

// platformAuthMiddleware 平台 v1 鉴权：支持面板 JWT（全权限）与 API Key（hk_ 前缀 + scopes 校验 + 限流）。
func platformAuthMiddleware(opts Options) gin.HandlerFunc {
	akService := opts.APIKeyService
	if akService == nil && opts.Store != nil {
		akService = platformapikey.NewService(opts.Store)
	}
	limiters := newTokenBucketMap(opts.APIKeyRatePerSec, 0)

	return func(c *gin.Context) {
		header := strings.TrimSpace(c.GetHeader("Authorization"))
		if len(header) < 7 || !strings.EqualFold(header[:7], "Bearer ") {
			writeError(c, 401, "UNAUTHORIZED", "auth_error", "缺少或无效的 Bearer 凭证")
			return
		}
		raw := strings.TrimSpace(header[7:])

		if strings.HasPrefix(raw, "hk_") {
			if akService == nil {
				writeError(c, 401, "UNAUTHORIZED", "auth_error", "API Key 服务未启用")
				return
			}
			row, scopes, err := akService.Authenticate(c.Request.Context(), raw)
			if err != nil {
				writeError(c, 401, "UNAUTHORIZED", "auth_error", "API Key 无效、已吊销或已过期")
				return
			}
			if !limiters.allow("ak:" + row.ID) {
				c.Header("X-RateLimit-Limit", strconv.Itoa(limiters.burst))
				writeError(c, 429, "RATE_LIMITED", "rate_limit_error", "请求过于频繁，请稍后重试")
				return
			}
			c.Set("platform_subject", "apikey:"+row.Name)
			c.Set("platform_tenant_id", row.TenantID)
			c.Set("platform_app_id", row.AppID)
			c.Set("platform_is_apikey", true)
			c.Set("platform_scopes", scopes)
			c.Set("platform_key_id", row.ID)
			c.Next()
			return
		}

		// JWT 路径（管理/内部访问：不做 API Key scope 限制）。
		if strings.TrimSpace(opts.JWTSecret) == "" {
			writeError(c, 401, "UNAUTHORIZED", "auth_error", "未授权：平台未配置鉴权密钥")
			return
		}
		token, err := jwt.Parse(raw, func(t *jwt.Token) (any, error) {
			return []byte(opts.JWTSecret), nil
		}, jwt.WithValidMethods([]string{"HS256"}))
		if err != nil || !token.Valid {
			writeError(c, 401, "UNAUTHORIZED", "auth_error", "凭证无效或已过期")
			return
		}
		claims, ok := token.Claims.(jwt.MapClaims)
		if !ok {
			writeError(c, 401, "UNAUTHORIZED", "auth_error", "凭证无效")
			return
		}
		sub, _ := claims["sub"].(string)
		c.Set("platform_subject", sub)
		c.Set("platform_claims", claims)
		c.Set("platform_is_apikey", false)
		if tid, ok := claims["tenant_id"].(string); ok && strings.TrimSpace(tid) != "" {
			c.Set("platform_tenant_id", tid)
		}
		if aid, ok := claims["app_id"].(string); ok && strings.TrimSpace(aid) != "" {
			c.Set("platform_app_id", aid)
		}
		c.Next()
	}
}

// requireScope 校验 API Key 是否具备指定 scope（JWT 管理调用直接放行）。
func requireScope(scope string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if isAPIKeyReq(c) {
			scopesVal, _ := c.Get("platform_scopes")
			scopes, _ := scopesVal.([]string)
			if !platformapikey.HasScope(scopes, scope) {
				writeError(c, http.StatusForbidden, "FORBIDDEN", "permission_error", "API Key 缺少所需权限："+scope)
				return
			}
		}
		c.Next()
	}
}

func isAPIKeyReq(c *gin.Context) bool {
	v, _ := c.Get("platform_is_apikey")
	b, _ := v.(bool)
	return b
}

// tenantQuotaMiddleware 租户级治理检查（P5）：停用租户拒绝一切 /v1 请求；配置了 api_qps 时按租户限流。
// QuotaService 为 nil（如未启用配额的测试或旧调用）时直接放行。
func tenantQuotaMiddleware(opts Options) gin.HandlerFunc {
	return func(c *gin.Context) {
		if opts.QuotaService == nil {
			c.Next()
			return
		}
		tenantID, _ := scopeOf(c, opts.DefaultTenant, opts.DefaultApp)
		if tenantID == "" {
			c.Next()
			return
		}
		ctx := c.Request.Context()
		if opts.Store != nil {
			if tenant, ok, err := opts.Store.GetPlatformTenant(tenantID); err == nil && ok && tenant.Status != "active" {
				writeError(c, http.StatusForbidden, "SCOPE_INACTIVE", "forbidden", "租户已停用，平台接口拒绝访问")
				return
			}
		}
		q, err := opts.QuotaService.Effective(ctx, tenantID, "")
		if err == nil && q.APIQPS > 0 && !opts.QuotaService.AllowQPS(tenantID, q.APIQPS) {
			c.Header("X-RateLimit-Limit", strconv.Itoa(int(q.APIQPS)))
			writeError(c, http.StatusTooManyRequests, "RATE_LIMITED", "rate_limit_error", "超过租户级 API QPS 限额")
			return
		}
		c.Next()
	}
}
