package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"good-review-master/config"
	"good-review-master/internal/testutil"
	platformapi "good-review-master/platform/api"
	webhookservice "good-review-master/platform/webhook"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
)

func TestP3APIKeyScope限流Webhook投递用量与分页(t *testing.T) {
	const jwtSecret = "p3-e2e-jwt-secret"
	const harnessToken = "p3-e2e-harness-token"

	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	eventsURL := ""
	// 模拟插件：收 Run 后异步回传 message.delta + run.completed。
	pluginSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+harnessToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req struct {
			RunID     string `json:"run_id"`
			SessionID string `json:"session_id"`
			Prompt    string `json:"prompt"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"accepted":true,"harness_session_id":"dsh-p3"}`))
		go func() {
			time.Sleep(30 * time.Millisecond)
			postBridgeEvent(t, eventsURL+"/internal/platform/events", harnessToken, map[string]any{
				"session_id": req.SessionID, "run_id": req.RunID, "type": "run.completed", "text": "ok:" + req.Prompt,
			})
		}()
	}))
	defer pluginSrv.Close()

	gin.SetMode(gin.TestMode)
	srv := &Server{
		cfg: staticSnapshot(&config.Config{
			JWTSecret:     jwtSecret,
			HarnessToken:  harnessToken,
			CredentialKey: "p3-cred-key",
			AppHarness:    config.AppHarnessConf{PluginURL: pluginSrv.URL, WorkspaceRoot: t.TempDir()},
			Platform: config.PlatformConf{
				Enabled: true, BasePath: "/v1", DefaultTenant: "default", DefaultApp: "default",
				PluginURL: pluginSrv.URL,
			},
		}),
		platformStore: st,
	}
	srv.engine = gin.New()
	srv.registerPlatformRoutes(srv.engine)
	srv.registerHarnessInternalRoutes(srv.engine)
	if srv.platformWebhookDisp != nil {
		defer srv.platformWebhookDisp.Close()
	}

	goSrv := httptest.NewServer(srv.engine)
	defer goSrv.Close()
	eventsURL = goSrv.URL
	jwtToken, err := GenerateJWT("admin", jwtSecret)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 15 * time.Second}

	// 1) 用 JWT 创建只带 sessions:write 的 API Key。
	code, body := doJSON(t, client, http.MethodPost, goSrv.URL+"/v1/api-keys", jwtToken, map[string]any{
		"name": "writer-only", "scopes": []string{"sessions:write"},
	}, "")
	if code != http.StatusCreated {
		t.Fatalf("创建 API Key 失败: %d %s", code, string(body))
	}
	var keyCreated struct {
		Data struct {
			Key  string `json:"key"`
			Info struct {
				ID string `json:"id"`
			} `json:"info"`
		} `json:"data"`
	}
	mustUnmarshal(t, body, &keyCreated)
	ak1 := keyCreated.Data.Key
	key1ID := keyCreated.Data.Info.ID

	// 2) 用 sessions:write key 创建会话（201），但读会话应为 403（缺 sessions:read）。
	code, body = doJSON(t, client, http.MethodPost, goSrv.URL+"/v1/sessions", ak1, map[string]any{"session_key": "p3-key-test"}, "")
	if code != http.StatusCreated {
		t.Fatalf("API Key 创建会话失败: %d %s", code, string(body))
	}
	var sessResp struct {
		Data state.PlatformSession `json:"data"`
	}
	mustUnmarshal(t, body, &sessResp)
	sessID := sessResp.Data.ID

	code, body = doJSON(t, client, http.MethodGet, goSrv.URL+"/v1/sessions/"+sessID, ak1, nil, "")
	if code != http.StatusForbidden || !strings.Contains(string(body), "FORBIDDEN") {
		t.Fatalf("缺少 sessions:read 应 403，实际 %d %s", code, string(body))
	}
	// API Key 也不能调用 /api-keys 管理接口。
	code, _ = doJSON(t, client, http.MethodGet, goSrv.URL+"/v1/api-keys", ak1, nil, "")
	if code != http.StatusForbidden {
		t.Fatalf("普通 API Key 访问管理接口应 403，实际 %d", code)
	}

	// 创建权限齐全的业务 Key（sessions/runs/usage 读写）。
	_, body = doJSON(t, client, http.MethodPost, goSrv.URL+"/v1/api-keys", jwtToken, map[string]any{
		"name": "runner", "scopes": []string{"sessions:read", "sessions:write", "runs:write", "usage:read"},
	}, "")
	mustUnmarshal(t, body, &keyCreated)
	ak2 := keyCreated.Data.Key

	// 3) Webhook 订阅：仅订阅 run.completed，接收方校验 HMAC 签名。
	var (
		whMu     sync.Mutex
		whBodies []byte
		whSig    string
		whTypes  []string
	)
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		whMu.Lock()
		whBodies = b
		whSig = r.Header.Get("X-Platform-Signature-256")
		whTypes = append(whTypes, r.Header.Get("X-Platform-Event"))
		whMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer whSrv.Close()

	code, body = doJSON(t, client, http.MethodPost, goSrv.URL+"/v1/webhooks", jwtToken, map[string]any{
		"url": whSrv.URL, "events": []string{"run.completed"},
	}, "")
	if code != http.StatusCreated {
		t.Fatalf("创建 webhook 失败: %d %s", code, string(body))
	}
	var whCreated struct {
		Data struct {
			Secret string `json:"secret"`
		} `json:"data"`
	}
	mustUnmarshal(t, body, &whCreated)
	whSecret := whCreated.Data.Secret

	// 用 ak2 发 Run 并同步等待完成 → 触发 Webhook 投递。
	code, body = doJSON(t, client, http.MethodPost, goSrv.URL+"/v1/sessions/"+sessID+"/runs?wait=true", ak2, map[string]any{"message": "hi-webhook"}, "p3-run-1")
	if code != http.StatusAccepted || !strings.Contains(string(body), `"completed"`) {
		t.Fatalf("带 wait 的 Run 未完成: %d %s", code, string(body))
	}

	// 确认收到 run.completed Webhook 且签名匹配，且未混入 run.started 等未订阅事件。
	whDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(whDeadline) {
		whMu.Lock()
		gotLen := len(whBodies)
		whMu.Unlock()
		if gotLen > 0 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	whMu.Lock()
	gotBody, gotSig, types := whBodies, whSig, append([]string(nil), whTypes...)
	whMu.Unlock()
	if len(gotBody) == 0 {
		t.Fatal("未收到 Webhook 投递")
	}
	if !webhookservice.VerifySignature([]byte(whSecret), gotBody, gotSig) {
		t.Fatalf("Webhook HMAC 签名不匹配: body=%s sig=%s", string(gotBody), gotSig)
	}
	for _, tp := range types {
		if tp != "run.completed" {
			t.Fatalf("订阅了 run.completed 却收到 %s", tp)
		}
	}

	// 4) 用量查询：Run 完成后已有 run 指标聚合。
	code, body = doJSON(t, client, http.MethodGet, goSrv.URL+"/v1/usage", ak2, nil, "")
	if code != http.StatusOK || !strings.Contains(string(body), `"metric":"run"`) {
		t.Fatalf("用量接口异常: %d %s", code, string(body))
	}

	// 5) 吊销 ak1 后失效（401）。
	code, _ = doJSON(t, client, http.MethodDelete, goSrv.URL+"/v1/api-keys/"+key1ID, jwtToken, nil, "")
	if code != http.StatusOK {
		t.Fatalf("吊销 API Key 失败: %d", code)
	}
	code, _ = doJSON(t, client, http.MethodGet, goSrv.URL+"/v1/sessions/"+sessID, ak1, nil, "")
	if code != http.StatusUnauthorized {
		t.Fatalf("吊销后仍可使用 API Key: %d", code)
	}

	// 6) 限流验证：单独挂一个低 QPS（1 QPS、burst=2）的 /v1 路由组。
	engineLimited := gin.New()
	if err := platformapi.RegisterRoutes(engineLimited, platformapi.Options{
		Enabled: true, BasePath: "/v1", JWTSecret: jwtSecret, Store: st, APIKeyRatePerSec: 1,
	}); err != nil {
		t.Fatal(err)
	}
	limitedSrv := httptest.NewServer(engineLimited)
	defer limitedSrv.Close()
	got429 := false
	for i := 0; i < 8; i++ {
		resp, err := client.Get(limitedSrv.URL + "/v1/usage")
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			got429 = true
		}
		resp.Body.Close()
	}
	// 上面没传 Authorization（401 先于限流返回），改用带 API Key 的请求测限流。
	got429 = false
	for i := 0; i < 8; i++ {
		code, _ = doJSON(t, client, http.MethodGet, limitedSrv.URL+"/v1/usage", ak2, nil, "")
		if code == http.StatusTooManyRequests {
			got429 = true
			break
		}
	}
	if !got429 {
		t.Fatal("低 QPS 配置下高频调用未触发 429 限流")
	}

	// 7) 游标分页验证：创建 3 个 MCP 知识源，按 limit=2 分两页拉取。
	for i := 0; i < 3; i++ {
		_, _ = doJSON(t, client, http.MethodPost, goSrv.URL+"/v1/knowledge-sources", jwtToken, map[string]any{
			"type": "mcp", "name": "mcp-page-" + strings.Repeat("x", i+1),
			"config": map[string]any{"url": "https://mcp.example.com"},
		}, "")
	}
	code, body = doJSON(t, client, http.MethodGet, goSrv.URL+"/v1/knowledge-sources?type=mcp&limit=2", jwtToken, nil, "")
	if code != http.StatusOK {
		t.Fatalf("分页查询失败: %d", code)
	}
	// knowledge-sources data 为对象数组，用 map 解析校验分页长度与游标。
	var genericPage struct {
		Data       []map[string]any `json:"data"`
		NextCursor string           `json:"next_cursor"`
	}
	mustUnmarshal(t, body, &genericPage)
	if len(genericPage.Data) != 2 || genericPage.NextCursor == "" {
		t.Fatalf("第一页分页异常: len=%d next=%q", len(genericPage.Data), genericPage.NextCursor)
	}
	code, body = doJSON(t, client, http.MethodGet, goSrv.URL+"/v1/knowledge-sources?type=mcp&limit=2&cursor="+genericPage.NextCursor, jwtToken, nil, "")
	var genericPage2 struct {
		Data       []map[string]any `json:"data"`
		NextCursor string           `json:"next_cursor"`
	}
	mustUnmarshal(t, body, &genericPage2)
	if code != http.StatusOK || len(genericPage2.Data) != 1 || genericPage2.NextCursor != "" {
		t.Fatalf("第二页分页异常: code=%d body=%s", code, string(body))
	}
}
