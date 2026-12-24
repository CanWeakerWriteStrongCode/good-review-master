package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"gopkg.in/yaml.v3"
)

func TestOpenAPI契约YAML可解析且含会话接口(t *testing.T) {
	var doc map[string]any
	if err := yaml.Unmarshal(OpenAPISpec(), &doc); err != nil {
		t.Fatalf("OpenAPI YAML 解析失败: %v", err)
	}
	paths, ok := doc["paths"].(map[string]any)
	if !ok {
		t.Fatal("OpenAPI 缺少 paths")
	}
	for _, p := range []string{"/health", "/info", "/sessions", "/sessions/{id}", "/sessions/{id}/runs", "/runs/{id}", "/runs/{id}/cancel", "/sessions/{id}/events", "/templates", "/templates/{id}", "/templates/{id}/rollback", "/knowledge-sources", "/knowledge-sources/{id}", "/sessions/{id}/git-proxy-url", "/audit", "/api-keys", "/api-keys/{id}", "/webhooks", "/webhooks/{id}", "/usage"} {
		if _, ok := paths[p]; !ok {
			t.Fatalf("OpenAPI 缺少路径 %s", p)
		}
	}
}

func signTestJWT(t *testing.T, secret string) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub": "alice",
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	s, err := tok.SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPlatformRoutesDisabled(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	if err := RegisterRoutes(engine, Options{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/health", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("disabled 时 /v1/health 应为 404，实际 %d", w.Code)
	}
}

func TestPlatformHealthOpenAPIAndAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	if err := RegisterRoutes(engine, Options{
		Enabled:       true,
		BasePath:      "/v1",
		DefaultTenant: "default",
		DefaultApp:    "good-review",
		JWTSecret:     "secret",
	}); err != nil {
		t.Fatal(err)
	}

	// health 公开，带统一信封与 X-Request-ID
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/health", nil))
	if w.Code != http.StatusOK || w.Header().Get("X-Request-ID") == "" {
		t.Fatalf("health status=%d headers=%v", w.Code, w.Header())
	}
	var env map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env["request_id"] != w.Header().Get("X-Request-ID") || env["data"].(map[string]any)["status"] != "ok" {
		t.Fatalf("health envelope = %v", env)
	}

	// X-Request-ID 透传
	req := httptest.NewRequest(http.MethodGet, "/v1/health", nil)
	req.Header.Set("X-Request-ID", "custom-req-123")
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Header().Get("X-Request-ID") != "custom-req-123" {
		t.Fatalf("request id not propagated: %q", w.Header().Get("X-Request-ID"))
	}

	// OpenAPI 可公开获取
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/openapi.yaml", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "openapi: 3.0.3") {
		t.Fatalf("openapi.yaml status=%d body=%s", w.Code, w.Body.String()[:80])
	}

	// 未带凭证访问受保护接口 → 401 平台错误信封
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/info", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized status = %d, want 401", w.Code)
	}
	var errEnv errorEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &errEnv); err != nil || errEnv.Code != "UNAUTHORIZED" || errEnv.RequestID == "" {
		t.Fatalf("error envelope = %+v, err=%v body=%s", errEnv, err, w.Body.String())
	}

	// 有效 JWT → 200
	req = httptest.NewRequest(http.MethodGet, "/v1/info", nil)
	req.Header.Set("Authorization", "Bearer "+signTestJWT(t, "secret"))
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("valid token status = %d body=%s", w.Code, w.Body.String())
	}

	// 错误密钥签发的 JWT → 401
	req = httptest.NewRequest(http.MethodGet, "/v1/info", nil)
	req.Header.Set("Authorization", "Bearer "+signTestJWT(t, "wrong"))
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong secret status = %d, want 401", w.Code)
	}
}
