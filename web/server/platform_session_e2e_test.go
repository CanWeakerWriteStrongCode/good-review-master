package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"good-review-master/config"
	"good-review-master/internal/testutil"
	platformsession "good-review-master/platform/session"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
)

type sseFrame struct {
	ID    string
	Event string
	Data  string
}

func Test平台API与HTTPBridge插件回传端到端(t *testing.T) {
	const harnessToken = "internal-harness-token"
	const jwtSecret = "platform-e2e-jwt-secret"

	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatalf("Open state: %v", err)
	}
	defer func() { _ = st.Close() }()

	var inboundCount atomic.Int32
	eventsURL := "" // Go 测试 HTTP 服务地址（插件回传 /internal/platform/events 用）

	// 模拟 superagent 插件：收 Run → 回 200 → 异步把 message.delta / run.completed 回传 Go。
	pluginSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+harnessToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/platform/cancel" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		if r.URL.Path != "/platform/inbound" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req platformsession.BridgeRunRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		inboundCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"accepted":true,"harness_session_id":"dsh-e2e-1"}`))

		go func() {
			time.Sleep(80 * time.Millisecond)
			postBridgeEvent(t, eventsURL+"/internal/platform/events", harnessToken, map[string]any{
				"session_id": req.SessionID, "run_id": req.RunID, "type": "message.delta", "text": "回复：" + req.Prompt, "harness_session_id": "dsh-e2e-1",
			})
			postBridgeEvent(t, eventsURL+"/internal/platform/events", harnessToken, map[string]any{
				"session_id": req.SessionID, "run_id": req.RunID, "type": "run.completed", "text": "回复：" + req.Prompt, "harness_session_id": "dsh-e2e-1",
			})
		}()
	}))
	defer pluginSrv.Close()

	gin.SetMode(gin.TestMode)
	srv := &Server{
		cfg: staticSnapshot(&config.Config{
			JWTSecret:    jwtSecret,
			HarnessToken: harnessToken,
			AppHarness:   config.AppHarnessConf{PluginURL: pluginSrv.URL, WorkspaceRoot: t.TempDir()},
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

	goSrv := httptest.NewServer(srv.engine)
	defer goSrv.Close()
	eventsURL = goSrv.URL

	token, err := GenerateJWT("tester", jwtSecret)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 10 * time.Second}

	// 1) 创建 Session：201 → 同 session_key 幂等 200
	code, body := doJSON(t, client, http.MethodPost, goSrv.URL+"/v1/sessions", token, map[string]any{"session_key": "e2e-1"}, "")
	if code != http.StatusCreated {
		t.Fatalf("POST /v1/sessions = %d body=%s", code, string(body))
	}
	var sessResp struct {
		Data state.PlatformSession `json:"data"`
	}
	mustUnmarshal(t, body, &sessResp)
	sessID := sessResp.Data.ID

	code, body = doJSON(t, client, http.MethodPost, goSrv.URL+"/v1/sessions", token, map[string]any{"session_key": "e2e-1"}, "")
	if code != http.StatusOK {
		t.Fatalf("重复创建 session 应为 200: %d %s", code, string(body))
	}

	// 2) 建立 SSE 连接（后台读帧）
	resp, err := client.Do(mustRequest(t, http.MethodGet, goSrv.URL+"/v1/sessions/"+sessID+"/events", token))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("SSE 响应头异常: %d %v", resp.StatusCode, resp.Header)
	}
	framesCh := make(chan sseFrame, 64)
	go readSSEFrames(resp.Body, framesCh)

	// 3) 发 Run（wait=true）：插件异步回传事件后应返回 completed
	code, body = doJSON(t, client, http.MethodPost, goSrv.URL+"/v1/sessions/"+sessID+"/runs?wait=true", token, map[string]any{"message": "你好"}, "idem-e2e-1")
	if code != http.StatusAccepted {
		t.Fatalf("POST runs = %d body=%s", code, string(body))
	}
	var runResp struct {
		Data state.PlatformRun `json:"data"`
	}
	mustUnmarshal(t, body, &runResp)
	if runResp.Data.Status != state.PlatformRunCompleted {
		t.Fatalf("wait=true 返回 Run 状态 = %q body=%s, want completed", runResp.Data.Status, string(body))
	}
	runID := runResp.Data.ID

	// 同 Idempotency-Key 再发一次：200 且复用同一 run，插件不重复收到。
	code, body = doJSON(t, client, http.MethodPost, goSrv.URL+"/v1/sessions/"+sessID+"/runs", token, map[string]any{"message": "不同内容"}, "idem-e2e-1")
	if code != http.StatusOK {
		t.Fatalf("幂等重发 run = %d body=%s", code, string(body))
	}
	mustUnmarshal(t, body, &runResp)
	if runResp.Data.ID != runID || inboundCount.Load() != 1 {
		t.Fatalf("幂等重发产生了新 Run 或重复投递: id=%s count=%d", runResp.Data.ID, inboundCount.Load())
	}

	// 收集 SSE 实时事件直到 run.completed。
	seen := map[string]bool{}
	var lastCompletedSeq int64
	deadline := time.After(5 * time.Second)
	for !seen["run.completed"] {
		select {
		case f := <-framesCh:
			seen[f.Event] = true
			if f.Event == "run.completed" {
				_, _ = fmt.Sscanf(f.ID, "%d", &lastCompletedSeq)
			}
		case <-deadline:
			t.Fatalf("SSE 未在 5s 内收到 run.completed，已收到=%v", seen)
		}
	}
	for _, want := range []string{"session.started", "run.queued", "run.started", "message.delta", "run.completed"} {
		if !seen[want] {
			t.Fatalf("SSE 缺少事件 %s，实收=%v", want, seen)
		}
	}

	// Last-Event-ID 断点续传：回放 lastCompletedSeq 之后的未收事件。
	reqReplay := mustRequest(t, http.MethodGet, goSrv.URL+"/v1/sessions/"+sessID+"/events", token)
	reqReplay.Header.Set("Last-Event-ID", fmt.Sprint(lastCompletedSeq-1))
	resp2, err := client.Do(reqReplay)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	reader := bufio.NewReader(resp2.Body)
	var gotIDs []string
	_ = readNlines(resp2.Body, reader, 1, &gotIDs)
	for _, id := range gotIDs {
		if id != "" {
			var n int64
			_, _ = fmt.Sscan(id, &n)
			if n <= lastCompletedSeq-1 {
				t.Fatalf("断点续传出现旧 seq=%d，期望 > %d", n, lastCompletedSeq-1)
			}
		}
	}

	// 4) 鉴权与隔离校验
	code, _ = doJSON(t, client, http.MethodGet, goSrv.URL+"/v1/runs/"+runID, "", nil, "")
	if code != http.StatusUnauthorized {
		t.Fatalf("无 JWT 查 Run 应为 401，实际 %d", code)
	}
	// 跨租户 token（tenant_id=other）读取 default 租户的 Run → 404
	otherToken, err := signTokenWithTenant(jwtSecret, "other")
	if err != nil {
		t.Fatal(err)
	}
	code, _ = doJSON(t, client, http.MethodGet, goSrv.URL+"/v1/runs/"+runID, otherToken, nil, "")
	if code != http.StatusNotFound {
		t.Fatalf("跨租户读 Run 应为 404，实际 %d", code)
	}
	// /internal/platform/events 无 harness token → 401
	code, _ = doJSON(t, client, http.MethodPost, goSrv.URL+"/internal/platform/events", "", map[string]any{}, "")
	if code != http.StatusUnauthorized {
		t.Fatalf("内部事件接口无 token 应 401，实际 %d", code)
	}
}

func postBridgeEvent(t *testing.T, url, token string, body map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, url, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Errorf("回传事件失败: %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("回传事件 HTTP %d", resp.StatusCode)
	}
}

func doJSON(t *testing.T, client *http.Client, method, url, token string, body any, idem string) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, rd)
	if err != nil {
		t.Fatal(err)
	}
	if rd != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if idem != "" {
		req.Header.Set("Idempotency-Key", idem)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func mustRequest(t *testing.T, method, url, token string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}

func mustUnmarshal(t *testing.T, b []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("Unmarshal 失败: %v body=%s", err, string(b))
	}
}

func readSSEFrames(r io.Reader, out chan<- sseFrame) {
	sc := bufio.NewScanner(r)
	var cur sseFrame
	flush := func() {
		if cur.Event != "" {
			out <- cur
		}
		cur = sseFrame{}
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, "id: ") {
			cur.ID = strings.TrimPrefix(line, "id: ")
		} else if strings.HasPrefix(line, "event: ") {
			cur.Event = strings.TrimPrefix(line, "event: ")
		} else if strings.HasPrefix(line, "data: ") {
			cur.Data += strings.TrimPrefix(line, "data: ")
		}
	}
	close(out)
}

func readNlines(r io.Reader, br *bufio.Reader, n int, ids *[]string) error {
	count := 0
	for count < n {
		line, err := br.ReadString('\n')
		if err != nil {
			return err
		}
		if strings.HasPrefix(line, "id: ") {
			*ids = append(*ids, strings.TrimSpace(strings.TrimPrefix(line, "id: ")))
			count++
		}
	}
	return nil
}

func signTokenWithTenant(secret, tenantID string) (string, error) {
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub":       "tester",
		"tenant_id": tenantID,
		"exp":       time.Now().Add(time.Hour).Unix(),
	})
	return tok.SignedString([]byte(secret))
}
