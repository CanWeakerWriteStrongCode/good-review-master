package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	platformadmin "good-review-master/platform/adminapi"

	"github.com/gin-gonic/gin"
)

const (
	// 与 app/channel_platform_bridge.go 的 goodReviewTenantID / goodReviewAppID 保持一致：
	// 从 good-review 应用页进入平台管理台时，服务端只签发这个固定作用域，不接受客户端指定租户/App。
	platformConsoleTenantID = "default"
	platformConsoleAppID    = "good-review"

	platformConsoleTicketTTL   = 60 * time.Second
	platformScopedSessionTTL   = 30 * time.Minute
	platformScopedCookieName   = "platform_console_session"
	platformScopedCookiePath   = "/api/platform"
	platformConsoleTokenType   = "platform-console"
	platformConsoleTokenAud    = "platform-console"
	platformConsoleAuthKeySalt = "good-review/platform-console-auth/v1"
)

var (
	errPlatformConsoleTicketInvalid = errors.New("console ticket invalid, expired or already used")
	errPlatformScopedTokenInvalid   = errors.New("scoped console token invalid or expired")
)

type platformConsoleTicket struct {
	TenantID  string
	AppID     string
	ExpiresAt time.Time
}

type platformScopedClaims struct {
	Type      string `json:"typ"`
	Audience  string `json:"aud"`
	TenantID  string `json:"tenant_id"`
	AppID     string `json:"app_id"`
	IssuedAt  int64  `json:"iat"`
	ExpiresAt int64  `json:"exp"`
}

// platformConsoleAuth 持有一次性票据与 scoped token 的签名密钥（进程内状态）。
type platformConsoleAuth struct {
	key     []byte
	now     func() time.Time
	mu      sync.Mutex
	tickets map[string]platformConsoleTicket
}

func (s *Server) getPlatformConsoleAuth() *platformConsoleAuth {
	s.platformConsoleAuthOnce.Do(func() {
		s.platformConsoleAuthInst = newPlatformConsoleAuth(s.cfg().JWTSecret)
	})
	return s.platformConsoleAuthInst
}

func newPlatformConsoleAuth(secret string) *platformConsoleAuth {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(platformConsoleAuthKeySalt))
	return &platformConsoleAuth{
		key:     mac.Sum(nil),
		now:     time.Now,
		tickets: make(map[string]platformConsoleTicket),
	}
}

func (a *platformConsoleAuth) issueTicket(tenantID, appID string, ttl time.Duration) (string, time.Time, error) {
	tenantID = strings.TrimSpace(tenantID)
	appID = strings.TrimSpace(appID)
	if tenantID == "" || appID == "" {
		return "", time.Time{}, errors.New("作用域缺少 tenant_id 或 app_id")
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, err
	}
	ticket := base64.RawURLEncoding.EncodeToString(raw)
	now := a.now()
	exp := now.Add(ttl)

	a.mu.Lock()
	for k, v := range a.tickets {
		if !now.Before(v.ExpiresAt) {
			delete(a.tickets, k)
		}
	}
	a.tickets[ticket] = platformConsoleTicket{TenantID: tenantID, AppID: appID, ExpiresAt: exp}
	a.mu.Unlock()
	return ticket, exp, nil
}

func (a *platformConsoleAuth) consumeTicket(ticket string) (platformConsoleTicket, error) {
	ticket = strings.TrimSpace(ticket)
	if ticket == "" {
		return platformConsoleTicket{}, errPlatformConsoleTicketInvalid
	}
	a.mu.Lock()
	tk, ok := a.tickets[ticket]
	if ok {
		// 一次性：无论是否过期，取出即删除，防重放。
		delete(a.tickets, ticket)
	}
	a.mu.Unlock()
	if !ok || !a.now().Before(tk.ExpiresAt) {
		return platformConsoleTicket{}, errPlatformConsoleTicketInvalid
	}
	return tk, nil
}

func (a *platformConsoleAuth) issueScopedToken(tenantID, appID string, ttl time.Duration) (string, int64, error) {
	now := a.now()
	claims := platformScopedClaims{
		Type:      platformConsoleTokenType,
		Audience:  platformConsoleTokenAud,
		TenantID:  tenantID,
		AppID:     appID,
		IssuedAt:  now.Unix(),
		ExpiresAt: now.Add(ttl).Unix(),
	}
	raw, err := json.Marshal(claims)
	if err != nil {
		return "", 0, err
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	return payload + "." + a.signScopedPayload(payload), claims.ExpiresAt, nil
}

func (a *platformConsoleAuth) signScopedPayload(payload string) string {
	mac := hmac.New(sha256.New, a.key)
	_, _ = mac.Write([]byte("scoped|" + payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a *platformConsoleAuth) parseScopedToken(token string) (platformScopedClaims, error) {
	payload, sig, ok := strings.Cut(strings.TrimSpace(token), ".")
	if !ok || payload == "" || sig == "" || strings.Contains(sig, ".") {
		return platformScopedClaims{}, errPlatformScopedTokenInvalid
	}
	want := a.signScopedPayload(payload)
	if !hmac.Equal([]byte(want), []byte(sig)) {
		return platformScopedClaims{}, errPlatformScopedTokenInvalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return platformScopedClaims{}, errPlatformScopedTokenInvalid
	}
	var claims platformScopedClaims
	if err := json.Unmarshal(raw, &claims); err != nil {
		return platformScopedClaims{}, errPlatformScopedTokenInvalid
	}
	if claims.Type != platformConsoleTokenType || claims.Audience != platformConsoleTokenAud {
		return platformScopedClaims{}, errPlatformScopedTokenInvalid
	}
	if strings.TrimSpace(claims.TenantID) == "" || strings.TrimSpace(claims.AppID) == "" {
		return platformScopedClaims{}, errPlatformScopedTokenInvalid
	}
	if claims.ExpiresAt <= 0 || a.now().Unix() >= claims.ExpiresAt {
		return platformScopedClaims{}, errPlatformScopedTokenInvalid
	}
	return claims, nil
}

func setPlatformScopedCookie(c *gin.Context, token string, maxAge int) {
	secure := c.Request.TLS != nil
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(platformScopedCookieName, token, maxAge, platformScopedCookiePath, "", secure, true)
}

// PlatformAuthMiddleware 平台侧独立鉴权中间件：支持平台管理员 JWT（scope=all）与 scoped Cookie。
// 显式携带 Bearer 时只按管理员 JWT 校验，失败不回退 Cookie；scoped token 不在此处作为 Bearer 接受。
func PlatformAuthMiddleware(secret string, auth *platformConsoleAuth) gin.HandlerFunc {
	return func(c *gin.Context) {
		if raw := strings.TrimSpace(c.GetHeader("Authorization")); raw != "" {
			token := strings.TrimPrefix(raw, "Bearer ")
			claims, err := ParseJWT(token, secret)
			if err != nil {
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
					"error": "管理员令牌无效或已过期",
					"code":  "UNAUTHORIZED",
				})
				return
			}
			username := "admin"
			if sub, ok := claims["sub"].(string); ok && strings.TrimSpace(sub) != "" {
				username = sub
			}
			platformadmin.SetAccessScope(c, false, "", "", 0, username)
			c.Next()
			return
		}

		cookieVal, err := c.Cookie(platformScopedCookieName)
		if err != nil || strings.TrimSpace(cookieVal) == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": "未登录平台：缺少管理员令牌或应用作用域凭证",
				"code":  "UNAUTHORIZED",
			})
			return
		}
		claims, err := auth.parseScopedToken(cookieVal)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": "应用作用域访问凭证已过期或无效，请从主面板重新进入云 Harness",
				"code":  "CONSOLE_SESSION_EXPIRED",
			})
			return
		}
		platformadmin.SetAccessScope(c, true, claims.TenantID, claims.AppID, claims.ExpiresAt,
			"console:"+claims.TenantID+"/"+claims.AppID)
		c.Next()
	}
}

func (s *Server) handlePlatformConsoleTicket(c *gin.Context) {
	ticket, exp, err := s.getPlatformConsoleAuth().issueTicket(
		platformConsoleTenantID, platformConsoleAppID, platformConsoleTicketTTL)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "签发入口票据失败"})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{
		"ticket":     ticket,
		"url":        "/platform-console/?ticket=" + url.QueryEscape(ticket),
		"expires_at": exp.Unix(),
		"tenant_id":  platformConsoleTenantID,
		"app_id":     platformConsoleAppID,
	})
}

func (s *Server) handlePlatformConsoleExchange(c *gin.Context) {
	var req struct {
		Ticket string `json:"ticket"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Ticket) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少入口票据", "code": "INVALID_CONSOLE_TICKET"})
		return
	}
	tk, err := s.getPlatformConsoleAuth().consumeTicket(req.Ticket)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{
			"error": "入口票据无效、已过期或已被使用，请从主面板重新进入云 Harness",
			"code":  "INVALID_CONSOLE_TICKET",
		})
		return
	}
	token, exp, err := s.getPlatformConsoleAuth().issueScopedToken(tk.TenantID, tk.AppID, platformScopedSessionTTL)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "签发应用作用域凭证失败"})
		return
	}
	setPlatformScopedCookie(c, token, int(platformScopedSessionTTL/time.Second))
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{
		"ok":         true,
		"mode":       "scoped",
		"tenant_id":  tk.TenantID,
		"app_id":     tk.AppID,
		"expires_at": exp,
	})
}

func (s *Server) handlePlatformConsoleSession(c *gin.Context) {
	sc := platformadmin.AccessScopeOf(c)
	if sc.Scoped {
		c.JSON(http.StatusOK, gin.H{
			"mode":       "scoped",
			"tenant_id":  sc.TenantID,
			"app_id":     sc.AppID,
			"expires_at": sc.ExpiresAt,
		})
		return
	}
	c.JSON(http.StatusOK, gin.H{"mode": "admin"})
}
