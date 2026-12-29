package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"good-review-master/logutil"
	platformadmin "good-review-master/platform/adminapi"
	platformbackend "good-review-master/platform/backend"
	platformsandbox "good-review-master/platform/sandbox"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
)

const (
	dshBackendHostPort = "127.0.0.1:3080"
	dshTicketTTL       = 5 * time.Minute
	dshUICookieMaxAge  = 86400
)

var (
	dshBaseTagRe   = regexp.MustCompile(`(?i)<base\b[^>]*>`)
	dshHeadTagRe   = regexp.MustCompile(`(?i)<head\b[^>]*>`)
	dshSessionIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
)

// dshUIState 单个平台会话对应的沙箱 DSH Web 代理状态（服务端 Cookie Jar + 端点缓存）。
// Cookie 不落在浏览器里，避免多个沙箱标签页之间同 authority Cookie 互相覆盖。
type dshUIState struct {
	mu             sync.Mutex
	endpoint       string
	endpointAt     time.Time
	token          string
	cookies        map[string]string
	jarReady       bool
	sandboxOK      bool
	sandboxOKMsg   string
	sandboxStateAt time.Time
}

func (st *dshUIState) jarHeaderLocked() string {
	if len(st.cookies) == 0 {
		return ""
	}
	keys := make([]string, 0, len(st.cookies))
	for k := range st.cookies {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+st.cookies[k])
	}
	return strings.Join(parts, "; ")
}

func (st *dshUIState) mergeCookiesLocked(setCookies []string) {
	if st.cookies == nil {
		st.cookies = make(map[string]string)
	}
	for _, line := range setCookies {
		pair := strings.TrimSpace(strings.SplitN(line, ";", 2)[0])
		name, val, ok := strings.Cut(pair, "=")
		if !ok || name == "" {
			continue
		}
		if val == "" {
			delete(st.cookies, name)
		} else {
			st.cookies[name] = val
		}
	}
}

type dshProxyManager struct {
	s         *Server
	secretFn  func() string
	transport *http.Transport
	client    *http.Client

	mu     sync.Mutex
	states map[string]*dshUIState
}

func (s *Server) getDSHProxyManager() *dshProxyManager {
	s.dshMgrOnce.Do(func() {
		tr := &http.Transport{
			Proxy:              nil, // 本机 OpenSandbox ingress 回环直连，绝不走系统代理
			DisableCompression: true,
			DialContext: (&net.Dialer{
				Timeout:   10 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			MaxIdleConns:        256,
			MaxIdleConnsPerHost: 64,
			IdleConnTimeout:     90 * time.Second,
			ForceAttemptHTTP2:   false,
		}
		m := &dshProxyManager{
			s:         s,
			secretFn:  func() string { return s.cfg().JWTSecret },
			transport: tr,
			client: &http.Client{
				Transport: tr,
				CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
					return http.ErrUseLastResponse
				},
			},
			states: make(map[string]*dshUIState),
		}
		s.dshMgr = m
	})
	return s.dshMgr
}

func (m *dshProxyManager) stateFor(sessionID string) *dshUIState {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.states[sessionID]
	if st == nil {
		st = &dshUIState{cookies: make(map[string]string)}
		m.states[sessionID] = st
	}
	return st
}

func (m *dshProxyManager) invalidateEndpoint(st *dshUIState) {
	st.mu.Lock()
	st.endpoint = ""
	st.endpointAt = time.Time{}
	st.mu.Unlock()
}

// signHMAC 以平台 JWTSecret 为密钥对 msg 计算 HMAC-SHA256（hex）。
func (m *dshProxyManager) signHMAC(msg string) string {
	mac := hmac.New(sha256.New, []byte(m.secretFn()))
	_, _ = mac.Write([]byte(msg))
	return hex.EncodeToString(mac.Sum(nil))
}

func (m *dshProxyManager) makeTicket(sessionID string) (string, time.Time) {
	exp := time.Now().Add(dshTicketTTL).Unix()
	msg := fmt.Sprintf("ticket|%d|%s", exp, sessionID)
	return fmt.Sprintf("%d.%s", exp, m.signHMAC(msg)), time.Unix(exp, 0)
}

func (m *dshProxyManager) verifyTicket(ticket, sessionID string) bool {
	return m.verifyExpSigned(ticket, "ticket", sessionID)
}

func (m *dshProxyManager) cookieName(sessionID string) string {
	sum := sha256.Sum256([]byte(sessionID))
	return "dsh_ui_" + hex.EncodeToString(sum[:])[:12]
}

func (m *dshProxyManager) makeCookieValue(sessionID string) string {
	exp := time.Now().Add(time.Duration(dshUICookieMaxAge) * time.Second).Unix()
	msg := fmt.Sprintf("cookie|%d|%s", exp, sessionID)
	return fmt.Sprintf("%d.%s", exp, m.signHMAC(msg))
}

func (m *dshProxyManager) verifyCookieValue(val, sessionID string) bool {
	return m.verifyExpSigned(val, "cookie", sessionID)
}

func (m *dshProxyManager) verifyExpSigned(val, prefix, sessionID string) bool {
	dot := strings.LastIndexByte(val, '.')
	if dot <= 0 || dot == len(val)-1 {
		return false
	}
	exp, err := strconv.ParseInt(val[:dot], 10, 64)
	if err != nil || time.Now().Unix() >= exp {
		return false
	}
	want := m.signHMAC(fmt.Sprintf("%s|%d|%s", prefix, exp, sessionID))
	return hmac.Equal([]byte(want), []byte(val[dot+1:]))
}

func (m *dshProxyManager) resolveEndpoint(ctx context.Context, be platformbackend.Backend, port int, st *dshUIState, sandboxID string) (string, error) {
	st.mu.Lock()
	if st.endpoint != "" && time.Since(st.endpointAt) < 20*time.Second {
		u := st.endpoint
		st.mu.Unlock()
		return u, nil
	}
	st.mu.Unlock()

	u, err := be.WebEndpoint(ctx, sandboxID, port)
	if err != nil {
		return "", err
	}
	st.mu.Lock()
	st.endpoint = u
	st.endpointAt = time.Now()
	st.mu.Unlock()
	return u, nil
}

// fetchLaunchToken 通过 Backend.WebUI() 获取本次 harness 进程启动时打印的 Web 登录 token（带会话内缓存）。
func (m *dshProxyManager) fetchLaunchToken(ctx context.Context, webUI platformbackend.WebUIAccessor, provider platformsandbox.SandboxProvider, sandboxID string, force bool, st *dshUIState) (string, error) {
	st.mu.Lock()
	if st.token != "" && !force {
		tok := st.token
		st.mu.Unlock()
		return tok, nil
	}
	st.mu.Unlock()

	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	tok, err := webUI.FetchLaunchToken(cctx, provider, sandboxID)
	if err != nil {
		return "", err
	}
	st.mu.Lock()
	st.token = tok
	st.mu.Unlock()
	return tok, nil
}

// bootstrapBrowserCookie 用启动 token 换取 DSH 浏览器会话 Cookie，写入服务端 Jar。
func (m *dshProxyManager) bootstrapBrowserCookie(ctx context.Context, webUI platformbackend.WebUIAccessor, provider platformsandbox.SandboxProvider, sandboxID string, st *dshUIState, forceToken bool) error {
	token, err := m.fetchLaunchToken(ctx, webUI, provider, sandboxID, forceToken, st)
	if err != nil {
		return err
	}
	endpoint := st.endpointSnapshot()
	if endpoint == "" {
		return fmt.Errorf("沙箱 Web 端点未就绪")
	}
	u := endpoint + "/?token=" + url.QueryEscape(token)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Host = dshBackendHostPort
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/130.0.0.0 Safari/537.36")
	resp, err := m.client.Do(req)
	if err != nil {
		m.invalidateEndpoint(st)
		return fmt.Errorf("连接沙箱 DSH Web 失败: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))

	st.mu.Lock()
	st.cookies = make(map[string]string)
	st.mergeCookiesLocked(resp.Header.Values("Set-Cookie"))
	hasCookie := len(st.cookies) > 0
	if hasCookie {
		st.jarReady = true
	}
	st.mu.Unlock()

	if !hasCookie || (resp.StatusCode != http.StatusSeeOther && resp.StatusCode != http.StatusOK) {
		return fmt.Errorf("DSH 启动 token 换票失败（HTTP %d）", resp.StatusCode)
	}
	return nil
}

func (st *dshUIState) endpointSnapshot() string {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.endpoint
}

// roundTripper 在每次请求前注入服务端 Cookie Jar，统一把 Host/Origin 对齐到 127.0.0.1:3080
// （回环 Host 直接通过 DSH browser-trust fence，且 Cookie authority 一致），并处理 401 自愈。
type dshRoundTripper struct {
	mgr       *dshProxyManager
	st        *dshUIState
	provider  platformsandbox.SandboxProvider
	webUI     platformbackend.WebUIAccessor
	sandboxID string
	base      http.RoundTripper
}

func (rt *dshRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return rt.roundTrip(req, false)
}

func (rt *dshRoundTripper) roundTrip(req *http.Request, retried bool) (*http.Response, error) {
	ctx := req.Context()
	st := rt.st

	st.mu.Lock()
	jarReady := st.jarReady
	st.mu.Unlock()
	if !jarReady {
		if err := rt.mgr.bootstrapBrowserCookie(ctx, rt.webUI, rt.provider, rt.sandboxID, st, false); err != nil {
			return nil, err
		}
	}

	st.mu.Lock()
	cookieHdr := st.jarHeaderLocked()
	token := st.token
	st.mu.Unlock()

	r2 := *req
	r2.Header = req.Header.Clone()
	r2.Host = dshBackendHostPort
	if cookieHdr != "" {
		r2.Header.Set("Cookie", cookieHdr)
	} else {
		r2.Header.Del("Cookie")
	}
	if r2.Header.Get("Origin") != "" {
		r2.Header.Set("Origin", "http://"+dshBackendHostPort)
	}
	if r2.Header.Get("Referer") != "" {
		r2.Header.Set("Referer", "http://"+dshBackendHostPort+"/")
	}
	r2.Header.Del("Sec-Fetch-Site")
	r2.Header.Del("Accept-Encoding") // 强制上游返回未压缩内容，保证 HTML <base> 重写安全
	// /connect 换票需要启动 token：浏览器若不带 token 则由控制面补齐（不重复追加）。
	if strings.HasSuffix(r2.URL.Path, "/connect") && token != "" {
		q := r2.URL.Query()
		if !q.Has("token") {
			q.Set("token", token)
			r2.URL.RawQuery = q.Encode()
		}
	}

	resp, err := rt.base.RoundTrip(&r2)
	if err != nil {
		rt.mgr.invalidateEndpoint(st)
		return nil, err
	}

	// 将上游新 Cookie 收进服务端 Jar，并剥掉下发给浏览器的 Set-Cookie（Cookie 统一在服务端隔离）。
	setCookies := resp.Header.Values("Set-Cookie")
	if len(setCookies) > 0 {
		st.mu.Lock()
		st.mergeCookiesLocked(setCookies)
		st.mu.Unlock()
		resp.Header.Del("Set-Cookie")
	}

	// 浏览器会话 Cookie 过期/被顶掉时，GET 类请求自动重新换票重试一次。
	if resp.StatusCode == http.StatusUnauthorized && !retried && req.Method == http.MethodGet {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		st.mu.Lock()
		st.jarReady = false
		st.cookies = make(map[string]string)
		st.mu.Unlock()
		return rt.roundTrip(req, true)
	}
	return resp, nil
}

// IssueChatTicket 实现 platformapi.ChatTicketIssuerAPI：为指定会话签发短期聊天入口 URL。
func (m *dshProxyManager) IssueChatTicket(ctx context.Context, sessionID string) (string, int64, error) {
	stStore := m.s.platformStoreRef()
	if stStore == nil {
		return "", 0, errors.New("平台存储未初始化")
	}
	sess, ok, err := stStore.GetPlatformSession(ctx, sessionID)
	if err != nil {
		return "", 0, err
	}
	if !ok {
		return "", 0, errors.New("会话不存在")
	}
	if _, err := m.ensureRunnableSandbox(ctx, stStore, sess); err != nil {
		return "", 0, err
	}
	ticket, expAt := m.makeTicket(sess.ID)
	return "/harness-ui/" + url.PathEscape(sess.ID) + "/?ticket=" + url.QueryEscape(ticket), expAt.Unix(), nil
}

func (m *dshProxyManager) registerAdminRoutes(group *gin.RouterGroup) {
	group.POST("/sessions/:id/dsh-ticket", func(c *gin.Context) {
		stStore := m.s.platformStoreRef()
		if stStore == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "平台存储未初始化"})
			return
		}
		sess, ok, err := stStore.GetPlatformSession(c.Request.Context(), c.Param("id"))
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if !ok || !platformadmin.AccessScopeOf(c).AllowsSession(sess.TenantID, sess.AppID) {
			c.JSON(http.StatusNotFound, gin.H{"error": "会话不存在"})
			return
		}
		u, expUnix, err := m.IssueChatTicket(c.Request.Context(), sess.ID)
		if err != nil {
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"url": u, "expires_at": expUnix, "session_id": sess.ID})
	})

	group.POST("/sessions/:id/dsh-exec", func(c *gin.Context) {
		stStore := m.s.platformStoreRef()
		if stStore == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "平台存储未初始化"})
			return
		}
		sess, ok, err := stStore.GetPlatformSession(c.Request.Context(), c.Param("id"))
		if err != nil || !ok || !platformadmin.AccessScopeOf(c).AllowsSession(sess.TenantID, sess.AppID) {
			c.JSON(http.StatusNotFound, gin.H{"error": "会话不存在"})
			return
		}
		var body struct {
			Cmd    string `json:"cmd"`
			Preset string `json:"preset"`
		}
		_ = c.ShouldBindJSON(&body)
		cmd := strings.TrimSpace(body.Cmd)
		if cmd == "" {
			switch body.Preset {
			case "dsh_log":
				cmd = "tail -n 120 /tmp/harness-dsh.log 2>/dev/null || echo '(no /tmp/harness-dsh.log)'"
			case "sessions":
				cmd = "find /opt/dsh-home/sessions -maxdepth 3 -type f 2>/dev/null | head -60"
			case "workspace":
				cmd = "ls -la /workspace 2>/dev/null"
			case "ps":
				// 镜像基于 node:24-bookworm-slim，未安装 procps（无 ps 命令），缺失时回退读 /proc。
				cmd = "if command -v ps >/dev/null 2>&1; then ps aux 2>/dev/null | head -25; else for d in /proc/[0-9]*; do printf '%s ' \"${d#/proc/}\"; tr '\\0' ' ' < \"$d/cmdline\" 2>/dev/null; echo; done | head -30; fi"
			}
		}
		if cmd == "" || len(cmd) > 2000 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "命令不能为空且长度不超过 2000 字符"})
			return
		}
		sandboxID, err := m.ensureRunnableSandbox(c.Request.Context(), stStore, sess)
		if err != nil {
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
			return
		}
		be := m.s.getPlatformBackend(stStore)
		if be == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "平台 Harness Backend 未初始化"})
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 45*time.Second)
		defer cancel()
		start := time.Now()
		res, err := be.Exec(ctx, sandboxID, []string{"bash", "-lc", cmd})
		durMs := time.Since(start).Milliseconds()
		if err != nil {
			c.JSON(http.StatusOK, gin.H{
				"exit_code":   res.ExitCode,
				"stdout":      res.Stdout,
				"stderr":      strings.TrimSpace(res.Stderr + "\n" + err.Error()),
				"duration_ms": durMs,
			})
			return
		}
		const maxOut = 128 * 1024
		truncated := false
		if len(res.Stdout) > maxOut {
			res.Stdout = res.Stdout[len(res.Stdout)-maxOut:]
			truncated = true
		}
		if len(res.Stderr) > maxOut {
			res.Stderr = res.Stderr[:maxOut]
			truncated = true
		}
		c.JSON(http.StatusOK, gin.H{
			"exit_code":   res.ExitCode,
			"stdout":      res.Stdout,
			"stderr":      res.Stderr,
			"duration_ms": durMs,
			"truncated":   truncated,
		})
	})
}

// ensureRunnableSandbox 校验会话状态并确认 OpenSandbox 沙箱当前确实处于 running（8s 内缓存结果防高频查询）。
func (m *dshProxyManager) ensureRunnableSandbox(ctx context.Context, stStore *state.Store, sess state.PlatformSession) (string, error) {
	if sess.Status == state.PlatformSessionStopped || sess.Status == state.PlatformSessionFailed {
		return "", fmt.Errorf("会话已处于终态（%s），实时聊天界面不可用；历史记录请在详情或数据库查看", sess.Status)
	}
	sandboxID := sess.SandboxID
	if inst, ok, err := stStore.GetActivePlatformSandboxForSession(ctx, sess.ID); err == nil && ok && inst.ProviderRef != "" {
		sandboxID = inst.ProviderRef
	}
	if sandboxID == "" {
		return "", fmt.Errorf("会话尚未分配沙箱实例")
	}

	uiSt := m.stateFor(sess.ID)
	uiSt.mu.Lock()
	if time.Since(uiSt.sandboxStateAt) < 8*time.Second {
		okCached, msgCached := uiSt.sandboxOK, uiSt.sandboxOKMsg
		uiSt.mu.Unlock()
		if okCached {
			return sandboxID, nil
		}
		return "", fmt.Errorf("%s", msgCached)
	}
	uiSt.mu.Unlock()

	be := m.s.getPlatformBackend(stStore)
	if be == nil {
		return "", fmt.Errorf("平台 Harness Backend 未初始化")
	}
	st, err := be.Status(ctx, sandboxID)
	okState, msg := false, ""
	if err != nil {
		msg = fmt.Sprintf("查询沙箱状态失败（可能已被回收）: %v", err)
	} else if st.State != "running" {
		msg = fmt.Sprintf("沙箱当前状态为 %s（非 running），可能已过 TTL 回收或正在启动，请稍后重试", st.State)
	} else {
		okState = true
	}
	uiSt.mu.Lock()
	uiSt.sandboxOK, uiSt.sandboxOKMsg, uiSt.sandboxStateAt = okState, msg, time.Now()
	uiSt.mu.Unlock()
	if !okState {
		return "", fmt.Errorf("%s", msg)
	}
	return sandboxID, nil
}

func (m *dshProxyManager) registerProxyRoutes(engine *gin.Engine) {
	engine.Any("/harness-ui/:session_id", m.handleProxyHTTP)
	engine.Any("/harness-ui/:session_id/*subPath", m.handleProxyHTTP)
}

func (m *dshProxyManager) handleProxyHTTP(c *gin.Context) {
	// 清除 http.Server 的 15s Read/WriteTimeout，否则 WebSocket 与长 SSE 连接会被定期掐断。
	rc := http.NewResponseController(c.Writer)
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})

	sid := c.Param("session_id")
	subPath := c.Param("subPath")
	if subPath == "" {
		subPath = "/"
	}
	// 无尾斜杠访问根路径时跳转到 /harness-ui/<id>/，保证 DSH 相对资源/baseURI 解析正确。
	if c.FullPath() == "/harness-ui/:session_id" {
		if c.Query("ticket") != "" {
			// 交给下面统一走票据换 Cookie 逻辑，跳转目标固定带尾斜杠。
			subPath = "/"
		} else {
			q := c.Request.URL.Query()
			target := "/harness-ui/" + url.PathEscape(sid) + "/"
			if enc := q.Encode(); enc != "" {
				target += "?" + enc
			}
			c.Redirect(http.StatusMovedPermanently, target)
			return
		}
	}
	if !dshSessionIDRe.MatchString(sid) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "非法的 session_id"})
		return
	}

	// 1) 鉴权：支持 ticket 参数（换 HttpOnly 会话 Cookie 后 303 去掉 ticket）、会话 Cookie、或 Bearer JWT。
	cookieName := m.cookieName(sid)
	if tk := c.Query("ticket"); tk != "" {
		if !m.verifyTicket(tk, sid) {
			m.writeProxyAuthError(c, "聊天入口票据无效或已过期，请回到管理台重新点击「进入聊天」")
			return
		}
		c.SetCookie(cookieName, m.makeCookieValue(sid), dshUICookieMaxAge, "/harness-ui/"+sid, "", false, true)
		q := c.Request.URL.Query()
		q.Del("ticket")
		target := "/harness-ui/" + url.PathEscape(sid) + subPath
		if enc := q.Encode(); enc != "" {
			target += "?" + enc
		}
		c.Redirect(http.StatusSeeOther, target)
		return
	}
	if cv, err := c.Cookie(cookieName); err == nil && m.verifyCookieValue(cv, sid) {
		// cookie 鉴权通过
	} else {
		tok := strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ")
		if _, err := ParseJWT(tok, m.secretFn()); err != nil {
			m.writeProxyAuthError(c, "未登录或聊天会话凭证已过期，请从云 Harness 管理台进入")
			return
		}
	}

	// 2) 解析会话与运行中的沙箱。
	stStore := m.s.platformStoreRef()
	if stStore == nil {
		m.writeProxyUnavailable(c, "平台存储未初始化", 503, false)
		return
	}
	sess, ok, err := stStore.GetPlatformSession(c.Request.Context(), sid)
	if err != nil || !ok {
		m.writeProxyUnavailable(c, "会话不存在", 404, false)
		return
	}
	sandboxID, err := m.ensureRunnableSandbox(c.Request.Context(), stStore, sess)
	if err != nil {
		m.writeProxyUnavailable(c, err.Error(), 409, true)
		return
	}
	be := m.s.getPlatformBackend(stStore)
	if be == nil || !be.Capabilities().WebUI {
		name := ""
		if be != nil {
			name = be.Name()
		}
		m.writeProxyUnavailable(c, fmt.Sprintf("当前平台后端（%s）不支持沙箱内 DSH 网页代理", name), 501, false)
		return
	}
	webUI := be.WebUI()
	if webUI == nil {
		m.writeProxyUnavailable(c, "当前平台后端未提供 WebUI 访问实现", 501, false)
		return
	}

	// 3) 构建反代（Director 剥离 /harness-ui/<sid> 前缀；Transport 注入服务端 Cookie；ModifyResponse 固定 <base href>）。
	uiState := m.stateFor(sid)
	baseURLStr, err := m.resolveEndpoint(c.Request.Context(), be, webUI.Port(), uiState, sandboxID)
	if err != nil {
		m.writeProxyUnavailable(c, "获取沙箱 DSH 端口代理失败: "+err.Error(), 503, true)
		return
	}
	target, err := url.Parse(baseURLStr)
	if err != nil {
		m.writeProxyUnavailable(c, "沙箱代理地址非法: "+err.Error(), 502, false)
		return
	}

	prefix := "/harness-ui/" + sid + "/"
	proxy := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = target.Scheme
			req.URL.Host = target.Host
			joined := strings.TrimRight(target.Path, "/") + "/" + strings.TrimLeft(subPath, "/")
			req.URL.Path = joined
			req.URL.RawPath = ""
			// 不能无条件 q.Encode()：DSH 插件合并地址 /plugins/??a,b&rev=... 把模块列表放在原始 query 里，
			// 编码 ? 或逗号会导致 DSH 返回 404。仅当带 ticket 时按原始 & 段移除 ticket，其余原样透传。
			if strings.Contains(req.URL.RawQuery, "ticket=") {
				parts := strings.Split(req.URL.RawQuery, "&")
				kept := parts[:0]
				for _, p := range parts {
					if strings.HasPrefix(p, "ticket=") {
						continue
					}
					kept = append(kept, p)
				}
				req.URL.RawQuery = strings.Join(kept, "&")
			}
			req.Host = dshBackendHostPort
		},
		Transport: &dshRoundTripper{
			mgr: m, st: uiState, provider: be, webUI: webUI, sandboxID: sandboxID, base: m.transport,
		},
		ModifyResponse: func(resp *http.Response) error {
			if loc := resp.Header.Get("Location"); strings.HasPrefix(loc, "/") && !strings.HasPrefix(loc, "/harness-ui/") {
				resp.Header.Set("Location", "/harness-ui/"+sid+loc)
			}
			// 管理台同源 iframe 嵌入：去掉 X-Frame-Options 与可能含硬编码 origin 的 CSP。
			resp.Header.Del("X-Frame-Options")
			resp.Header.Del("Content-Security-Policy")

			ct := resp.Header.Get("Content-Type")
			encoding := strings.TrimSpace(resp.Header.Get("Content-Encoding"))
			if strings.Contains(strings.ToLower(ct), "text/html") && encoding == "" && resp.Body != nil {
				raw, rErr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
				_ = resp.Body.Close()
				if rErr != nil {
					return rErr
				}
				bodyStr := string(raw)
				baseTag := `<base href="` + prefix + `">`
				if dshBaseTagRe.MatchString(bodyStr) {
					bodyStr = dshBaseTagRe.ReplaceAllString(bodyStr, baseTag)
				} else if loc := dshHeadTagRe.FindStringIndex(bodyStr); loc != nil {
					bodyStr = bodyStr[:loc[1]] + baseTag + bodyStr[loc[1]:]
				}
				bodyStr = strings.ReplaceAll(bodyStr, "http://"+dshBackendHostPort, strings.TrimRight(prefix, "/"))
				resp.Body = io.NopCloser(bytes.NewReader([]byte(bodyStr)))
				resp.ContentLength = int64(len(bodyStr))
				resp.Header.Set("Content-Length", strconv.Itoa(len(bodyStr)))
				resp.Header.Del("ETag")
				resp.Header.Del("Last-Modified")
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, pErr error) {
			logutil.Warn("沙箱 DSH Web 代理请求失败", "session_id", sid, "path", r.URL.Path, "err", pErr)
			m.invalidateEndpoint(uiState)
			// WebSocket 升级后响应头可能已发出，此时只能关闭连接。
			if ww, ok := w.(interface{ Written() bool }); ok && ww.Written() {
				return
			}
			http.Error(w, "Bad Gateway: 沙箱 DSH Web 连接失败（可能正在重启或已停止）", http.StatusBadGateway)
		},
		FlushInterval: -1,
	}
	proxy.ServeHTTP(c.Writer, c.Request)
}

func (m *dshProxyManager) writeProxyAuthError(c *gin.Context, msg string) {
	wantsHTML := strings.Contains(c.GetHeader("Accept"), "text/html") || c.GetHeader("Sec-Fetch-Dest") == "iframe" || c.GetHeader("Sec-Fetch-Dest") == "document"
	if wantsHTML {
		body := fmt.Sprintf(`<!doctype html><html lang="zh-CN"><meta charset="utf-8"><body style="font-family:sans-serif;padding:40px;color:#1f2937"><h3>无法打开 Harness 聊天界面</h3><p>%s</p><p><a href="/platform-console/">返回云 Harness 管理台</a></p></body></html>`, html.EscapeString(msg))
		c.Header("Cache-Control", "no-store")
		c.Data(http.StatusUnauthorized, "text/html; charset=utf-8", []byte(body))
		return
	}
	c.JSON(http.StatusUnauthorized, gin.H{"error": msg})
}

func (m *dshProxyManager) writeProxyUnavailable(c *gin.Context, msg string, code int, retry bool) {
	wantsHTML := strings.Contains(c.GetHeader("Accept"), "text/html") || c.GetHeader("Sec-Fetch-Dest") == "iframe" || c.GetHeader("Sec-Fetch-Dest") == "document"
	if wantsHTML {
		meta := ""
		if retry {
			meta = `<meta http-equiv="refresh" content="3">`
		}
		body := fmt.Sprintf(`<!doctype html><html lang="zh-CN"><head><meta charset="utf-8">%s<title>沙箱状态</title></head><body style="font-family:sans-serif;padding:32px;color:#334155;background:#f8fafc"><h3>沙箱 DSH 尚未就绪或不可访问</h3><p>%s</p><p style="color:#64748b;font-size:13px">%s</p><p><button onclick="location.reload()" style="padding:6px 14px">立即刷新</button></p></body></html>`, meta, html.EscapeString(msg), map[bool]string{true: "页面每 3 秒自动重试，沙箱就绪后会自动进入聊天界面。", false: ""}[retry])
		c.Header("Cache-Control", "no-store")
		c.Data(code, "text/html; charset=utf-8", []byte(body))
		return
	}
	c.JSON(code, gin.H{"error": msg})
}

func (s *Server) registerPlatformDSHAdminRoutes(group *gin.RouterGroup) {
	m := s.getDSHProxyManager()
	m.registerAdminRoutes(group)
}

func (s *Server) registerPlatformDSHProxyRoutes(engine *gin.Engine) {
	m := s.getDSHProxyManager()
	m.registerProxyRoutes(engine)
}
