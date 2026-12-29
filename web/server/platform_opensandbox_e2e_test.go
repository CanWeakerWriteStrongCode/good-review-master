package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"good-review-master/config"
	"good-review-master/internal/testutil"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
)

// TestP4OpenSandbox真实远程沙箱平台闭环 连接真实的 OpenSandbox server（如 WSL 的 Docker runtime），
// 不依赖 LLM：验证模板渲染 → 创建远程沙箱 → Run 拉取领取（短期令牌隔离）→ 沙箱内 Exec →
// 事件回传完成 Run → 停止会话销毁沙箱。
//
// 运行方式：
//
//	OPENSANDBOX_E2E=1 OPENSANDBOX_DOMAIN=localhost:8080 OPENSANDBOX_API_KEY=<key> \
//	  go test ./web/server -run TestP4OpenSandbox真实远程沙箱平台闭环 -v -count=1
func TestP4OpenSandbox真实远程沙箱平台闭环(t *testing.T) {
	if os.Getenv("OPENSANDBOX_E2E") != "1" {
		t.Skip("set OPENSANDBOX_E2E=1 to run real OpenSandbox platform e2e")
	}
	domain := os.Getenv("OPENSANDBOX_DOMAIN")
	if domain == "" {
		domain = "localhost:8080"
	}
	apiKey := os.Getenv("OPENSANDBOX_API_KEY")

	const jwtSecret = "osb-e2e-jwt-secret"
	const harnessToken = "osb-e2e-harness-token"

	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	gin.SetMode(gin.TestMode)
	srv := &Server{
		cfg: staticSnapshot(&config.Config{
			JWTSecret:     jwtSecret,
			HarnessToken:  harnessToken,
			CredentialKey: "osb-e2e-cred-key",
			Platform: config.PlatformConf{
				Enabled: true, BasePath: "/v1", DefaultTenant: "default", DefaultApp: "good-review",
				Runtime: "opensandbox", OpenSandboxDomain: domain, OpenSandboxAPIKey: apiKey,
				SandboxImage: "alpine:latest", SandboxTTLSeconds: 300,
			},
			AppHarness: config.AppHarnessConf{WorkspaceRoot: t.TempDir()},
		}),
		platformStore: st,
	}
	srv.engine = gin.New()
	srv.registerPlatformRoutes(srv.engine)
	srv.registerHarnessInternalRoutes(srv.engine)

	ts := httptest.NewServer(srv.engine)
	defer ts.Close()
	client := &http.Client{Timeout: 60 * time.Second}
	token, err := GenerateJWT("admin", jwtSecret)
	if err != nil {
		t.Fatal(err)
	}

	// 1) 模板 → SandboxSpec
	code, body := doJSON(t, client, http.MethodPost, ts.URL+"/v1/templates", token, map[string]any{
		"name": "osb-alpine-e2e", "image": "alpine:latest", "ttl_seconds": 300, "workspace_dir": "/workspace",
	}, "")
	if code != http.StatusCreated {
		t.Fatalf("创建模板失败: %d %s", code, string(body))
	}
	var tpl struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	mustUnmarshal(t, body, &tpl)

	// 2) 创建平台会话 → 真实 OpenSandbox 沙箱
	code, body = doJSON(t, client, http.MethodPost, ts.URL+"/v1/sessions", token, map[string]any{
		"session_key": "osb-live-session", "template_id": tpl.Data.ID,
	}, "")
	if code != http.StatusCreated {
		t.Fatalf("创建平台会话失败: %d %s", code, string(body))
	}
	var sessResp struct {
		Data state.PlatformSession `json:"data"`
	}
	mustUnmarshal(t, body, &sessResp)
	sess := sessResp.Data
	if sess.SandboxID == "" || sess.Status != state.PlatformSessionReady {
		t.Fatalf("会话未拿到远程沙箱 ID: %+v", sess)
	}
	t.Logf("OpenSandbox 实例 ID: %s", sess.SandboxID)
	svc := srv.getPlatformService(st)

	// 台账中有运行中的沙箱实例记录。
	inst, ok, err := st.GetActivePlatformSandboxForSession(context.Background(), sess.ID)
	if err != nil || !ok || inst.Provider != "opensandbox" || inst.Image != "alpine:latest" {
		t.Fatalf("沙箱台账记录异常: %+v ok=%v err=%v", inst, ok, err)
	}

	// 沙箱内真实执行命令（Provider.Exec）。
	execRes, err := svc.Provider().Exec(context.Background(), sess.SandboxID, []string{"sh", "-c", "echo from-remote-sandbox"})
	if err != nil || execRes.ExitCode != 0 || !strings.Contains(execRes.Stdout, "from-remote-sandbox") {
		t.Fatalf("远程沙箱 Exec 失败: %+v err=%v", execRes, err)
	}

	// 3) 发 Run（拉取模式保持 queued，直到沙箱内 worker 领取）。
	code, body = doJSON(t, client, http.MethodPost, ts.URL+"/v1/sessions/"+sess.ID+"/runs", token, map[string]any{"message": "远程任务一"}, "osb-run-1")
	if code != http.StatusAccepted {
		t.Fatalf("创建 Run 失败: %d %s", code, string(body))
	}
	var runResp struct {
		Data state.PlatformRun `json:"data"`
	}
	mustUnmarshal(t, body, &runResp)
	runID := runResp.Data.ID

	// 4) 沙箱短期令牌鉴权：无令牌 401、他 session 令牌 401、本会话令牌可领取。
	code, _ = doJSON(t, client, http.MethodPost, ts.URL+"/internal/platform/runs/claim", "", map[string]any{"session_id": sess.ID}, "")
	if code != http.StatusUnauthorized {
		t.Fatalf("无令牌领取 Run 应 401，实际 %d", code)
	}
	foreignTok := svc.IssueInternalToken("sess_other_user", time.Minute)
	code, _ = doJSON(t, client, http.MethodPost, ts.URL+"/internal/platform/runs/claim", foreignTok, map[string]any{"session_id": sess.ID}, "")
	if code != http.StatusUnauthorized {
		t.Fatalf("他 session 令牌冒领应 401，实际 %d", code)
	}

	tok := svc.IssueInternalToken(sess.ID, time.Minute)
	code, body = doJSON(t, client, http.MethodPost, ts.URL+"/internal/platform/runs/claim", tok, map[string]any{"session_id": sess.ID}, "")
	if code != http.StatusOK || !strings.Contains(string(body), `"claimed":true`) || !strings.Contains(string(body), `"run_id":"`+runID+`"`) {
		t.Fatalf("领取 Run 失败: %d %s", code, string(body))
	}
	// 再领应为空。
	code, body = doJSON(t, client, http.MethodPost, ts.URL+"/internal/platform/runs/claim", tok, map[string]any{"session_id": sess.ID}, "")
	if code != http.StatusOK || !strings.Contains(string(body), `"claimed":false`) {
		t.Fatalf("空队列应 claimed=false: %d %s", code, string(body))
	}

	// 5) 用短期令牌回传事件（不带全局 harness_token）完成 Run。
	code, _ = doJSON(t, client, http.MethodPost, ts.URL+"/internal/platform/events", tok, map[string]any{
		"session_id": sess.ID, "run_id": runID, "type": "message.delta", "text": "远程执行中",
	}, "")
	if code != http.StatusOK {
		t.Fatalf("短期令牌回传 message.delta 失败: %d", code)
	}
	code, _ = doJSON(t, client, http.MethodPost, ts.URL+"/internal/platform/events", tok, map[string]any{
		"session_id": sess.ID, "run_id": runID, "type": "run.completed", "text": "沙箱任务完成",
	}, "")
	if code != http.StatusOK {
		t.Fatalf("短期令牌回传 run.completed 失败: %d", code)
	}
	code, body = doJSON(t, client, http.MethodGet, ts.URL+"/v1/runs/"+runID, token, nil, "")
	if code != http.StatusOK {
		t.Fatalf("查 Run 失败: %d", code)
	}
	mustUnmarshal(t, body, &runResp)
	if runResp.Data.Status != state.PlatformRunCompleted || !strings.Contains(runResp.Data.ResultJSON, "沙箱任务完成") {
		t.Fatalf("Run 未完成: %+v", runResp.Data)
	}

	// 6) 停止会话 → 真实销毁远程沙箱，台账标记停止。
	code, body = doJSON(t, client, http.MethodDelete, ts.URL+"/v1/sessions/"+sess.ID, token, nil, "")
	if code != http.StatusOK {
		t.Fatalf("停止会话失败: %d %s", code, string(body))
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		stStatus, sErr := svc.Provider().Status(context.Background(), sess.SandboxID)
		if sErr == nil && stStatus.State == "stopped" {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	stStatus, _ := svc.Provider().Status(context.Background(), sess.SandboxID)
	if stStatus.State != "stopped" {
		t.Fatalf("远程沙箱未停止: %+v", stStatus)
	}
	if _, ok, _ := st.GetActivePlatformSandboxForSession(context.Background(), sess.ID); ok {
		t.Fatal("停止会话后沙箱台账仍为 running")
	}
	_ = json.Valid
}
