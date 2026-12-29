package server

import (
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestPlatformConsoleAuthTicketLifecycle(t *testing.T) {
	base := time.Unix(1700000000, 0)
	a := newPlatformConsoleAuth("ticket-unit-secret")
	a.now = func() time.Time { return base }

	ticket, exp, err := a.issueTicket(" default ", " good-review ", platformConsoleTicketTTL)
	if err != nil {
		t.Fatalf("签发票据失败: %v", err)
	}
	if ticket == "" || len(ticket) < 40 {
		t.Fatalf("票据随机值长度异常: %q", ticket)
	}
	if !exp.Equal(base.Add(platformConsoleTicketTTL)) {
		t.Fatalf("票据过期时间异常: %v", exp)
	}

	got, err := a.consumeTicket(ticket)
	if err != nil {
		t.Fatalf("首次消费票据失败: %v", err)
	}
	if got.TenantID != "default" || got.AppID != "good-review" {
		t.Fatalf("票据作用域异常: %+v", got)
	}
	if _, err := a.consumeTicket(ticket); !errors.Is(err, errPlatformConsoleTicketInvalid) {
		t.Fatalf("重复消费应失败，实际 err=%v", err)
	}
	if _, err := a.consumeTicket("unknown-ticket"); !errors.Is(err, errPlatformConsoleTicketInvalid) {
		t.Fatalf("未知票据应失败，实际 err=%v", err)
	}
	if _, err := a.consumeTicket("  "); !errors.Is(err, errPlatformConsoleTicketInvalid) {
		t.Fatalf("空票据应失败，实际 err=%v", err)
	}

	expired, _, err := a.issueTicket("default", "good-review", platformConsoleTicketTTL)
	if err != nil {
		t.Fatal(err)
	}
	a.now = func() time.Time { return base.Add(platformConsoleTicketTTL) }
	if _, err := a.consumeTicket(expired); !errors.Is(err, errPlatformConsoleTicketInvalid) {
		t.Fatalf("到期边界票据应失败，实际 err=%v", err)
	}
	// 过期票据在再次签发时被惰性清理。
	a.now = func() time.Time { return base }
	old, _, err := a.issueTicket("default", "good-review", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	a.now = func() time.Time { return base.Add(2 * time.Second) }
	if _, _, err := a.issueTicket("default", "good-review", platformConsoleTicketTTL); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	_, staleExists := a.tickets[old]
	a.mu.Unlock()
	if staleExists {
		t.Fatal("过期票据未被清理")
	}

	if _, _, err := a.issueTicket("", "good-review", time.Second); err == nil {
		t.Fatal("空 tenant_id 应拒绝签发票据")
	}
	if _, _, err := a.issueTicket("default", " ", time.Second); err == nil {
		t.Fatal("空 app_id 应拒绝签发票据")
	}
}

func TestPlatformConsoleAuthScopedTokenValidation(t *testing.T) {
	base := time.Unix(1700000000, 0)
	a := newPlatformConsoleAuth("scoped-unit-secret")
	a.now = func() time.Time { return base }

	token, exp, err := a.issueScopedToken("default", "good-review", platformScopedSessionTTL)
	if err != nil {
		t.Fatalf("签发 scoped token 失败: %v", err)
	}
	if exp != base.Add(platformScopedSessionTTL).Unix() {
		t.Fatalf("scoped token 过期时间异常: %d", exp)
	}
	if strings.Count(token, ".") != 1 {
		t.Fatalf("scoped token 格式异常: %q", token)
	}
	claims, err := a.parseScopedToken(token)
	if err != nil {
		t.Fatalf("解析 scoped token 失败: %v", err)
	}
	if claims.Type != platformConsoleTokenType || claims.Audience != platformConsoleTokenAud ||
		claims.TenantID != "default" || claims.AppID != "good-review" ||
		claims.IssuedAt != base.Unix() || claims.ExpiresAt != base.Add(platformScopedSessionTTL).Unix() {
		t.Fatalf("scoped token claims 异常: %+v", claims)
	}

	// 篡改 payload / 签名、换密钥、格式错误全部拒绝。
	parts := strings.Split(token, ".")
	for _, bad := range []string{
		"",
		"abc",
		"a.b.c",
		".sig",
		"payload.",
		parts[0] + "x." + parts[1],
		parts[0] + "." + parts[1] + "x",
	} {
		if _, err := a.parseScopedToken(bad); !errors.Is(err, errPlatformScopedTokenInvalid) {
			t.Fatalf("畸形/篡改 token %q 应拒绝，实际 err=%v", bad, err)
		}
	}
	other := newPlatformConsoleAuth("scoped-unit-secret-2")
	other.now = a.now
	if _, err := other.parseScopedToken(token); !errors.Is(err, errPlatformScopedTokenInvalid) {
		t.Fatalf("不同密钥签发应拒绝，实际 err=%v", err)
	}

	// typ/aud/scope 校验。
	makeToken := func(c platformScopedClaims) string {
		raw, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		payload := base64.RawURLEncoding.EncodeToString(raw)
		return payload + "." + a.signScopedPayload(payload)
	}
	valid := platformScopedClaims{
		Type: platformConsoleTokenType, Audience: platformConsoleTokenAud,
		TenantID: "default", AppID: "good-review", IssuedAt: base.Unix(), ExpiresAt: exp,
	}
	for name, mutate := range map[string]func(*platformScopedClaims){
		"wrong typ":      func(c *platformScopedClaims) { c.Type = "jwt" },
		"wrong aud":      func(c *platformScopedClaims) { c.Audience = "other" },
		"empty tenant":   func(c *platformScopedClaims) { c.TenantID = "" },
		"empty app":      func(c *platformScopedClaims) { c.AppID = "" },
		"missing exp":    func(c *platformScopedClaims) { c.ExpiresAt = 0 },
		"already expiry": func(c *platformScopedClaims) { c.ExpiresAt = base.Unix() },
	} {
		c := valid
		mutate(&c)
		if _, err := a.parseScopedToken(makeToken(c)); !errors.Is(err, errPlatformScopedTokenInvalid) {
			t.Fatalf("%s 应拒绝，实际 err=%v", name, err)
		}
	}
	if _, err := a.parseScopedToken(makeToken(valid)); err != nil {
		t.Fatalf("手工构造的合法 claims 应通过: %v", err)
	}

	// 到期后拒绝。
	a.now = func() time.Time { return base.Add(platformScopedSessionTTL) }
	if _, err := a.parseScopedToken(token); !errors.Is(err, errPlatformScopedTokenInvalid) {
		t.Fatalf("过期 scoped token 应拒绝，实际 err=%v", err)
	}
}

func TestPlatformConsoleSetScopedCookieAttributes(t *testing.T) {
	gin.SetMode(gin.TestMode)

	check := func(t *testing.T, req *http.Request, wantSecure bool) {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = req
		setPlatformScopedCookie(c, "token-value", 1800)
		cookies := w.Result().Cookies()
		if len(cookies) != 1 {
			t.Fatalf("应下发 1 个 Cookie，实际 %d", len(cookies))
		}
		ck := cookies[0]
		if ck.Name != platformScopedCookieName || ck.Value != "token-value" ||
			ck.Path != platformScopedCookiePath || ck.MaxAge != 1800 ||
			!ck.HttpOnly || ck.SameSite != http.SameSiteLaxMode || ck.Secure != wantSecure {
			t.Fatalf("Cookie 属性异常: %+v", ck)
		}
	}

	check(t, httptest.NewRequest(http.MethodPost, "/api/platform/console-exchange", nil), false)
	reqTLS := httptest.NewRequest(http.MethodPost, "/api/platform/console-exchange", nil)
	reqTLS.TLS = &tls.ConnectionState{}
	check(t, reqTLS, true)
}
