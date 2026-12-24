package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"good-review-master/config"
	"good-review-master/onebot"
)

func TestServer挂载平台路由开关与鉴权(t *testing.T) {
	isolateWorkdir(t)
	secret := "platform-test-secret"

	// 默认关闭：/v1/health 不挂载（走 SPA fallback 或 404，不能返回平台 JSON）
	sOff := New(staticSnapshot(&config.Config{
		WebPort:   0,
		JWTSecret: secret,
		Platform:  config.PlatformConf{Enabled: false},
	}), onebot.NewClient("", nil, ""), nil)
	w := httptest.NewRecorder()
	sOff.engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/health", nil))
	var m map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	if _, ok := m["data"]; ok {
		t.Fatalf("platform.enabled=false 不应挂载 /v1 路由，body=%s", w.Body.String())
	}

	// 开启：health 200，info 需要 JWT
	sOn := New(staticSnapshot(&config.Config{
		WebPort:   0,
		JWTSecret: secret,
		Platform: config.PlatformConf{
			Enabled:       true,
			BasePath:      "/v1",
			DefaultTenant: "default",
			DefaultApp:    "good-review",
		},
	}), onebot.NewClient("", nil, ""), nil)

	w = httptest.NewRecorder()
	sOn.engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/health", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("enabled 时 /v1/health = %d body=%s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	sOn.engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/info", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("未带凭证 /v1/info 应为 401，实际 %d", w.Code)
	}

	token, err := GenerateJWT("admin", secret)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/info", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	sOn.engine.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("带 JWT /v1/info = %d body=%s", w.Code, w.Body.String())
	}
}
