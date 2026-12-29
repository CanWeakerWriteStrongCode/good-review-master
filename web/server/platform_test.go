package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"good-review-master/config"
	"good-review-master/onebot"
)

func TestServer挂载平台路由与鉴权(t *testing.T) {
	isolateWorkdir(t)
	secret := "platform-test-secret"

	// 平台随软件始终启动：无需 platform.enabled 开关即挂载 /v1，health 200，info 需要 JWT
	sOn := New(staticSnapshot(&config.Config{
		WebPort:   0,
		JWTSecret: secret,
		Platform: config.PlatformConf{
			BasePath:      "/v1",
			DefaultTenant: "default",
			DefaultApp:    "good-review",
		},
	}), onebot.NewClient("", nil, ""), nil)

	w := httptest.NewRecorder()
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
