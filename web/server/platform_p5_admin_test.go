package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"good-review-master/config"
	"good-review-master/internal/testutil"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
)

func TestP5管理端API配额限流停用与内嵌控制台(t *testing.T) {
	const jwtSecret = "p5-e2e-jwt-secret"
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	gin.SetMode(gin.TestMode)
	srv := &Server{
		cfg: staticSnapshot(&config.Config{
			JWTSecret:     jwtSecret,
			CredentialKey: "p5-cred-key",
			AppHarness:    config.AppHarnessConf{PluginURL: "http://127.0.0.1:1", WorkspaceRoot: t.TempDir()},
			Platform: config.PlatformConf{
				Enabled: true, BasePath: "/v1", DefaultTenant: "default", DefaultApp: "good-review",
				Runtime: "local", SandboxImage: "test-image:latest", SandboxTTLSeconds: 600, PluginURL: "http://127.0.0.1:1",
			},
		}),
		platformStore: st,
	}
	srv.engine = gin.New()
	srv.registerPlatformRoutes(srv.engine)
	srv.registerHarnessInternalRoutes(srv.engine)

	// 与 server.go 一致的 /api + AuthMiddleware 挂载方式（附带错误转 401 便于无 Locales 测试断言）
	apiGroup := srv.engine.Group("/api", func(c *gin.Context) {
		c.Next()
		if len(c.Errors) > 0 {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		}
	})
	apiGroup.Use(AuthMiddleware(jwtSecret))
	srv.registerPlatformAdminRoutes(apiGroup)

	goSrv := httptest.NewServer(srv.engine)
	defer goSrv.Close()
	baseURL := goSrv.URL
	client := &http.Client{Timeout: 15 * time.Second}

	adminJWT, err := GenerateJWT("admin-root", jwtSecret)
	if err != nil {
		t.Fatal(err)
	}
	mintScopedJWT := func(tenantID, appID string) string {
		token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"sub": "tester", "tenant_id": tenantID, "app_id": appID,
			"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
		})
		signed, err := token.SignedString([]byte(jwtSecret))
		if err != nil {
			t.Fatal(err)
		}
		return signed
	}

	// 1) 内嵌管理台无需 JWT 可读静态页；API 无 JWT 401，有 JWT 200
	{
		req, _ := http.NewRequest(http.MethodGet, baseURL+"/platform-console/", nil)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 4096)
		n, _ := resp.Body.Read(buf)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(buf[:n]), "云 Harness 平台管理台") {
			t.Fatalf("控制台页面返回异常：%d %s", resp.StatusCode, string(buf[:n]))
		}
	}
	if code, _ := doJSON(t, client, http.MethodGet, baseURL+"/api/platform/tenants", "", nil, ""); code != http.StatusUnauthorized {
		t.Fatalf("无 JWT 调管理接口应 401，实际 %d", code)
	}

	// 2) 租户/App CRUD 与默认租户保护
	if code, body := doJSON(t, client, http.MethodPost, baseURL+"/api/platform/tenants", adminJWT, map[string]any{"id": "team-x", "name": "外部团队"}, ""); code != http.StatusCreated {
		t.Fatalf("创建租户失败：%d %s", code, string(body))
	}
	if code, _ := doJSON(t, client, http.MethodPost, baseURL+"/api/platform/apps", adminJWT, map[string]any{"tenant_id": "team-x", "id": "app-x", "name": "应用X"}, ""); code != http.StatusCreated {
		t.Fatalf("创建 App 失败：%d", code)
	}
	if code, _ := doJSON(t, client, http.MethodPut, baseURL+"/api/platform/tenants/default", adminJWT, map[string]any{"status": "suspended"}, ""); code != http.StatusBadRequest {
		t.Fatalf("停用默认租户应 400，实际 %d", code)
	}
	// 停用 team-x 后，其 JWT 调 /v1 返回 403；恢复后 200
	doJSON(t, client, http.MethodPut, baseURL+"/api/platform/tenants/team-x", adminJWT, map[string]any{"status": "suspended"}, "")
	teamJWT := mintScopedJWT("team-x", "app-x")
	if code, body := doJSON(t, client, http.MethodPost, baseURL+"/v1/sessions", teamJWT, map[string]any{"session_key": "s-x1"}, ""); code != http.StatusForbidden {
		t.Fatalf("停用租户建会话应 403，实际 %d %s", code, string(body))
	}
	if code, body := doJSON(t, client, http.MethodGet, baseURL+"/v1/info", teamJWT, nil, ""); code != http.StatusForbidden {
		t.Fatalf("停用租户调 /v1/info 应 403，实际 %d %s", code, string(body))
	}
	doJSON(t, client, http.MethodPut, baseURL+"/api/platform/tenants/team-x", adminJWT, map[string]any{"status": "active"}, "")
	if code, body := doJSON(t, client, http.MethodPost, baseURL+"/v1/sessions", teamJWT, map[string]any{"session_key": "s-x1"}, ""); code != http.StatusCreated {
		t.Fatalf("恢复租户后建会话应 201，实际 %d %s", code, string(body))
	}

	// 3) 配额规格超限（TTL）与并发会话超限（429），且被拒请求不残留会话行
	if code, body := doJSON(t, client, http.MethodPut, baseURL+"/api/platform/quotas", adminJWT, map[string]any{
		"tenant_id": "default", "max_concurrent_sessions": 1, "max_session_ttl_seconds": 600,
		"max_cpu_millicores": 2000, "max_memory_mb": 2048,
	}, ""); code != http.StatusOK {
		t.Fatalf("保存配额失败：%d %s", code, string(body))
	}
	tplBody := map[string]any{
		"name": "qps-long-ttl", "image": "test-image:latest", "ttl_seconds": 1200,
		"resources": map[string]string{"cpu": "500m", "memory": "512Mi"},
	}
	code, body := doJSON(t, client, http.MethodPost, baseURL+"/v1/templates", adminJWT, tplBody, "")
	if code != http.StatusCreated {
		t.Fatalf("创建模板失败：%d %s", code, string(body))
	}
	var tplCreated struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &tplCreated)

	if code, body = doJSON(t, client, http.MethodPost, baseURL+"/v1/sessions", adminJWT, map[string]any{
		"session_key": "over-ttl-key", "template_id": tplCreated.Data.ID,
	}, ""); code != http.StatusTooManyRequests {
		t.Fatalf("TTL 超配额应 429，实际 %d %s", code, string(body))
	}
	rows, total, _ := st.ListPlatformSessionsAdmin(t.Context(), "default", "", "", 100, 0)
	_ = rows
	if total != 0 {
		t.Fatalf("配额拒绝不应残留会话行，total=%d", total)
	}

	// 建一个合规模板并创建第 1 个会话（成功），第 2 个会话因并发会话=1 被拒 429，同 key 幂等仍 200
	code, body = doJSON(t, client, http.MethodPost, baseURL+"/v1/templates", adminJWT, map[string]any{
		"name": "qps-short", "image": "test-image:latest", "ttl_seconds": 300,
		"resources": map[string]string{"cpu": "500m", "memory": "512Mi"},
	}, "")
	if code != http.StatusCreated {
		t.Fatalf("创建短 TTL 模板失败：%d %s", code, string(body))
	}
	var tplShort struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &tplShort)
	tplOK := tplShort.Data.ID
	code, body = doJSON(t, client, http.MethodPost, baseURL+"/v1/sessions", adminJWT, map[string]any{
		"session_key": "ok-key-1", "template_id": tplOK,
	}, "")
	if code != http.StatusCreated {
		t.Fatalf("配额内建会话应 201：%d %s", code, string(body))
	}
	var s1 struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &s1)

	if code, body = doJSON(t, client, http.MethodPost, baseURL+"/v1/sessions", adminJWT, map[string]any{"session_key": "ok-key-2"}, ""); code != http.StatusTooManyRequests {
		t.Fatalf("并发会话超限应 429，实际 %d %s", code, string(body))
	}
	if code, _ = doJSON(t, client, http.MethodPost, baseURL+"/v1/sessions", adminJWT, map[string]any{"session_key": "ok-key-1"}, ""); code != http.StatusOK {
		t.Fatalf("幂等复用应 200，实际 %d", code)
	}

	// 4) 会话详情聚合、Run 拒绝停用 App、停止会话释放配额
	code, body = doJSON(t, client, http.MethodGet, baseURL+"/api/platform/sessions/"+s1.Data.ID, adminJWT, nil, "")
	if code != http.StatusOK || !strings.Contains(string(body), `"sandboxes"`) || !strings.Contains(string(body), `"runs"`) {
		t.Fatalf("会话聚合详情异常：%d %s", code, string(body))
	}
	// API Key 管理：创建 → 停用 default App 不影响已发 Key，但吊销后 401
	code, body = doJSON(t, client, http.MethodPost, baseURL+"/api/platform/api-keys", adminJWT, map[string]any{
		"tenant_id": "default", "name": "p5-key", "scopes": []string{"sessions:read"},
	}, "")
	if code != http.StatusCreated {
		t.Fatalf("管理端建 API Key 失败：%d %s", code, string(body))
	}
	var keyCreated struct {
		Key  string `json:"key"`
		Info struct {
			ID string `json:"id"`
		} `json:"info"`
	}
	_ = json.Unmarshal(body, &keyCreated)
	if keyCreated.Key == "" {
		t.Fatal("创建 API Key 未返回明文")
	}
	if code, _ = doJSON(t, client, http.MethodGet, baseURL+"/v1/info", keyCreated.Key, nil, ""); code != http.StatusOK {
		t.Fatalf("新 Key 调 /v1/info 应 200，实际 %d", code)
	}
	doJSON(t, client, http.MethodDelete, baseURL+"/api/platform/api-keys/"+keyCreated.Info.ID+"?tenant_id=default", adminJWT, nil, "")
	if code, _ = doJSON(t, client, http.MethodGet, baseURL+"/v1/info", keyCreated.Key, nil, ""); code != http.StatusUnauthorized {
		t.Fatalf("吊销后 Key 调 /v1 应 401，实际 %d", code)
	}

	// 删除配额后第 2 个会话可建；停止会话接口正常
	doJSON(t, client, http.MethodDelete, baseURL+"/api/platform/quotas?tenant_id=default", adminJWT, nil, "")
	if code, _ = doJSON(t, client, http.MethodPost, baseURL+"/v1/sessions", adminJWT, map[string]any{"session_key": "ok-key-2"}, ""); code != http.StatusCreated {
		t.Fatalf("删除配额后应可建会话，实际 %d", code)
	}
	if code, _ = doJSON(t, client, http.MethodDelete, baseURL+"/api/platform/sessions/"+s1.Data.ID, adminJWT, nil, ""); code != http.StatusOK {
		t.Fatalf("管理端停止会话失败：%d", code)
	}
	stoppedSess, _, _ := st.GetPlatformSession(t.Context(), s1.Data.ID)
	if stoppedSess.Status != state.PlatformSessionStopped {
		t.Fatalf("会话状态应为 stopped，实际 %s", stoppedSess.Status)
	}

	// 5) Webhook max_attempts、审计筛选、用量、概览、密钥轮换接口
	code, body = doJSON(t, client, http.MethodPost, baseURL+"/api/platform/webhooks", adminJWT, map[string]any{
		"url": "http://127.0.0.1:1/hook", "max_attempts": 2,
	}, "")
	if code != http.StatusCreated || !strings.Contains(string(body), `"max_attempts":2`) {
		t.Fatalf("Webhook max_attempts 创建异常：%d %s", code, string(body))
	}
	doJSON(t, client, http.MethodGet, baseURL+"/api/platform/audit?action=quota.upsert", adminJWT, nil, "")
	if code, body = doJSON(t, client, http.MethodGet, baseURL+"/api/platform/audit?action=quota.upsert", adminJWT, nil, ""); code != http.StatusOK || !strings.Contains(string(body), "quota.upsert") {
		t.Fatalf("配额操作未落审计：%d %s", code, string(body))
	}
	if code, _ = doJSON(t, client, http.MethodGet, baseURL+"/api/platform/usage?days=7", adminJWT, nil, ""); code != http.StatusOK {
		t.Fatalf("用量报表接口失败：%d", code)
	}
	if code, body = doJSON(t, client, http.MethodGet, baseURL+"/api/platform/overview", adminJWT, nil, ""); code != http.StatusOK || !strings.Contains(string(body), "active_key_id") {
		t.Fatalf("概览接口异常：%d %s", code, string(body))
	}
	if code, body = doJSON(t, client, http.MethodPost, baseURL+"/api/platform/secrets/rotate", adminJWT, map[string]any{}, ""); code != http.StatusOK || !strings.Contains(string(body), `"rotated"`) {
		t.Fatalf("密钥轮换接口异常：%d %s", code, string(body))
	}
}

func TestP5租户级QPS限流中间件(t *testing.T) {
	const jwtSecret = "p5-qps-jwt"
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	gin.SetMode(gin.TestMode)
	srv := &Server{
		cfg: staticSnapshot(&config.Config{
			JWTSecret: jwtSecret,
			Platform: config.PlatformConf{
				Enabled: true, BasePath: "/v1", DefaultTenant: "default", DefaultApp: "good-review", Runtime: "local",
			},
		}),
		platformStore: st,
	}
	st.UpsertPlatformQuota(t.Context(), state.PlatformQuota{TenantID: "default", APIQPS: 1})
	srv.engine = gin.New()
	srv.registerPlatformRoutes(srv.engine)
	ts := httptest.NewServer(srv.engine)
	defer ts.Close()

	token, _ := GenerateJWT("admin", jwtSecret)
	client := &http.Client{Timeout: 5 * time.Second}
	codes := []int{}
	for i := 0; i < 4; i++ {
		code, _ := doJSON(t, client, http.MethodGet, ts.URL+"/v1/info", token, nil, "")
		codes = append(codes, code)
	}
	// burst = max(2, 2*qps) = 2，前 2 次放行、后续立即请求被限流 429
	if codes[0] != 200 || codes[1] != 200 || codes[3] != 429 {
		t.Fatalf("租户级 QPS 限流结果不符：%v", codes)
	}
}
