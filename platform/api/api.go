// Package api 实现云 Harness 平台对外 /v1 HTTP 接口与 OpenAPI 契约。
package api

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"time"

	"good-review-master/state"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
)

const requestIDKey = "platform_request_id"

// Options /v1 路由挂载配置。
type Options struct {
	Enabled       bool
	BasePath      string // 默认 /v1
	DefaultTenant string
	DefaultApp    string
	JWTSecret     string
	Store         *state.Store // 可空（仅无 DB 的单测）；非空时 seed 默认租户/App
}

type apiEnvelope struct {
	Data      any    `json:"data"`
	RequestID string `json:"request_id"`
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

	g := engine.Group(base, requestIDMiddleware(), errorEnvelopeMiddleware())
	{
		g.GET("/health", func(c *gin.Context) {
			writeOK(c, gin.H{"status": "ok", "time": time.Now().Unix()})
		})
		g.GET("/openapi.yaml", func(c *gin.Context) {
			c.Data(200, "application/yaml; charset=utf-8", openAPISpecYAML)
		})
	}

	auth := g.Group("", jwtAuthMiddleware(opts.JWTSecret))
	{
		auth.GET("/info", func(c *gin.Context) {
			subject, _ := c.Get("platform_subject")
			sub, _ := subject.(string)
			writeOK(c, gin.H{
				"tenant_id": opts.DefaultTenant,
				"app_id":    opts.DefaultApp,
				"subject":   sub,
			})
		})
	}
	return nil
}

func writeOK(c *gin.Context, data any) {
	c.JSON(200, apiEnvelope{Data: data, RequestID: requestIDOf(c)})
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

// jwtAuthMiddleware 平台 v1 鉴权：P0 阶段复用面板 JWT（HS256），P3 扩展 API Key + scopes。
func jwtAuthMiddleware(secret string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if strings.TrimSpace(secret) == "" {
			writeError(c, 401, "UNAUTHORIZED", "auth_error", "未授权：平台未配置鉴权密钥")
			return
		}
		header := strings.TrimSpace(c.GetHeader("Authorization"))
		if len(header) < 7 || !strings.EqualFold(header[:7], "Bearer ") {
			writeError(c, 401, "UNAUTHORIZED", "auth_error", "缺少或无效的 Bearer 凭证")
			return
		}
		raw := strings.TrimSpace(header[7:])
		token, err := jwt.Parse(raw, func(t *jwt.Token) (any, error) {
			return []byte(secret), nil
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
		c.Next()
	}
}
