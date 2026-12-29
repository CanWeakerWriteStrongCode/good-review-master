package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"good-review-master/config"
	"good-review-master/internal/testutil"
	platformsession "good-review-master/platform/session"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
)

// TestPlatformConsoleScopedTicketAndCookieIsolation 验证从应用入口进入平台管理台时的服务端强制隔离：
// 一次性票据只签发固定 default/good-review 作用域 -> HttpOnly Cookie -> /api/platform 按第二类凭证鉴权。
func TestPlatformConsoleScopedTicketAndCookieIsolation(t *testing.T) {
	const jwtSecret = "platform-console-scope-test-secret"
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	gin.SetMode(gin.TestMode)
	prov := &fakeDSHProvider{backend: &fakeDSHBackend{token: "fake-dsh-token"}}
	sessSvc := platformsession.NewService(platformsession.Options{
		Store:         st,
		Provider:      prov,
		Bridge:        platformsession.PullQueueBridge{},
		DefaultTenant: "default",
		DefaultApp:    "good-review",
		WorkspaceRoot: t.TempDir(),
	})
	srv := &Server{
		cfg: staticSnapshot(&config.Config{
			JWTSecret:     jwtSecret,
			CredentialKey: "console-scope-cred-key",
			Platform: config.PlatformConf{
				BasePath: "/v1", DefaultTenant: "default", DefaultApp: "good-review",
				Runtime: "local", SandboxImage: "test-image:latest", SandboxTTLSeconds: 600,
				PluginURL: "http://127.0.0.1:1", WorkspaceRoot: t.TempDir(),
			},
		}),
		platformStore:      st,
		platformSessionSvc: sessSvc,
	}
	srv.engine = gin.New()
	srv.registerPlatformRoutes(srv.engine)
	srv.registerPlatformAPIRoutes(srv.engine)
	// 模拟主面板 /api AuthMiddleware 路由，用于验证 scoped 凭证不能复用。
	// 生产服务里 AuthMiddleware 上报的错误由 ErrorHandler 转成响应，这里用最小中间件转为 401。
	apiTest := srv.engine.Group("/api")
	apiTest.Use(func(c *gin.Context) {
		c.Next()
		if len(c.Errors) > 0 && !c.Writer.Written() {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		}
	})
	apiTest.Use(AuthMiddleware(jwtSecret))
	apiTest.GET("/scope-auth-check", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	ts := httptest.NewServer(srv.engine)
	defer ts.Close()

	client := &http.Client{Timeout: 15 * time.Second}
	doReq := func(method, path, bearer string, cookie *http.Cookie, body any) (int, []byte, http.Header) {
		t.Helper()
		var rd io.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			rd = bytes.NewReader(raw)
		}
		req, err := http.NewRequest(method, ts.URL+path, rd)
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, raw, resp.Header
	}
	responseCookie := func(hdr http.Header, name string) *http.Cookie {
		t.Helper()
		resp := &http.Response{Header: hdr}
		for _, ck := range resp.Cookies() {
			if ck.Name == name {
				return ck
			}
		}
		return nil
	}

	adminJWT, err := GenerateJWT("admin-scope", jwtSecret)
	if err != nil {
		t.Fatal(err)
	}

	// 种子会话/run 覆盖同 scope、跨 App、跨租户、跨租户且跨 App。
	ctx := context.Background()
	seedSession := func(id, tenantID, appID, status, sandboxID string) {
		t.Helper()
		_, _, err := st.CreatePlatformSession(ctx, state.PlatformSession{
			ID: id, TenantID: tenantID, AppID: appID, SessionKey: id, Status: status, SandboxID: sandboxID,
		})
		if err != nil {
			t.Fatalf("seed session %s: %v", id, err)
		}
	}
	seedSession("sess_good", "default", "good-review", state.PlatformSessionReady, "sb_good")
	seedSession("sess_good_stopped", "default", "good-review", state.PlatformSessionStopped, "sb_good_stopped")
	seedSession("sess_good_stop", "default", "good-review", state.PlatformSessionReady, "sb_good_stop")
	seedSession("sess_default_other_app", "default", "other-app", state.PlatformSessionReady, "sb_other_app")
	seedSession("sess_team_good", "team-x", "good-review", state.PlatformSessionReady, "sb_team_good")
	seedSession("sess_team_other_app", "team-x", "app-x", state.PlatformSessionReady, "sb_team_other")

	seedRun := func(id, sessionID, status string) {
		t.Helper()
		_, _, err := st.CreatePlatformRun(ctx, state.PlatformRun{ID: id, SessionID: sessionID, Status: status})
		if err != nil {
			t.Fatalf("seed run %s: %v", id, err)
		}
	}
	seedRun("run_good_done", "sess_good", state.PlatformRunCompleted)
	seedRun("run_other_tenant", "sess_team_good", state.PlatformRunQueued)
	seedRun("run_other_app", "sess_default_other_app", state.PlatformRunQueued)

	// 1) 签发入口票据：仅管理员 JWT 可签发；请求中的租户/App 覆盖参数被忽略，始终固定 default/good-review。
	if code, _, _ := doReq(http.MethodPost, "/api/platform/console-ticket", "", nil, map[string]any{}); code != http.StatusUnauthorized {
		t.Fatalf("无凭证签发 console-ticket 应 401，实际 %d", code)
	}
	code, body, _ := doReq(http.MethodPost, "/api/platform/console-ticket?tenant_id=team-x&app_id=app-x", adminJWT, nil, map[string]any{
		"tenant_id": "team-x", "app_id": "app-x",
	})
	if code != http.StatusOK {
		t.Fatalf("管理员签发 console-ticket 失败: %d %s", code, body)
	}
	var tk struct {
		Ticket    string `json:"ticket"`
		URL       string `json:"url"`
		ExpiresAt int64  `json:"expires_at"`
		TenantID  string `json:"tenant_id"`
		AppID     string `json:"app_id"`
	}
	if err := json.Unmarshal(body, &tk); err != nil {
		t.Fatal(err)
	}
	if tk.Ticket == "" || tk.TenantID != "default" || tk.AppID != "good-review" {
		t.Fatalf("入口票据作用域异常: %+v", tk)
	}
	if tk.ExpiresAt < time.Now().Unix()+30 || tk.ExpiresAt > time.Now().Unix()+120 {
		t.Fatalf("入口票据有效期异常: %d", tk.ExpiresAt)
	}
	u, err := url.Parse(tk.URL)
	if err != nil {
		t.Fatal(err)
	}
	if u.Path != "/platform-console/" || u.Query().Get("ticket") != tk.Ticket ||
		u.Query().Has("tenant_id") || u.Query().Has("app_id") {
		t.Fatalf("入口跳转 URL 不应携带可修改作用域: %s", tk.URL)
	}

	// 2) 公开兑换接口：一次性票据换 HttpOnly/SameSite=Lax/Path=/api/platform Cookie。
	code, body, hdr := doReq(http.MethodPost, "/api/platform/console-exchange", "", nil, map[string]any{"ticket": tk.Ticket})
	if code != http.StatusOK {
		t.Fatalf("兑换入口票据失败: %d %s", code, body)
	}
	scopedCookie := responseCookie(hdr, platformScopedCookieName)
	if scopedCookie == nil || scopedCookie.Value == "" {
		t.Fatalf("兑换未下发 %s Cookie: %v", platformScopedCookieName, hdr.Values("Set-Cookie"))
	}
	if !scopedCookie.HttpOnly || scopedCookie.Path != platformScopedCookiePath ||
		scopedCookie.SameSite != http.SameSiteLaxMode || scopedCookie.MaxAge <= 0 {
		t.Fatalf("scoped Cookie 属性不安全: %+v", scopedCookie)
	}
	var ex struct {
		Mode     string `json:"mode"`
		TenantID string `json:"tenant_id"`
		AppID    string `json:"app_id"`
	}
	_ = json.Unmarshal(body, &ex)
	if ex.Mode != "scoped" || ex.TenantID != "default" || ex.AppID != "good-review" {
		t.Fatalf("兑换响应作用域异常: %+v", ex)
	}
	if _, err := ParseJWT(scopedCookie.Value, jwtSecret); err == nil {
		t.Fatal("scoped token 不应能被 ParseJWT 复用为管理员 JWT")
	}
	scopedBearer := scopedCookie.Value

	// 票据一次性：重复兑换、篡改、过期均失败。
	if code, body, _ := doReq(http.MethodPost, "/api/platform/console-exchange", "", nil, map[string]any{"ticket": tk.Ticket}); code != http.StatusUnauthorized || !strings.Contains(string(body), "INVALID_CONSOLE_TICKET") {
		t.Fatalf("重复兑换应 401 INVALID_CONSOLE_TICKET，实际 %d %s", code, body)
	}
	if code, body, _ := doReq(http.MethodPost, "/api/platform/console-exchange", "", nil, map[string]any{"ticket": tk.Ticket + "tampered"}); code != http.StatusUnauthorized || !strings.Contains(string(body), "INVALID_CONSOLE_TICKET") {
		t.Fatalf("篡改票据应 401 INVALID_CONSOLE_TICKET，实际 %d %s", code, body)
	}
	code, body, _ = doReq(http.MethodPost, "/api/platform/console-ticket", adminJWT, nil, map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("签发过期测试票据失败: %d %s", code, body)
	}
	var tkExp struct {
		Ticket string `json:"ticket"`
	}
	_ = json.Unmarshal(body, &tkExp)
	authInst := srv.getPlatformConsoleAuth()
	func() {
		oldNow := authInst.now
		defer func() { authInst.now = oldNow }()
		authInst.now = func() time.Time { return oldNow().Add(platformConsoleTicketTTL + time.Second) }
		if code, body, _ := doReq(http.MethodPost, "/api/platform/console-exchange", "", nil, map[string]any{"ticket": tkExp.Ticket}); code != http.StatusUnauthorized || !strings.Contains(string(body), "INVALID_CONSOLE_TICKET") {
			t.Fatalf("过期票据应 401 INVALID_CONSOLE_TICKET，实际 %d %s", code, body)
		}
	}()

	// 3) 身份探测与凭证边界。
	code, body, _ = doReq(http.MethodGet, "/api/platform/console-session", "", scopedCookie, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"mode":"scoped"`) ||
		!strings.Contains(string(body), `"tenant_id":"default"`) || !strings.Contains(string(body), `"app_id":"good-review"`) {
		t.Fatalf("console-session 应识别 scoped 身份: %d %s", code, body)
	}
	code, body, _ = doReq(http.MethodGet, "/api/platform/console-session", adminJWT, nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"mode":"admin"`) {
		t.Fatalf("console-session 应识别管理员身份: %d %s", code, body)
	}
	if code, _, _ := doReq(http.MethodGet, "/api/platform/console-session", "", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("无凭证 console-session 应 401，实际 %d", code)
	}
	if code, _, _ := doReq(http.MethodPost, "/api/platform/console-ticket", "", scopedCookie, map[string]any{}); code != http.StatusForbidden {
		t.Fatalf("scoped Cookie 不应能签发入口票据，应 403，实际 %d", code)
	}
	if code, _, _ := doReq(http.MethodGet, "/api/scope-auth-check", "", scopedCookie, nil); code != http.StatusUnauthorized {
		t.Fatalf("scoped Cookie 不应通过主面板 /api AuthMiddleware，应 401，实际 %d", code)
	}
	if code, _, _ := doReq(http.MethodGet, "/api/scope-auth-check", adminJWT, nil, nil); code != http.StatusOK {
		t.Fatalf("管理员 JWT 调 /api 主面板接口应 200，实际 %d", code)
	}
	if code, _, _ := doReq(http.MethodGet, "/v1/info", scopedBearer, nil, nil); code == http.StatusOK {
		t.Fatalf("scoped token 作为 Bearer 调 /v1/info 不应成功")
	}
	if code, _, _ := doReq(http.MethodGet, "/api/platform/sessions", scopedBearer, nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("scoped token 作为 Bearer 调 /api/platform 应 401，实际 %d", code)
	}
	if code, body, _ := doReq(http.MethodGet, "/api/platform/sessions", "Bearer-invalid", scopedCookie, nil); code != http.StatusUnauthorized {
		t.Fatalf("显式无效 Authorization 不应回退到 Cookie: %d %s", code, body)
	}
	if code, body, _ := doReq(http.MethodGet, "/api/platform/sessions", scopedBearer, scopedCookie, nil); code != http.StatusUnauthorized {
		t.Fatalf("scoped token 放 Bearer 时不应回退到 Cookie: %d %s", code, body)
	}
	if code, _, _ := doReq(http.MethodGet, "/harness-ui/sess_good/", "", scopedCookie, nil); code != http.StatusUnauthorized {
		t.Fatalf("/harness-ui 不应直接接受平台 scoped Cookie，应 401，实际 %d", code)
	}

	// 过期 scoped Cookie 返回 401 CONSOLE_SESSION_EXPIRED。
	code, body, _ = doReq(http.MethodPost, "/api/platform/console-ticket", adminJWT, nil, map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("签发 cookie 过期测试票据失败: %d %s", code, body)
	}
	var tkCook struct {
		Ticket string `json:"ticket"`
	}
	_ = json.Unmarshal(body, &tkCook)
	code, body, hdr = doReq(http.MethodPost, "/api/platform/console-exchange", "", nil, map[string]any{"ticket": tkCook.Ticket})
	if code != http.StatusOK {
		t.Fatalf("兑换 cookie 过期测试票据失败: %d %s", code, body)
	}
	expCookie := responseCookie(hdr, platformScopedCookieName)
	func() {
		oldNow := authInst.now
		defer func() { authInst.now = oldNow }()
		authInst.now = func() time.Time { return oldNow().Add(platformScopedSessionTTL + time.Second) }
		code, body, _ := doReq(http.MethodGet, "/api/platform/console-session", "", expCookie, nil)
		if code != http.StatusUnauthorized || !strings.Contains(string(body), "CONSOLE_SESSION_EXPIRED") {
			t.Fatalf("过期 scoped Cookie 应 401 CONSOLE_SESSION_EXPIRED，实际 %d %s", code, body)
		}
	}()

	// 4) 管理接口：scoped 全部 403。
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/api/platform/overview", nil},
		{http.MethodGet, "/api/platform/tenants", nil},
		{http.MethodPost, "/api/platform/tenants", map[string]any{"id": "evil-tenant", "name": "evil"}},
		{http.MethodGet, "/api/platform/apps", nil},
		{http.MethodGet, "/api/platform/api-keys", nil},
		{http.MethodDelete, "/api/platform/api-keys/key-x", nil},
		{http.MethodGet, "/api/platform/templates", nil},
		{http.MethodGet, "/api/platform/quotas", nil},
		{http.MethodPut, "/api/platform/quotas", map[string]any{"tenant_id": "default"}},
		{http.MethodGet, "/api/platform/webhooks", nil},
		{http.MethodGet, "/api/platform/audit", nil},
		{http.MethodGet, "/api/platform/usage", nil},
		{http.MethodGet, "/api/platform/secrets/status", nil},
		{http.MethodPost, "/api/platform/secrets/rotate", map[string]any{}},
	} {
		code, body, _ := doReq(tc.method, tc.path, "", scopedCookie, tc.body)
		if code != http.StatusForbidden || !strings.Contains(string(body), "SCOPE_FORBIDDEN") {
			t.Fatalf("scoped 调管理接口 %s %s 应 403 SCOPE_FORBIDDEN，实际 %d %s", tc.method, tc.path, code, body)
		}
	}
	if code, _, _ := doReq(http.MethodGet, "/api/platform/tenants", adminJWT, nil, nil); code != http.StatusOK {
		t.Fatalf("管理员调管理接口应仍可用，实际 %d", code)
	}

	// 5) 会话列表：scoped 强制覆盖 query 过滤，仅返回 default/good-review；管理员仍可全局/按条件查询。
	listWith := func(bearer string, cookie *http.Cookie, query string) ([]state.PlatformSession, int64) {
		t.Helper()
		code, body, _ := doReq(http.MethodGet, "/api/platform/sessions"+query, bearer, cookie, nil)
		if code != http.StatusOK {
			t.Fatalf("列表请求失败 %s: %d %s", query, code, body)
		}
		var out struct {
			Items []state.PlatformSession `json:"items"`
			Total int64                   `json:"total"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatal(err)
		}
		return out.Items, out.Total
	}
	for _, q := range []string{
		"?tenant_id=team-x&app_id=app-x&limit=100",
		"?tenant_id=*&app_id=*&limit=100",
		"?tenant_id=default&app_id=other-app&limit=100",
		"",
	} {
		items, total := listWith("", scopedCookie, q)
		if total != 3 || len(items) != 3 {
			t.Fatalf("scoped 列表 %s 应只返回 3 个 default/good-review 会话，实际 total=%d len=%d", q, total, len(items))
		}
		for _, it := range items {
			if it.TenantID != "default" || it.AppID != "good-review" {
				t.Fatalf("scoped 列表 %s 泄漏跨 scope 会话: %+v", q, it)
			}
		}
	}
	adminItems, adminTotal := listWith(adminJWT, nil, "?tenant_id=team-x&app_id=app-x&limit=100")
	if adminTotal != 1 || len(adminItems) != 1 || adminItems[0].ID != "sess_team_other_app" {
		t.Fatalf("管理员按条件过滤列表异常: total=%d items=%+v", adminTotal, adminItems)
	}
	_, adminAllTotal := listWith(adminJWT, nil, "?limit=100")
	if adminAllTotal < 6 {
		t.Fatalf("管理员全局列表应可见全部会话，total=%d", adminAllTotal)
	}

	// 6) 会话详情/停止：跨 scope 一律 404 且不得产生副作用；scope 内正常。
	for _, id := range []string{"sess_default_other_app", "sess_team_good", "sess_team_other_app"} {
		if code, _, _ := doReq(http.MethodGet, "/api/platform/sessions/"+id, "", scopedCookie, nil); code != http.StatusNotFound {
			t.Fatalf("scoped 读跨 scope 会话 %s 应 404，实际 %d", id, code)
		}
	}
	code, body, _ = doReq(http.MethodGet, "/api/platform/sessions/sess_good", "", scopedCookie, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"tenant_id":"default"`) || !strings.Contains(string(body), `"app_id":"good-review"`) {
		t.Fatalf("scoped 读本 scope 会话失败: %d %s", code, body)
	}
	if code, _, _ := doReq(http.MethodGet, "/api/platform/sessions/sess_team_good", adminJWT, nil, nil); code != http.StatusOK {
		t.Fatalf("管理员应可读任意会话，实际 %d", code)
	}
	for _, id := range []string{"sess_default_other_app", "sess_team_good"} {
		if code, _, _ := doReq(http.MethodDelete, "/api/platform/sessions/"+id, "", scopedCookie, nil); code != http.StatusNotFound {
			t.Fatalf("scoped 停止跨 scope 会话 %s 应 404，实际 %d", id, code)
		}
		row, ok, err := st.GetPlatformSession(ctx, id)
		if err != nil || !ok || row.Status == state.PlatformSessionStopped {
			t.Fatalf("跨 scope 停止不应产生副作用 %s: ok=%v status=%s err=%v", id, ok, row.Status, err)
		}
	}
	code, body, _ = doReq(http.MethodDelete, "/api/platform/sessions/sess_good_stop", "", scopedCookie, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"status":"stopped"`) {
		t.Fatalf("scoped 停止本 scope 会话失败: %d %s", code, body)
	}

	// 7) 取消 Run：跨 scope 404 且状态不变；scope 内成功；管理员全局可用。
	if code, _, _ := doReq(http.MethodPost, "/api/platform/runs/run_other_tenant/cancel", "", scopedCookie, nil); code != http.StatusNotFound {
		t.Fatalf("scoped 取消跨租户 Run 应 404，实际 %d", code)
	}
	if code, _, _ := doReq(http.MethodPost, "/api/platform/runs/run_other_app/cancel", "", scopedCookie, nil); code != http.StatusNotFound {
		t.Fatalf("scoped 取消跨 App Run 应 404，实际 %d", code)
	}
	for _, id := range []string{"run_other_tenant", "run_other_app"} {
		run, ok, err := st.GetPlatformRun(ctx, id)
		if err != nil || !ok || run.Status != state.PlatformRunQueued {
			t.Fatalf("跨 scope 取消不应改变 Run 状态 %s: ok=%v status=%s err=%v", id, ok, run.Status, err)
		}
	}
	if code, body, _ := doReq(http.MethodPost, "/api/platform/runs/run_good_done/cancel", "", scopedCookie, nil); code != http.StatusOK || !strings.Contains(string(body), `"status":"completed"`) {
		t.Fatalf("scoped 取消本 scope Run 失败: %d %s", code, body)
	}
	if code, _, _ := doReq(http.MethodPost, "/api/platform/runs/run_other_tenant/cancel", adminJWT, nil, nil); code != http.StatusOK {
		t.Fatalf("管理员应可取消任意 Run，实际 %d", code)
	}

	// 8) 聊天票据 / Shell：跨 scope 404；scope 内成功 / 已停止 409；管理员全局仍可用。
	for _, id := range []string{"sess_default_other_app", "sess_team_good", "sess_team_other_app"} {
		if code, _, _ := doReq(http.MethodPost, "/api/platform/sessions/"+id+"/dsh-ticket", "", scopedCookie, nil); code != http.StatusNotFound {
			t.Fatalf("scoped 为跨 scope 会话 %s 申请聊天票据应 404，实际 %d", id, code)
		}
		if code, _, _ := doReq(http.MethodPost, "/api/platform/sessions/"+id+"/dsh-exec", "", scopedCookie, map[string]any{"cmd": "echo cross"}); code != http.StatusNotFound {
			t.Fatalf("scoped 对跨 scope 会话 %s 执行 Shell 应 404，实际 %d", id, code)
		}
	}
	code, body, _ = doReq(http.MethodPost, "/api/platform/sessions/sess_good/dsh-ticket", "", scopedCookie, nil)
	if code != http.StatusOK || !strings.Contains(string(body), "/harness-ui/sess_good/?ticket=") {
		t.Fatalf("scoped 为 scope 内会话申请聊天票据失败: %d %s", code, body)
	}
	if code, _, _ := doReq(http.MethodPost, "/api/platform/sessions/sess_good_stopped/dsh-ticket", "", scopedCookie, nil); code != http.StatusConflict {
		t.Fatalf("scope 内已停止会话申请聊天票据应 409，实际 %d", code)
	}
	code, body, _ = doReq(http.MethodPost, "/api/platform/sessions/sess_good/dsh-exec", "", scopedCookie, map[string]any{"cmd": "echo scope-ok"})
	if code != http.StatusOK || !strings.Contains(string(body), "RAN:echo scope-ok") {
		t.Fatalf("scoped 对 scope 内会话执行 Shell 失败: %d %s", code, body)
	}
	if code, _, _ := doReq(http.MethodPost, "/api/platform/sessions/sess_team_good/dsh-ticket", adminJWT, nil, nil); code != http.StatusOK {
		t.Fatalf("管理员应为任意会话签发聊天票据，实际 %d", code)
	}

	// 9) 静态页面与主面板入口不再依赖 URL 中的 tenant_id / app_id。
	code, body, _ = doReq(http.MethodGet, "/platform-console/", "", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("平台管理台页面返回 %d", code)
	}
	page := string(body)
	for _, want := range []string{
		"/api/platform/console-exchange", "platform_console_scoped_mode",
		"credentials: 'same-origin'", "history.replaceState",
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("平台管理台页面缺少必要逻辑 %q", want)
		}
	}
	for _, banned := range []string{
		"urlParams.get('tenant_id')", "urlParams.get('app_id')", "scopedTenant", "scopedApp",
	} {
		if strings.Contains(page, banned) {
			t.Fatalf("平台管理台页面仍包含旧 URL 作用域逻辑 %q", banned)
		}
	}
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("无法定位测试源码路径")
	}
	headerPath := filepath.Join(filepath.Dir(thisFile), "..", "frontend", "src", "components", "AppHeader.vue")
	headerSrc, err := os.ReadFile(headerPath)
	if err != nil {
		t.Fatalf("读取 AppHeader.vue 失败: %v", err)
	}
	headerText := string(headerSrc)
	if !strings.Contains(headerText, "/api/platform/console-ticket") || !strings.Contains(headerText, "window.location.href = body.url") {
		t.Fatal("主面板云 Harness 入口应先签发 console-ticket 再跳转服务端返回的 URL")
	}
	if strings.Contains(headerText, "tenant_id=default") || strings.Contains(headerText, "app_id=good-review") {
		t.Fatal("主面板云 Harness 入口不应在 URL 中拼接可修改的 tenant_id / app_id")
	}
}
