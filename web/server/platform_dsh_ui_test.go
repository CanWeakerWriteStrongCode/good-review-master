package server

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"good-review-master/config"
	"good-review-master/internal/testutil"
	platformsandbox "good-review-master/platform/sandbox"
	platformsession "good-review-master/platform/session"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
)

// fakeDSHBackend 模拟沙箱内 DSH Web 的行为（启动 token 换 Cookie、<base>、/connect 与 WS 握手）。
type fakeDSHBackend struct {
	mu        sync.Mutex
	token     string
	secretTag string // 区分不同沙箱的 Cookie 值
	gotHosts  []string
	gotOrigin []string
	gotCookie []string
}

func (b *fakeDSHBackend) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 模拟 OpenSandbox ingress：路径带 /proxy/3080 前缀，剥离后转给 127.0.0.1:3080 的 DSH。
		if !strings.HasPrefix(r.URL.Path, "/proxy/3080") {
			http.Error(w, "bad prefix", 500)
			return
		}
		sub := strings.TrimPrefix(r.URL.Path, "/proxy/3080")
		if sub == "" {
			sub = "/"
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = sub

		b.mu.Lock()
		b.gotHosts = append(b.gotHosts, r2.Host)
		b.gotOrigin = append(b.gotOrigin, r2.Header.Get("Origin"))
		b.gotCookie = append(b.gotCookie, r2.Header.Get("Cookie"))
		b.mu.Unlock()

		validCookie := strings.Contains(r2.Header.Get("Cookie"), "dsh-auth-"+b.secretTag+"=good") || strings.Contains(r2.Header.Get("Cookie"), "dsh-auth-op-"+b.secretTag+"=op")

		switch {
		case sub == "/" && r2.URL.Query().Get("token") == b.token:
			http.SetCookie(w, &http.Cookie{Name: "dsh-auth-" + b.secretTag, Value: "good", Path: "/", HttpOnly: true})
			w.Header().Set("Location", "./")
			w.WriteHeader(http.StatusSeeOther)
		case sub == "/":
			if !validCookie {
				http.Error(w, "dsh web authentication required", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, `<!doctype html><html><head><base href="./"></head><body>CHAT_UI_`+b.secretTag+`</body></html>`)
		case sub == "/connect":
			if r2.URL.Query().Get("token") != b.token {
				http.Error(w, "no token", http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "dsh-auth-op-" + b.secretTag, Value: "op", Path: "/", HttpOnly: true})
			w.Header().Set("Location", "./api/remote.mux")
			w.WriteHeader(http.StatusFound)
		case sub == "/plugins/":
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = io.WriteString(w, r2.URL.RawQuery)
		case sub == "/api/ping":
			if !validCookie {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"ok": "1", "host": r2.Host, "origin": r2.Header.Get("Origin"), "cookie": r2.Header.Get("Cookie")})
		case sub == "/ws-echo":
			if r2.Header.Get("Upgrade") != "websocket" {
				http.Error(w, "need upgrade", 400)
				return
			}
			hj, ok := w.(http.Hijacker)
			if !ok {
				t_fatalInHandler(w, "no hijacker")
				return
			}
			conn, buf, err := hj.Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			key := r2.Header.Get("Sec-WebSocket-Key")
			sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
			_, _ = fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(sum[:]))
			// 原样回显后续字节（不解析帧，简单验证双向字节流透传）
			_, _ = io.Copy(conn, buf)
		default:
			http.NotFound(w, r2)
		}
	})
}

func t_fatalInHandler(w http.ResponseWriter, msg string) {
	http.Error(w, msg, 500)
}

type fakeDSHProvider struct {
	platformsandbox.SandboxProvider
	backend   *fakeDSHBackend
	backendMu sync.Mutex
	execCalls int
	lastCmd   []string
	pepURL    string
}

func (p *fakeDSHProvider) Name() string { return "fake" }
func (p *fakeDSHProvider) Status(_ context.Context, id string) (platformsandbox.SandboxStatus, error) {
	return platformsandbox.SandboxStatus{ID: id, State: "running"}, nil
}
func (p *fakeDSHProvider) Exec(_ context.Context, id string, cmd []string) (platformsandbox.ExecResult, error) {
	p.backendMu.Lock()
	p.execCalls++
	p.lastCmd = append([]string(nil), cmd...)
	p.backendMu.Unlock()
	if len(cmd) >= 3 && strings.Contains(cmd[2], "harness-dsh.log") {
		return platformsandbox.ExecResult{ExitCode: 0, Stdout: "dsh web: http://127.0.0.1:3080/?token=" + p.backend.token + "\n"}, nil
	}
	if len(cmd) >= 3 {
		return platformsandbox.ExecResult{ExitCode: 0, Stdout: "RAN:" + cmd[2]}, nil
	}
	return platformsandbox.ExecResult{ExitCode: 0}, nil
}
func (p *fakeDSHProvider) PortEndpoint(_ context.Context, _ string, _ int) (string, error) {
	return p.pepURL, nil
}

func TestPlatformDSHUI代理与票据鉴权单元测试(t *testing.T) {
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	const jwtSecret = "dsh-ui-unit-jwt-secret"

	// 后端 A（沙箱 A）
	backA := &fakeDSHBackend{token: "tokAlpha_123", secretTag: "A"}
	srvBackA := httptest.NewServer(backA.handler())
	defer srvBackA.Close()
	provA := &fakeDSHProvider{backend: backA, pepURL: srvBackA.URL + "/proxy/3080"}

	// 后端 B（沙箱 B，独立 token 与 Cookie secret）
	backB := &fakeDSHBackend{token: "tokBeta_456", secretTag: "B"}
	srvBackB := httptest.NewServer(backB.handler())
	defer srvBackB.Close()
	provB := &fakeDSHProvider{backend: backB, pepURL: srvBackB.URL + "/proxy/3080"}

	// 单 provider 按 sandboxID 路由到不同后端 + endpoint，模拟多沙箱
	multiProv := &multiFakeProvider{byID: map[string]*fakeDSHProvider{"sb_a": provA, "sb_b": provB}}

	gin.SetMode(gin.TestMode)
	srv := &Server{
		cfg: staticSnapshot(&config.Config{
			JWTSecret:     jwtSecret,
			CredentialKey: "dsh-ui-cred",
			Platform:      config.PlatformConf{Enabled: true, Runtime: "opensandbox", DefaultTenant: "default", DefaultApp: "good-review"},
		}),
		platformStore: st,
	}
	srv.platformSessionSvc = platformsession.NewService(platformsession.Options{Store: st, Provider: multiProv})
	engine := gin.New()
	api := engine.Group("/api")
	api.Use(func(c *gin.Context) {
		c.Next()
		if len(c.Errors) > 0 && !c.Writer.Written() {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		}
	})
	api.Use(AuthMiddleware(jwtSecret))
	srv.registerPlatformDSHAdminRoutes(api)
	srv.registerPlatformDSHProxyRoutes(engine)
	ts := httptest.NewServer(engine)
	defer ts.Close()

	ctx := context.Background()
	seedSession := func(id, sbID string) {
		_, _, err := st.CreatePlatformSession(ctx, state.PlatformSession{
			ID: id, TenantID: "default", AppID: "good-review", SessionKey: id, Status: "ready", SandboxID: sbID,
		})
		if err != nil {
			t.Fatal(err)
		}
		_ = st.CreatePlatformSandboxInstance(ctx, state.PlatformSandboxInstance{ID: sbID, SessionID: id, Provider: "fake", ProviderRef: sbID, Status: "running"})
	}
	seedSession("sess_ui_a", "sb_a")
	seedSession("sess_ui_b", "sb_b")

	jwt, _ := GenerateJWT("admin", jwtSecret)
	noRedir := &http.Client{CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}

	// 1) 未鉴权直接访问反代 → 401
	code, body, _ := rawReq(t, noRedir, http.MethodGet, ts.URL+"/harness-ui/sess_ui_a/", "", nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("未鉴权应 401，实际 %d %s", code, body)
	}

	// 2) ticket 接口需 JWT；拿 ticket 换 Cookie 后访问首页与静态资源
	code, body, _ = rawReq(t, noRedir, http.MethodPost, ts.URL+"/api/platform/sessions/sess_ui_a/dsh-ticket", "", nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("无 JWT 获取 ticket 应 401，实际 %d", code)
	}
	code, body, _ = rawReq(t, noRedir, http.MethodPost, ts.URL+"/api/platform/sessions/sess_ui_a/dsh-ticket", "Bearer "+jwt, nil)
	if code != http.StatusOK {
		t.Fatalf("获取 ticket 失败: %d %s", code, body)
	}
	var ticketResp struct {
		URL string `json:"url"`
	}
	_ = json.Unmarshal([]byte(body), &ticketResp)
	ticketURL, _ := url.Parse(ticketResp.URL)
	if ticketURL.Query().Get("ticket") == "" {
		t.Fatalf("ticket URL 缺少 ticket 参数: %s", ticketResp.URL)
	}

	// 带票据 GET → 303 跳干净 URL + 下发 HttpOnly Cookie
	code, _, hdr := rawReq(t, noRedir, http.MethodGet, ts.URL+ticketResp.URL, "", nil)
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "/harness-ui/sess_ui_a/") {
		t.Fatalf("ticket 换 Cookie 应 303 到干净 URL，实际 %d loc=%s", code, hdr.Get("Location"))
	}
	setCk := hdr.Get("Set-Cookie")
	if !strings.Contains(setCk, "HttpOnly") || strings.Contains(hdr.Get("Location"), "ticket=") {
		t.Fatalf("Cookie 应 HttpOnly 且跳转地址不得再带 ticket: %v loc=%s", setCk, hdr.Get("Location"))
	}
	// 解析下发 Cookie 供后续请求用
	cookies := []*http.Cookie{}
	for _, raw := range hdr.Values("Set-Cookie") {
		for _, kv := range strings.Split(raw, ";") {
			if strings.HasPrefix(strings.TrimSpace(kv), "dsh_ui_") {
				p := strings.TrimSpace(kv)
				n, v, _ := strings.Cut(p, "=")
				cookies = append(cookies, &http.Cookie{Name: n, Value: v})
			}
		}
	}
	cookieHdr := ""
	if len(cookies) > 0 {
		cookieHdr = cookies[0].Name + "=" + cookies[0].Value
	}

	// 用 Cookie 请求首页：200、<base> 已改成反代前缀、无 <base href="./">、无 Set-Cookie 泄漏给浏览器
	code, body, hdr = rawReq(t, noRedir, http.MethodGet, ts.URL+"/harness-ui/sess_ui_a/", cookieHdr, nil)
	if code != http.StatusOK || !strings.Contains(body, `<base href="/harness-ui/sess_ui_a/">`) || strings.Contains(body, `<base href="./">`) {
		t.Fatalf("首页 <base> 重写失败: code=%d body=%s", code, body)
	}
	if hdr.Get("Set-Cookie") != "" {
		t.Fatalf("DSH Set-Cookie 不应下发到浏览器: %s", hdr.Get("Set-Cookie"))
	}

	// 3) Bearer JWT 直接访问 /connect（不带 token 参数）→ 代理自动补 token → 302 且 Cookie Jar 换成 operator Cookie
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/harness-ui/sess_ui_a/connect?interactions=answer", nil)
	req.Header.Set("Authorization", "Bearer "+jwt)
	codeResp, err := noRedir.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	code = codeResp.StatusCode
	codeResp.Body.Close()
	if code != http.StatusFound {
		t.Fatalf("/connect 自动补 token 应返回 302，实际 %d", code)
	}

	// 携带 Origin 请求 /api/ping：Host 应为 127.0.0.1:3080，Origin 被重写一致，Cookie 包含 operator Cookie
	req2, _ := http.NewRequest(http.MethodGet, ts.URL+"/harness-ui/sess_ui_a/api/ping", nil)
	req2.Header.Set("Authorization", "Bearer "+jwt)
	req2.Header.Set("Origin", ts.URL)
	resp2, err := noRedir.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	b2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK || !strings.Contains(string(b2), `"host":"127.0.0.1:3080"`) || !strings.Contains(string(b2), `dsh-auth-op-A=op`) {
		t.Fatalf("Cookie Jar / Host / Origin 处理异常: status=%d body=%s", resp2.StatusCode, string(b2))
	}

	// 插件合并地址 /plugins/??... 的 RawQuery 必须原样透传（不能被 q.Encode() 编码掉 ? 与逗号）
	rawPluginQ := "?@deepseek-ai/a/client.js,@b/c/client.js&rev=123"
	preq, _ := http.NewRequest(http.MethodGet, ts.URL+"/harness-ui/sess_ui_a/plugins/?"+rawPluginQ, nil)
	preq.Header.Set("Authorization", "Bearer "+jwt)
	pr, err := noRedir.Do(preq)
	if err != nil {
		t.Fatal(err)
	}
	pb, _ := io.ReadAll(pr.Body)
	pr.Body.Close()
	if pr.StatusCode != http.StatusOK || string(pb) != rawPluginQ {
		t.Fatalf("插件合并 RawQuery 未原样透传: status=%d got=%q want=%q", pr.StatusCode, string(pb), rawPluginQ)
	}

	// 4) 跨会话 Cookie 隔离：sess_ui_a 的 Cookie 不能访问 sess_ui_b
	code, _, _ = rawReq(t, noRedir, http.MethodGet, ts.URL+"/harness-ui/sess_ui_b/", cookieHdr, nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("A 的 Cookie 不应能打开 B 的聊天界面，实际 %d", code)
	}

	// 5) WebSocket 双向字节流透传（走 /ws-echo，握手 + 字节回显）
	conn, err := net.DialTimeout("tcp", strings.TrimPrefix(ts.URL, "http://"), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	key := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
	_, _ = fmt.Fprintf(conn, "GET /harness-ui/sess_ui_a/ws-echo HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", strings.TrimPrefix(ts.URL, "http://"), jwt, key)
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		t.Fatalf("WS 握手应 101，实际 %q err=%v", statusLine, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("读 WS 响应头失败: %v", err)
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	payload := "hello-websocket-through-proxy"
	_, _ = conn.Write([]byte(payload))
	gotBuf := make([]byte, len(payload))
	if _, err := io.ReadFull(br, gotBuf); err != nil || string(gotBuf) != payload {
		t.Fatalf("WS 字节回显不一致: got=%q err=%v", string(gotBuf), err)
	}

	// 6) 管理端 Exec 接口与 preset
	code, body, _ = rawReq(t, noRedir, http.MethodPost, ts.URL+"/api/platform/sessions/sess_ui_a/dsh-exec", "Bearer "+jwt, map[string]any{"cmd": "ls -la /workspace"})
	if code != http.StatusOK || !strings.Contains(body, `"RAN:ls -la /workspace"`) {
		t.Fatalf("Exec 接口异常: %d %s", code, body)
	}
	code, body, _ = rawReq(t, noRedir, http.MethodPost, ts.URL+"/api/platform/sessions/sess_ui_a/dsh-exec", "Bearer "+jwt, map[string]any{"preset": "workspace"})
	if code != http.StatusOK || !strings.Contains(body, "RAN:") {
		t.Fatalf("Exec preset 异常: %d %s", code, body)
	}

	// 7) 停止会话不可再开聊天界面或执行命令
	_, err = st.UpdatePlatformSessionFields(ctx, "sess_ui_a", map[string]any{"status": state.PlatformSessionStopped})
	if err != nil {
		t.Fatal(err)
	}
	code, body, _ = rawReq(t, noRedir, http.MethodPost, ts.URL+"/api/platform/sessions/sess_ui_a/dsh-ticket", "Bearer "+jwt, nil)
	if code != http.StatusConflict {
		t.Fatalf("已停止会话申请 ticket 应 409，实际 %d %s", code, body)
	}

	// 验证票据签名篡改无效
	m := srv.getDSHProxyManager()
	tk, _ := m.makeTicket("sess_ui_b")
	if !m.verifyTicket(tk, "sess_ui_b") || m.verifyTicket(tk, "sess_ui_other") || m.verifyTicket(tk+"x", "sess_ui_b") {
		t.Fatal("ticket HMAC 绑定 session_id 校验失效")
	}
}

type multiFakeProvider struct {
	platformsandbox.SandboxProvider
	byID map[string]*fakeDSHProvider
}

func (p *multiFakeProvider) Name() string { return "opensandbox" }
func (p *multiFakeProvider) Status(ctx context.Context, id string) (platformsandbox.SandboxStatus, error) {
	return p.byID[id].Status(ctx, id)
}
func (p *multiFakeProvider) Exec(ctx context.Context, id string, cmd []string) (platformsandbox.ExecResult, error) {
	return p.byID[id].Exec(ctx, id, cmd)
}
func (p *multiFakeProvider) PortEndpoint(ctx context.Context, id string, port int) (string, error) {
	return p.byID[id].PortEndpoint(ctx, id, port)
}

func rawReq(t *testing.T, client *http.Client, method, rawURL, auth string, bodyObj any) (int, string, http.Header) {
	t.Helper()
	var rd io.Reader
	if bodyObj != nil {
		b, _ := json.Marshal(bodyObj)
		rd = strings.NewReader(string(b))
	}
	req, err := http.NewRequest(method, rawURL, rd)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(auth, "Bearer ") {
		req.Header.Set("Authorization", auth)
	} else if auth != "" {
		req.Header.Set("Cookie", auth)
	}
	if bodyObj != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}
