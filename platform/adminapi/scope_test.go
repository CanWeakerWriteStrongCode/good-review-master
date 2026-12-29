package adminapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestAccessScopeAllowsSessionAndFilterScope(t *testing.T) {
	admin := AccessScope{}
	if !admin.AllowsSession("team-x", "app-x") {
		t.Fatal("管理员应允许访问任意会话")
	}
	if tenant, app := admin.FilterScope("team-x", "app-x"); tenant != "team-x" || app != "app-x" {
		t.Fatalf("管理员应保留请求过滤条件，实际 %q/%q", tenant, app)
	}

	scoped := AccessScope{Scoped: true, TenantID: "default", AppID: "good-review"}
	if !scoped.AllowsSession("default", "good-review") {
		t.Fatal("scoped 应允许访问绑定作用域内会话")
	}
	if scoped.AllowsSession("team-x", "good-review") ||
		scoped.AllowsSession("default", "other-app") ||
		scoped.AllowsSession("team-x", "app-x") {
		t.Fatal("scoped 不应允许访问跨租户/跨 App 会话")
	}
	if tenant, app := scoped.FilterScope("team-x", "app-x"); tenant != "default" || app != "good-review" {
		t.Fatalf("scoped 列表过滤必须覆盖请求参数，实际 %q/%q", tenant, app)
	}

	broken := AccessScope{Scoped: true}
	if broken.AllowsSession("", "") {
		t.Fatal("缺少绑定作用域的 scoped 身份应拒绝访问")
	}
	if tenant, app := broken.FilterScope("team-x", "app-x"); tenant != "" || app != "" {
		t.Fatalf("缺少绑定作用域的 scoped 过滤应返回空条件，实际 %q/%q", tenant, app)
	}
}

func TestAccessScopeContextRoundTrip(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	SetAccessScope(c, true, "default", "good-review", 12345, "console:default/good-review")
	got := AccessScopeOf(c)
	if !got.Scoped || got.TenantID != "default" || got.AppID != "good-review" || got.ExpiresAt != 12345 {
		t.Fatalf("上下文作用域回读异常: %+v", got)
	}
	if username := c.GetString("username"); username != "console:default/good-review" {
		t.Fatalf("审计用户名异常: %q", username)
	}

	// 未设置上下文时默认管理员兼容内部直接调用。
	w2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(w2)
	if got := AccessScopeOf(c2); got.Scoped {
		t.Fatalf("空上下文应按管理员处理: %+v", got)
	}
}

func TestRequireAdminMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)
	newEngine := func(scoped bool) *gin.Engine {
		r := gin.New()
		r.GET("/admin", func(c *gin.Context) {
			SetAccessScope(c, scoped, "default", "good-review", 0, "tester")
			c.Next()
		}, RequireAdmin(), func(c *gin.Context) {
			c.Status(http.StatusNoContent)
		})
		return r
	}

	w := httptest.NewRecorder()
	newEngine(false).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin", nil))
	if w.Code != http.StatusNoContent {
		t.Fatalf("管理员应放行，实际 %d", w.Code)
	}

	w = httptest.NewRecorder()
	newEngine(true).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin", nil))
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "SCOPE_FORBIDDEN") {
		t.Fatalf("scoped 应 403 SCOPE_FORBIDDEN，实际 %d body=%s", w.Code, w.Body.String())
	}
}
