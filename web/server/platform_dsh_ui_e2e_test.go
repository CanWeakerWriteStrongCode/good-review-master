package server

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"good-review-master/config"
	"good-review-master/internal/testutil"
	platformsession "good-review-master/platform/session"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
)

// Test真实OpenSandbox沙箱DSH网页代理全链路 连接真实 OpenSandbox + 真实 DSH Web 进程，
// 验证：平台会话创建 → 管理台页面可访问 → dsh-ticket 换 HttpOnly Cookie → 反代拉首页（<base> 重写）与 JS 资源 →
// 管理端 dsh-exec 命令执行 → WebSocket 握手 101 且保持 >16s 不被 http.Server 15s WriteTimeout 掐断。
//
//	OPENSANDBOX_E2E=1 go test ./web/server -run Test真实OpenSandbox沙箱DSH网页代理全链路 -v -count=1 -timeout 5m
func Test真实OpenSandbox沙箱DSH网页代理全链路(t *testing.T) {
	if os.Getenv("OPENSANDBOX_E2E") != "1" {
		t.Skip("set OPENSANDBOX_E2E=1 to run real OpenSandbox DSH UI e2e")
	}
	domain := os.Getenv("OPENSANDBOX_DOMAIN")
	if domain == "" {
		domain = "localhost:8080"
	}
	apiKey := os.Getenv("OPENSANDBOX_API_KEY")
	if apiKey == "" {
		apiKey = "d3ddb5348a4d93a1f1498c15120aac09"
	}
	const jwtSecret = "dsh-ui-e2e-jwt-secret"

	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	// 注意：t.Cleanup 在 defer 之后执行，数据库关闭必须放到 t.Cleanup 且排在 StopSession 之后（LIFO）。
	t.Cleanup(func() { st.Close() })

	gin.SetMode(gin.TestMode)
	srv := &Server{
		cfg: staticSnapshot(&config.Config{
			JWTSecret:     jwtSecret,
			CredentialKey: "dsh-ui-e2e-cred-key",
			Platform: config.PlatformConf{
				Enabled: true, BasePath: "/v1", DefaultTenant: "default", DefaultApp: "good-review",
				Runtime: "opensandbox", OpenSandboxDomain: domain, OpenSandboxAPIKey: apiKey,
				SandboxImage: "harness-hub/harness-sandbox:latest", SandboxTTLSeconds: 900,
			},
			AppHarness: config.AppHarnessConf{WorkspaceRoot: t.TempDir(), PluginURL: "http://127.0.0.1:1"},
		}),
		platformStore: st,
	}
	engine := gin.New()
	srv.registerPlatformRoutes(engine)
	api := engine.Group("/api")
	api.Use(func(c *gin.Context) {
		c.Next()
		if len(c.Errors) > 0 && !c.Writer.Written() {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		}
	})
	api.Use(AuthMiddleware(jwtSecret))
	srv.registerPlatformAdminRoutes(api)

	ts := httptest.NewServer(engine)
	defer ts.Close()

	jwt, err := GenerateJWT("admin", jwtSecret)
	if err != nil {
		t.Fatal(err)
	}
	svc := srv.getPlatformService(st)
	ctx := context.Background()

	sess, _, err := svc.CreateSession(ctx, "default", "good-review", "dsh-ui-e2e-"+fmt.Sprint(time.Now().UnixNano()), platformsession.CreateSessionOptions{
		Image:      "harness-hub/harness-sandbox:latest",
		Entrypoint: []string{"/usr/local/bin/harness-entrypoint.sh"},
		ExtraEnvFunc: func(_ string) map[string]string {
			return map[string]string{
				"HARNESS_HUB_LLM_API_BASE": "http://172.17.0.1:9070/v1",
				"HARNESS_HUB_LLM_MODEL":    "qwen3.8-27b",
				"HARNESS_HUB_LLM_API_KEY":  "e2e-dsh-ui-placeholder",
				"HARNESS_HUB_POLL":         "0",
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = svc.StopSession(context.Background(), "default", sess.ID)
	})
	t.Logf("已创建真实沙箱会话 %s sandboxID=%s", sess.ID, sess.SandboxID)

	jar, _ := cookiejar.New(nil)
	browserClient := &http.Client{Jar: jar, Timeout: 30 * time.Second}

	// 1) 管理台静态页面包含云 Harness 入口
	resp0, err := browserClient.Get(ts.URL + "/platform-console/")
	if err != nil {
		t.Fatal(err)
	}
	b0, _ := io.ReadAll(resp0.Body)
	resp0.Body.Close()
	if resp0.StatusCode != http.StatusOK || !strings.Contains(string(b0), "云 Harness 列表") || !strings.Contains(string(b0), "openHarnessChat") {
		t.Fatalf("管理台页面内容异常: %d", resp0.StatusCode)
	}

	// 2) 申请 dsh-ticket
	code, tb, _ := rawReq(t, browserClient, http.MethodPost, ts.URL+"/api/platform/sessions/"+sess.ID+"/dsh-ticket", "Bearer "+jwt, nil)
	if code != http.StatusOK {
		t.Fatalf("dsh-ticket 失败: %d %s", code, tb)
	}
	var tResp struct {
		URL string `json:"url"`
	}
	_ = json.Unmarshal([]byte(tb), &tResp)

	// 3) 浏览器式访问 ticket URL（跟随 303 跳转，cookiejar 保存代理 Cookie）→ 等待 DSH 就绪出 index.html
	var htmlBody string
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		r, err := browserClient.Get(ts.URL + tResp.URL)
		if err != nil {
			t.Fatalf("请求聊天入口失败: %v", err)
		}
		raw, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode == http.StatusOK && strings.Contains(string(raw), `id="root"`) {
			htmlBody = string(raw)
			break
		}
		t.Logf("DSH 尚未就绪 (status=%d)，2s 后重试...", r.StatusCode)
		time.Sleep(2 * time.Second)
	}
	if htmlBody == "" {
		t.Fatal("90s 内未能通过反代拉到 DSH index.html")
	}
	wantBase := `<base href="/harness-ui/` + sess.ID + `/">`
	if !strings.Contains(htmlBody, wantBase) || strings.Contains(htmlBody, `<base href="./">`) {
		t.Fatalf("反代 HTML <base> 重写不正确，期望包含 %s，片段: %.400s", wantBase, htmlBody)
	}

	// 4) 拉取入口 JS 资源（相对路径基于前缀解析）
	mjs := regexp.MustCompile(`src="(\./assets/[^"]+\.js)"`).FindStringSubmatch(htmlBody)
	if len(mjs) < 2 {
		t.Fatalf("index.html 未找到入口 JS 引用: %.600s", htmlBody)
	}
	baseURL, _ := url.Parse(ts.URL + "/harness-ui/" + sess.ID + "/")
	jsRel, _ := url.Parse(mjs[1])
	jsURL := baseURL.ResolveReference(jsRel).String()
	respJS, err := browserClient.Get(jsURL)
	if err != nil {
		t.Fatal(err)
	}
	jsBody, _ := io.ReadAll(respJS.Body)
	respJS.Body.Close()
	if respJS.StatusCode != http.StatusOK || len(jsBody) < 10000 {
		t.Fatalf("入口 JS 拉取失败: %d len=%d url=%s", respJS.StatusCode, len(jsBody), jsURL)
	}
	t.Logf("入口 JS 经反代拉取成功: %s (%d 字节)", jsURL, len(jsBody))

	// 5) 管理端沙箱 Exec 接口
	code, eb, _ := rawReq(t, browserClient, http.MethodPost, ts.URL+"/api/platform/sessions/"+sess.ID+"/dsh-exec", "Bearer "+jwt, map[string]any{
		"cmd": "echo e2e-shell-ok && ps aux | grep -c dsh",
	})
	if code != http.StatusOK || !strings.Contains(eb, "e2e-shell-ok") {
		t.Fatalf("dsh-exec 失败: %d %s", code, eb)
	}

	// 6) WebSocket 握手（复用 jar 中的浏览器 Cookie + Bearer JWT）→ 101，且保持 >16s 不断
	tsHost := strings.TrimPrefix(ts.URL, "http://")
	conn, err := net.DialTimeout("tcp", tsHost, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	cookieForWS := ""
	for _, ck := range jar.Cookies(mustParseURL(t, ts.URL+"/harness-ui/"+sess.ID+"/")) {
		if cookieForWS != "" {
			cookieForWS += "; "
		}
		cookieForWS += ck.Name + "=" + ck.Value
	}
	wsKey := base64.StdEncoding.EncodeToString([]byte("1234567890abcdef"))
	_, _ = fmt.Fprintf(conn, "GET /harness-ui/%s/api/remote.mux HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nCookie: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", sess.ID, tsHost, jwt, cookieForWS, wsKey)
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		t.Fatalf("真实 DSH WebSocket 经反代握手应 101，实际 %q err=%v", statusLine, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("读取 101 响应头失败: %v", err)
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	_ = conn.SetReadDeadline(time.Time{})
	t.Log("WebSocket 101 握手成功，保持空闲 16s 验证不会被 http.Server 超时掐断...")

	// 用活跃检测：等待 16s 后发一个 WebSocket ping 帧（opcode 0x9, masked 空帧: 0x89, 0x80, mask 4 bytes）
	// 或直接检测 conn 未收到 EOF/关闭帧；DSH 服务端自身有心跳，读循环若被关闭会立刻 EOF。
	errCh := make(chan error, 1)
	go func() {
		one := make([]byte, 1)
		// 如果服务端发了心跳帧或主动关闭会读到数据/EOF；若纯空闲超时也会返回 EOF/error
		_, err := br.Read(one)
		errCh <- err
	}()
	select {
	case err := <-errCh:
		// 若只是收到服务端心跳字节则视为存活；若 EOF/连接重置则说明被掐断
		if err != nil {
			t.Fatalf("WebSocket 在 16s 内被断开（疑似 http.Server WriteTimeout）: %v", err)
		}
		t.Log("WebSocket 收到服务端帧，连接保持活跃")
	case <-time.After(16 * time.Second):
		t.Log("WebSocket 空闲超过 16s 仍未断开（WriteTimeout 清理生效）")
	}
}

func mustParseURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
