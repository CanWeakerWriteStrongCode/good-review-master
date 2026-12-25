package knowledge

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"good-review-master/logutil"
	"good-review-master/mcpserver"
	"good-review-master/secretbox"
	"good-review-master/state"
	"good-review-master/telemetry"
)

// Git Smart HTTP 凭证代理（路径 2：Scoped Credentials Proxy）。
//
// harness 沙箱内的 git 直接以代理地址为 remote：
//
//	http://<scope>:<短期代理令牌>@<go-host>/gitproxy/repo
//
// 代理只放行 git smart HTTP 的四个端点（info/refs、git-upload-pack、git-receive-pack），
// 按令牌里的 scope 解析项目、解密真实仓库凭据，再流式转发到上游：
//   - https/http 上游：流式转发并注入 Authorization（客户端令牌绝不透传给上游）；
//   - ssh / 本机路径上游：由 Go 起 git-upload-pack / git-receive-pack 子进程桥接 stdin/stdout
//     （SSH 私钥只在 Go 端临时文件里存在，用完即删）。
//
// receive-pack 在转发前解析 pkt-line 命令列表，执行推送策略（仅 refs/heads/*、禁止删除分支、
// 禁止直推受保护分支），并记录审计日志。真实凭据从头到尾不出 Go 进程。

const (
	gitProxyTokenTTL       = 24 * time.Hour
	gitProxyPathPrefix     = "/gitproxy/repo/"
	gitProxyMaxCommandList = 512 << 10
	gitProxyMaxCommands    = 2000
	gitProxyMaxAdvertise   = 32 << 20
)

var (
	gitProxySCPRe   = regexp.MustCompile(`^[A-Za-z0-9._-]+@[A-Za-z0-9.-]+:[^\s]+$`)
	gitProxyDriveRe = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
	zeroGitOID      = strings.Repeat("0", 40)
)

// GitProxyRepoURL 代理 remote 信息（含短期令牌；只回给插件用于配置本地 git remote，不回给模型）。
type GitProxyRepoURL struct {
	URL       string `json:"url"`
	ExpiresAt int64  `json:"expires_at"`
	Branch    string `json:"branch,omitempty"`
}

type gitRefCommand struct {
	OldOID string
	NewOID string
	Ref    string
}

// ---------- 代理令牌 ----------

func (s *Service) gitProxyKey() []byte {
	sum := sha256.Sum256([]byte("good-review-gitproxy-token|" + s.credentialPassphrase()))
	return sum[:]
}

func (s *Service) signGitProxyToken(scope, projectID string, exp int64) string {
	mac := hmac.New(sha256.New, s.gitProxyKey())
	_, _ = mac.Write([]byte(scope + "|" + projectID + "|" + strconv.FormatInt(exp, 10)))
	return hex.EncodeToString(mac.Sum(nil))
}

// ProxyURLForScope 为 scope 所属项目生成带短期令牌的 git 代理 remote 地址。
// proxyBase 形如 http://host:port（由调用方按请求 Host / 反向代理头拼出）。
func (s *Service) ProxyURLForScope(scope mcpserver.KnowledgeScope, proxyBase string) (*GitProxyRepoURL, error) {
	resolved, err := s.Resolve(scope)
	if err != nil {
		return nil, err
	}
	project, ok, err := s.store.GetProject(resolved.ProjectID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("项目不存在")
	}
	kc := project.KnowledgeConfig()
	if strings.TrimSpace(kc.RepoURL) == "" {
		return nil, errors.New("当前项目未配置代码仓库（repo_url）；请在项目配置的知识来源里开启并填写代码仓库")
	}
	base, err := url.Parse(strings.TrimSpace(proxyBase))
	if err != nil || base.Scheme == "" || base.Host == "" {
		return nil, errors.New("无法确定 git 代理地址（缺少 host）")
	}
	exp := time.Now().Add(gitProxyTokenTTL).Unix()
	tok := strconv.FormatInt(exp, 10) + "." + s.signGitProxyToken(scope.Scope, resolved.ProjectID, exp)
	u := *base
	u.User = url.UserPassword(scope.Scope, tok)
	u.Path = "/gitproxy/repo"
	u.RawQuery = ""
	u.Fragment = ""
	return &GitProxyRepoURL{URL: u.String(), ExpiresAt: exp, Branch: strings.TrimSpace(kc.RepoRef)}, nil
}

// ---------- HTTP 入口 ----------

// ServeGitProxy 处理 /gitproxy/repo/* 下的 git smart HTTP 请求。
func (s *Service) ServeGitProxy(w http.ResponseWriter, r *http.Request) {
	// git 拉取/推送可能持续数十秒以上：清掉 http.Server 默认读写超时，避免大仓库被截断。
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})

	scopeStr, token, ok := r.BasicAuth()
	if !ok || strings.TrimSpace(scopeStr) == "" || strings.TrimSpace(token) == "" {
		w.Header().Set("WWW-Authenticate", `Basic realm="good-review-git"`)
		http.Error(w, "需要 git 代理令牌（请调用 pull_project_code 配置 remote）", http.StatusUnauthorized)
		return
	}
	scopeStr = strings.TrimSpace(scopeStr)
	var kc state.ProjectKnowledgeConfig
	auditProjectID := ""
	auditMeta := gitAuditMeta{}

	if IsPlatformGitScope(scopeStr) {
		// 平台会话/知识源令牌：HMAC 绑定 scope + sourceID + exp，与项目 scope 令牌域隔离。
		target, tErr := s.resolvePlatformGitTarget(r.Context(), scopeStr)
		if tErr != nil {
			http.Error(w, "平台代理身份校验失败："+tErr.Error(), http.StatusUnauthorized)
			return
		}
		exp, sig, err := parseExpToken(token)
		if err != nil || time.Now().Unix() > exp {
			http.Error(w, "代理令牌已过期或格式错误", http.StatusUnauthorized)
			return
		}
		wantSig := s.signPlatformGitProxyToken(scopeStr, target.SourceID, exp)
		if !hmac.Equal([]byte(sig), []byte(wantSig)) {
			http.Error(w, "代理令牌无效（与当前会话/仓库范围不匹配）", http.StatusUnauthorized)
			return
		}
		kc = state.ProjectKnowledgeConfig{
			RepoURL: target.RepoURL, RepoRef: target.RepoRef,
			RepoCredential: target.RepoCredential, RepoProtectedBranches: target.ProtectedBranches,
		}
		auditProjectID = target.SourceID
		auditMeta = gitAuditMeta{TenantID: target.TenantID, AppID: target.AppID, SessionID: target.SessionID}
	} else {
		scope := mcpserver.KnowledgeScope{Scope: scopeStr}
		resolved, err := s.Resolve(scope)
		if err != nil {
			http.Error(w, "代理身份校验失败："+err.Error(), http.StatusUnauthorized)
			return
		}
		exp, sig, err := parseExpToken(token)
		if err != nil || time.Now().Unix() > exp {
			http.Error(w, "代理令牌已过期，请重新调用 pull_project_code 刷新 git remote", http.StatusUnauthorized)
			return
		}
		wantSig := s.signGitProxyToken(scopeStr, resolved.ProjectID, exp)
		if !hmac.Equal([]byte(sig), []byte(wantSig)) {
			http.Error(w, "代理令牌无效（与当前项目范围不匹配）", http.StatusUnauthorized)
			return
		}
		project, ok, err := s.store.GetProject(resolved.ProjectID)
		if err != nil {
			http.Error(w, "读取项目配置失败", http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Error(w, "项目不存在", http.StatusNotFound)
			return
		}
		kc = project.KnowledgeConfig()
		dec, decErr := state.DecryptProjectKnowledgeSecrets(kc, secretbox.DeriveKey(s.credentialPassphrase()))
		if decErr != nil {
			http.Error(w, "仓库凭据解密失败", http.StatusInternalServerError)
			return
		}
		kc = dec
		auditProjectID = resolved.ProjectID
	}

	if strings.TrimSpace(kc.RepoURL) == "" {
		http.Error(w, "当前项目未配置代码仓库（repo_url）", http.StatusForbidden)
		return
	}
	if err := state.ValidateRepoCredential(kc.RepoURL, kc.RepoCredential); err != nil {
		http.Error(w, "仓库配置无效："+err.Error(), http.StatusBadRequest)
		return
	}

	path := r.URL.Path
	if !strings.HasPrefix(path, gitProxyPathPrefix) {
		http.NotFound(w, r)
		return
	}
	suffix := strings.TrimPrefix(path, gitProxyPathPrefix)
	var service string
	switch {
	case suffix == "info/refs" && r.Method == http.MethodGet:
		service = r.URL.Query().Get("service")
		if service != "git-upload-pack" && service != "git-receive-pack" {
			http.Error(w, "不支持的 git 服务参数", http.StatusBadRequest)
			return
		}
	case suffix == "git-upload-pack" && r.Method == http.MethodPost:
		service = "git-upload-pack"
	case suffix == "git-receive-pack" && r.Method == http.MethodPost:
		service = "git-receive-pack"
	default:
		http.NotFound(w, r)
		return
	}

	start := time.Now()
	var refs []string
	// 推送：先解析 pkt-line 命令列表做策略校验，再转发（策略拒绝不会触碰上游）。
	if service == "git-receive-pack" && suffix == "git-receive-pack" {
		body, contentLen, cmds, caps, parseErr := parseReceivePackBody(r.Body, r.ContentLength)
		if parseErr != nil {
			http.Error(w, "解析推送请求失败："+parseErr.Error(), http.StatusBadRequest)
			return
		}
		for _, cmd := range cmds {
			refs = append(refs, cmd.Ref)
		}
		if polErr := checkPushPolicy(kc, cmds); polErr != nil {
			s.auditGitProxy(scopeStr, auditProjectID, service, suffix, refs, http.StatusForbidden, time.Since(start), polErr.Error(), auditMeta)
			writeGitPolicyError(w, service, cmds, caps, polErr.Error())
			return
		}
		r.Body = io.NopCloser(body)
		r.ContentLength = contentLen
	}

	var status int
	var opErr error
	switch {
	case strings.HasPrefix(strings.ToLower(kc.RepoURL), "http://") || strings.HasPrefix(strings.ToLower(kc.RepoURL), "https://"):
		status, opErr = s.forwardGitHTTP(w, r, kc.RepoURL, kc.RepoCredential, suffix, service)
	case isSSHRepoURL(kc.RepoURL) || isLocalRepoURL(kc.RepoURL):
		status, opErr = s.bridgeGitProcess(w, r, kc.RepoURL, kc.RepoCredential, suffix, service)
	default:
		status = http.StatusBadRequest
		if strings.HasPrefix(strings.ToLower(kc.RepoURL), "git://") {
			opErr = errors.New("git:// 协议不支持经代理访问，请改用 https:// 或 ssh:// 仓库地址")
		} else {
			opErr = errors.New("该仓库地址协议暂不支持通过代理访问（支持 https/http、ssh、git@host:path 或本机路径）")
		}
		http.Error(w, opErr.Error(), status)
	}
	errMsg := ""
	if opErr != nil {
		errMsg = opErr.Error()
	}
	s.auditGitProxy(scopeStr, auditProjectID, service, suffix, refs, status, time.Since(start), errMsg, auditMeta)
}

const (
	gitProxyAuditCapacity = 500
	gitProxyAuditMaxLimit = 200
)

// GitProxyAudit 一次 git 代理请求的审计记录（内存环形缓冲，供管理端查询最近记录）。
type GitProxyAudit struct {
	Time       int64    `json:"time"` // Unix 毫秒
	Scope      string   `json:"scope"`
	ProjectID  string   `json:"project_id"`
	Service    string   `json:"service"` // git-upload-pack / git-receive-pack
	Op         string   `json:"op"`      // info/refs / git-upload-pack / git-receive-pack
	Action     string   `json:"action"`  // fetch / push
	Status     int      `json:"status"`
	DurationMS int64    `json:"duration_ms"`
	Refs       []string `json:"refs,omitempty"`
	Error      string   `json:"error,omitempty"`
	// 平台知识源维度（平台 Git 代理请求填写；普通项目请求为空）。
	TenantID  string `json:"tenant_id,omitempty"`
	AppID     string `json:"app_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

type gitAuditMeta struct {
	TenantID  string
	AppID     string
	SessionID string
}

func (s *Service) auditGitProxy(scope, projectID, service, op string, refs []string, status int, dur time.Duration, errMsg string, metas ...gitAuditMeta) {
	errMsg = ScrubProxyLogError(errMsg)
	fields := []interface{}{
		"scope", scope,
		"project_id", projectID,
		"service", service,
		"op", op,
		"status", status,
		"ms", dur.Milliseconds(),
	}
	if len(refs) > 0 {
		fields = append(fields, "refs", strings.Join(refs, ","))
	}
	if errMsg != "" {
		fields = append(fields, "error", errMsg)
	}
	logutil.Info("gitproxy 请求", fields...)

	action := "fetch"
	if service == "git-receive-pack" {
		action = "push"
	}
	telemetry.PlatformGitProxyRequestsTotal.WithLabelValues(action, telemetry.PlatformGitResultLabel(status)).Inc()
	entry := GitProxyAudit{
		Time:       time.Now().UnixMilli(),
		Scope:      scope,
		ProjectID:  projectID,
		Service:    service,
		Op:         op,
		Action:     action,
		Status:     status,
		DurationMS: dur.Milliseconds(),
		Error:      errMsg,
	}
	if len(refs) > 0 {
		entry.Refs = append([]string(nil), refs...)
	}
	if len(metas) > 0 {
		entry.TenantID = metas[0].TenantID
		entry.AppID = metas[0].AppID
		entry.SessionID = metas[0].SessionID
	}
	s.auditMu.Lock()
	if len(s.auditRing) < gitProxyAuditCapacity {
		s.auditRing = append(s.auditRing, entry)
	} else {
		if s.auditNext >= gitProxyAuditCapacity {
			s.auditNext = 0
		}
		s.auditRing[s.auditNext] = entry
		s.auditNext = (s.auditNext + 1) % gitProxyAuditCapacity
	}
	s.auditMu.Unlock()

	s.platformGitMu.RLock()
	sink := s.auditSink
	s.platformGitMu.RUnlock()
	if sink != nil {
		sink(entry)
	}
}

// RecentGitProxyAudits 返回最近的代理审计记录（新→旧）；projectID 非空时只返回该项目的记录。
func (s *Service) RecentGitProxyAudits(projectID string, limit int) []GitProxyAudit {
	if limit <= 0 {
		limit = 50
	}
	if limit > gitProxyAuditMaxLimit {
		limit = gitProxyAuditMaxLimit
	}
	s.auditMu.Lock()
	defer s.auditMu.Unlock()
	out := make([]GitProxyAudit, 0, limit)
	n := len(s.auditRing)
	for i := 0; i < n && len(out) < limit; i++ {
		// 环形缓冲从最新一条往前遍历
		idx := (s.auditNext - 1 - i + n*2) % n
		if idx < 0 || idx >= n {
			continue
		}
		entry := s.auditRing[idx]
		if projectID != "" && entry.ProjectID != projectID {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// ---------- 推送策略 ----------

func isZeroGitOID(oid string) bool {
	if oid == "" {
		return true
	}
	for _, r := range oid {
		if r != '0' {
			return false
		}
	}
	return true
}

func checkPushPolicy(kc state.ProjectKnowledgeConfig, cmds []gitRefCommand) error {
	protected := map[string]bool{}
	for _, raw := range kc.RepoProtectedBranches {
		name := strings.TrimPrefix(strings.TrimSpace(raw), "refs/heads/")
		if name != "" {
			protected[name] = true
		}
	}
	for _, cmd := range cmds {
		if !strings.HasPrefix(cmd.Ref, "refs/heads/") {
			return fmt.Errorf("代理仅允许推送分支（refs/heads/*），拒绝 %s", cmd.Ref)
		}
		if isZeroGitOID(cmd.NewOID) {
			return fmt.Errorf("代理禁止删除远端分支 %s", strings.TrimPrefix(cmd.Ref, "refs/heads/"))
		}
		branch := strings.TrimPrefix(cmd.Ref, "refs/heads/")
		if protected[branch] {
			return fmt.Errorf("分支 %s 受保护，禁止直接推送；请推送到其他分支后走合并流程", branch)
		}
	}
	return nil
}

// writeGitPolicyError 按 git receive-pack 协议返回策略拒绝：status report 里每个 ref 标记 ng，
// 并通过 side-band 进度通道附带可读原因（git 客户端显示为 remote: error: ...）。
func writeGitPolicyError(w http.ResponseWriter, service string, cmds []gitRefCommand, caps map[string]bool, msg string) {
	reason := strings.ReplaceAll(strings.TrimSpace(msg), "\n", " ")
	var inner bytes.Buffer
	writePktLine(&inner, []byte("unpack ok\n"))
	for _, cmd := range cmds {
		writePktLine(&inner, []byte("ng "+cmd.Ref+" "+reason+"\n"))
	}
	inner.WriteString("0000")

	w.Header().Set("Content-Type", "application/x-"+service+"-result")
	w.Header().Set("Cache-Control", "no-cache, max-age=0, must-revalidate")
	w.WriteHeader(http.StatusOK)
	if caps["side-band-64k"] || caps["side-band"] {
		maxChunk := 65515
		if !caps["side-band-64k"] {
			maxChunk = 995
		}
		var outer bytes.Buffer
		writeSidebandPkt(&outer, 2, []byte("error: "+reason+"\n"), maxChunk)
		data := inner.Bytes()
		for len(data) > 0 {
			n := len(data)
			if n > maxChunk {
				n = maxChunk
			}
			writeSidebandPkt(&outer, 1, data[:n], maxChunk)
			data = data[n:]
		}
		outer.WriteString("0000")
		_, _ = w.Write(outer.Bytes())
		return
	}
	_, _ = w.Write(inner.Bytes())
}

func writePktLine(buf *bytes.Buffer, payload []byte) {
	_, _ = fmt.Fprintf(buf, "%04x", len(payload)+4)
	buf.Write(payload)
}

func writeSidebandPkt(buf *bytes.Buffer, band byte, data []byte, maxChunk int) {
	for len(data) > 0 {
		n := len(data)
		if n > maxChunk {
			n = maxChunk
		}
		chunk := data[:n]
		_, _ = fmt.Fprintf(buf, "%04x", len(chunk)+5)
		buf.WriteByte(band)
		buf.Write(chunk)
		data = data[n:]
	}
}

// ---------- receive-pack 请求解析 ----------

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// parseReceivePackBody 从请求体前缀解析 pkt-line 推送命令列表，并返回“完整请求体 + 修正后的长度”。
// 只消费命令列表部分，pack 数据不缓冲、继续流式转发。
func parseReceivePackBody(body io.Reader, contentLength int64) (io.Reader, int64, []gitRefCommand, map[string]bool, error) {
	cr := &countingReader{r: body}
	br := bufio.NewReaderSize(io.LimitReader(cr, gitProxyMaxCommandList+1), 32*1024)
	var prefix bytes.Buffer
	var cmds []gitRefCommand
	caps := map[string]bool{}
	for {
		var lenHex [4]byte
		if _, err := io.ReadFull(br, lenHex[:]); err != nil {
			return nil, 0, nil, nil, fmt.Errorf("读取 pkt-line 头失败：%w", err)
		}
		n, err := strconv.ParseInt(string(lenHex[:]), 16, 32)
		if err != nil {
			return nil, 0, nil, nil, fmt.Errorf("非法 pkt-line 长度 %q", string(lenHex[:]))
		}
		if prefix.Len()+4 > gitProxyMaxCommandList {
			return nil, 0, nil, nil, errors.New("推送命令列表过大")
		}
		prefix.Write(lenHex[:])
		if n == 0 {
			break
		}
		if n < 4 {
			return nil, 0, nil, nil, fmt.Errorf("非法 pkt-line 长度 %d", n)
		}
		payloadLen := int(n) - 4
		if prefix.Len()+payloadLen > gitProxyMaxCommandList {
			return nil, 0, nil, nil, errors.New("推送命令列表过大")
		}
		payload := make([]byte, payloadLen)
		if _, err := io.ReadFull(br, payload); err != nil {
			return nil, 0, nil, nil, fmt.Errorf("读取 pkt-line 内容失败：%w", err)
		}
		prefix.Write(payload)
		line := string(payload)
		if i := strings.IndexByte(line, 0); i >= 0 {
			// 首行 NUL 后是 capabilities（如 report-status side-band-64k agent=...）
			for _, capTok := range strings.Fields(line[i+1:]) {
				name := capTok
				if eq := strings.IndexByte(name, '='); eq >= 0 {
					name = name[:eq]
				}
				if name != "" {
					caps[name] = true
				}
			}
			line = line[:i]
		}
		line = strings.TrimSuffix(line, "\n")
		fields := strings.Fields(line)
		if len(fields) < 3 {
			return nil, 0, nil, nil, fmt.Errorf("非法推送命令：%q", line)
		}
		cmds = append(cmds, gitRefCommand{OldOID: fields[0], NewOID: fields[1], Ref: fields[2]})
		if len(cmds) > gitProxyMaxCommands {
			return nil, 0, nil, nil, errors.New("推送命令数量过多")
		}
	}
	if len(cmds) == 0 {
		return nil, 0, nil, nil, errors.New("推送命令列表为空")
	}
	newLen := int64(-1)
	if contentLength >= 0 {
		newLen = contentLength - cr.n + int64(br.Buffered())
		if newLen < 0 {
			newLen = 0
		}
	}
	return io.MultiReader(bytes.NewReader(prefix.Bytes()), br), newLen, cmds, caps, nil
}

// ---------- HTTP 上游转发 ----------

var gitProxyHTTPClient = &http.Client{
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DisableCompression:    true,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 300 * time.Second,
		ExpectContinueTimeout: time.Second,
	},
}

var hopByHopHeaders = map[string]bool{
	"Connection":          true,
	"Keep-Alive":          true,
	"Proxy-Authenticate":  true,
	"Proxy-Authorization": true,
	"Te":                  true,
	"Trailer":             true,
	"Transfer-Encoding":   true,
	"Upgrade":             true,
}

func copyGitResponseHeaders(dst, src http.Header) {
	for k, vals := range src {
		if hopByHopHeaders[http.CanonicalHeaderKey(k)] {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

type flushWriter struct{ w http.ResponseWriter }

func (f flushWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if fl, ok := f.w.(http.Flusher); ok {
		fl.Flush()
	}
	return n, err
}

type countingFlushWriter struct {
	w http.ResponseWriter
	n int64
}

func (c *countingFlushWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	if fl, ok := c.w.(http.Flusher); ok {
		fl.Flush()
	}
	return n, err
}

// forwardGitHTTP 把 git smart HTTP 请求流式转发到 https/http 上游，并注入项目 Token 凭据。
// 客户端发给代理的 Basic 令牌（代理令牌）不会转发给上游。
func (s *Service) forwardGitHTTP(w http.ResponseWriter, r *http.Request, repoURL string, cred *state.ProjectRepoCredential, suffix, service string) (int, error) {
	target := strings.TrimRight(repoURL, "/") + "/" + suffix
	if suffix == "info/refs" {
		target += "?service=" + url.QueryEscape(service)
	}
	var body io.Reader
	if r.Method == http.MethodPost {
		body = r.Body
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, target, body)
	if err != nil {
		http.Error(w, "构造上游请求失败", http.StatusBadGateway)
		return http.StatusBadGateway, err
	}
	if r.Method == http.MethodPost && r.ContentLength >= 0 {
		req.ContentLength = r.ContentLength
	}
	for _, h := range []string{"Content-Type", "Accept", "Git-Protocol", "Accept-Encoding", "User-Agent"} {
		if v := r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	// 仅 Token 类型凭据注入上游 Authorization（ValidateRepoCredential 已保证 token 只配 https/http）。
	if cred != nil && cred.Type == state.RepoCredentialTypeToken && strings.TrimSpace(cred.Token) != "" {
		req.Header.Set("Authorization", strings.TrimPrefix(basicAuthHeaderValue(cred.Username, cred.Token), "Authorization: "))
	}
	resp, err := gitProxyHTTPClient.Do(req)
	if err != nil {
		http.Error(w, "连接代码托管服务失败："+err.Error(), http.StatusBadGateway)
		return http.StatusBadGateway, err
	}
	defer resp.Body.Close()
	copyGitResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	_, copyErr := io.Copy(flushWriter{w}, resp.Body)
	if copyErr != nil {
		return resp.StatusCode, fmt.Errorf("转发上游响应中断：%w", copyErr)
	}
	return resp.StatusCode, nil
}

// ---------- SSH / 本机路径桥接 ----------

type gitBridgeSpec struct {
	cmd     *exec.Cmd
	cleanup func()
	secrets []string
}

func (b *gitBridgeSpec) redact(text string) string {
	out := text
	for _, sec := range b.secrets {
		if len(sec) >= 4 {
			out = strings.ReplaceAll(out, sec, "***")
		}
	}
	out = strings.TrimSpace(out)
	runes := []rune(out)
	if len(runes) > 600 {
		out = string(runes[len(runes)-600:])
	}
	return out
}

func isSSHRepoURL(repoURL string) bool {
	lower := strings.ToLower(strings.TrimSpace(repoURL))
	return strings.HasPrefix(lower, "ssh://") || gitProxySCPRe.MatchString(strings.TrimSpace(repoURL))
}

func isLocalRepoURL(repoURL string) bool {
	raw := strings.TrimSpace(repoURL)
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "file://") {
		return true
	}
	return filepath.IsAbs(raw) || gitProxyDriveRe.MatchString(raw) || strings.HasPrefix(raw, "/")
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func writeTempSSHKey(pk string) (string, func(), error) {
	dir, err := os.MkdirTemp("", "gr-gitproxy-key-*")
	if err != nil {
		return "", nil, fmt.Errorf("创建临时密钥目录失败：%w", err)
	}
	keyPath := filepath.Join(dir, "id_key")
	keyText := strings.TrimSpace(pk)
	if !strings.HasSuffix(keyText, "\n") {
		keyText += "\n"
	}
	if err := os.WriteFile(keyPath, []byte(keyText), 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, fmt.Errorf("写入临时私钥失败：%w", err)
	}
	_ = os.Chmod(keyPath, 0o600)
	return keyPath, func() { _ = os.RemoveAll(dir) }, nil
}

// buildGitBridge 构造把 smart HTTP 请求桥接到 SSH/本机 git 服务的子进程。
// service 为 git-upload-pack / git-receive-pack；suffix 为 info/refs 或对应 RPC。
func buildGitBridge(repoURL string, cred *state.ProjectRepoCredential, suffix, service string) (*gitBridgeSpec, error) {
	raw := strings.TrimSpace(repoURL)
	lower := strings.ToLower(raw)
	secrets := []string{}
	if cred != nil {
		if cred.Token != "" {
			secrets = append(secrets, cred.Token)
		}
		if cred.PrivateKey != "" {
			secrets = append(secrets, cred.PrivateKey)
		}
	}
	switch {
	case strings.HasPrefix(lower, "file://"):
		u, err := url.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("解析 file:// 地址失败：%w", err)
		}
		p := u.Path
		if u.Host != "" && u.Host != "localhost" {
			p = "//" + u.Host + p
		}
		if len(p) >= 3 && p[0] == '/' && p[2] == ':' {
			p = p[1:] // Windows /D:/repo -> D:/repo
		}
		if unescaped, err := url.PathUnescape(p); err == nil {
			p = unescaped
		}
		// 与 SSH 远端命令保持一致，使用普通 git-upload-pack/git-receive-pack 进程桥接；
		// 每个 HTTP 请求是完整一轮 RPC，stdin EOF 后子进程退出。
		return &gitBridgeSpec{cmd: exec.Command(service, p), cleanup: func() {}, secrets: secrets}, nil

	case strings.HasPrefix(lower, "ssh://"):
		u, err := url.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("解析 ssh:// 地址失败：%w", err)
		}
		host := u.Hostname()
		if host == "" {
			return nil, errors.New("ssh 仓库地址缺少主机名")
		}
		user := "git"
		if u.User != nil && u.User.Username() != "" {
			user = u.User.Username()
		}
		remotePath := u.Path
		if remotePath == "" {
			return nil, errors.New("ssh 仓库地址缺少仓库路径")
		}
		return buildSSHBridge(host, u.Port(), user, remotePath, service, cred, secrets)

	case gitProxySCPRe.MatchString(raw):
		at := strings.IndexByte(raw, '@')
		colon := strings.IndexByte(raw[at+1:], ':') + at + 1
		user := raw[:at]
		host := raw[at+1 : colon]
		remotePath := raw[colon+1:]
		if remotePath == "" {
			return nil, errors.New("仓库地址缺少仓库路径")
		}
		return buildSSHBridge(host, "", user, remotePath, service, cred, secrets)

	default:
		// 本机绝对路径（含 Windows 盘符路径）
		return &gitBridgeSpec{cmd: exec.Command(service, raw), cleanup: func() {}, secrets: secrets}, nil
	}
}

func buildSSHBridge(host, port, user, remotePath, service string, cred *state.ProjectRepoCredential, secrets []string) (*gitBridgeSpec, error) {
	args := []string{}
	cleanup := func() {}
	if cred != nil && cred.Type == state.RepoCredentialTypeSSHKey && strings.TrimSpace(cred.PrivateKey) != "" {
		keyPath, clean, err := writeTempSSHKey(cred.PrivateKey)
		if err != nil {
			return nil, err
		}
		cleanup = clean
		args = append(args, "-i", keyPath)
	}
	args = append(args,
		"-o", "IdentitiesOnly=yes",
		"-o", "StrictHostKeyChecking=accept-new",
		"-o", "BatchMode=yes",
		"-o", "LogLevel=ERROR",
	)
	if port != "" {
		args = append(args, "-p", port)
	}
	// 远端命令用单引号转义，避免路径里的特殊字符被远端 shell 解释。
	remoteCmd := service + " " + shellSingleQuote(remotePath)
	args = append(args, user+"@"+host, remoteCmd)
	return &gitBridgeSpec{cmd: exec.Command("ssh", args...), cleanup: cleanup, secrets: secrets}, nil
}

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.buf.Len()+len(p) > l.max {
		return 0, errors.New("输出超过上限")
	}
	return l.buf.Write(p)
}

func (l *limitedBuffer) Bytes() []byte { return l.buf.Bytes() }

// bridgeGitProcess 把 smart HTTP 请求桥接到 SSH/本机 git-upload-pack / git-receive-pack 子进程。
//
// SSH 托管平台（GitHub/GitLab 等）的 SSH 网关只允许 `git-upload-pack '<path>'` 这类标准命令，
// 不允许追加 --stateless-rpc 参数，因此统一走“stateful 子进程 + 每轮 HTTP POST 独立启动”的桥接方式：
//   - info/refs：读完整引用广告后关闭 stdin；
//   - POST：先丢弃子进程启动时主动发送的引用广告，再把客户端请求体喂给 stdin、把 stdout 流式回写。
func (s *Service) bridgeGitProcess(w http.ResponseWriter, r *http.Request, repoURL string, cred *state.ProjectRepoCredential, suffix, service string) (int, error) {
	spec, err := buildGitBridge(repoURL, cred, suffix, service)
	if err != nil {
		http.Error(w, "无法启动代码仓库桥接："+err.Error(), http.StatusBadRequest)
		return http.StatusBadRequest, err
	}
	defer spec.cleanup()
	cmd := spec.cmd
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderr, max: 8192}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		http.Error(w, "创建 git 子进程 stdin 失败", http.StatusBadGateway)
		return http.StatusBadGateway, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		http.Error(w, "创建 git 子进程 stdout 失败", http.StatusBadGateway)
		return http.StatusBadGateway, err
	}
	if err := cmd.Start(); err != nil {
		msg := spec.redact(err.Error())
		http.Error(w, "启动 git 子进程失败："+msg, http.StatusBadGateway)
		return http.StatusBadGateway, errors.New(msg)
	}
	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()
	waitWithTimeout := func() error {
		select {
		case err := <-waitDone:
			return err
		case <-time.After(10 * time.Second):
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			return <-waitDone
		}
	}

	br := bufio.NewReaderSize(stdout, 32*1024)
	advert, advErr := readPktAdvertisement(br, gitProxyMaxAdvertise, suffix == "info/refs")
	if advErr != nil {
		_ = stdin.Close()
		_ = waitWithTimeout()
		msg := spec.redact(advErr.Error())
		http.Error(w, "读取远端仓库引用失败："+msg, http.StatusBadGateway)
		return http.StatusBadGateway, errors.New(msg)
	}

	if suffix == "info/refs" {
		_ = stdin.Close()
		_ = waitWithTimeout()
		w.Header().Set("Content-Type", "application/x-"+service+"-advertisement")
		w.Header().Set("Cache-Control", "no-cache, max-age=0, must-revalidate")
		w.WriteHeader(http.StatusOK)
		pkt := fmt.Sprintf("# service=%s\n", service)
		_, _ = fmt.Fprintf(w, "%04x%s0000", len(pkt)+4, pkt)
		_, _ = w.Write(advert)
		return http.StatusOK, nil
	}

	// POST RPC：并发喂请求体与回写响应，避免大 pack 互相阻塞。
	w.Header().Set("Content-Type", "application/x-"+service+"-result")
	w.Header().Set("Cache-Control", "no-cache, max-age=0, must-revalidate")
	cw := &countingFlushWriter{w: w}
	go func() {
		_, _ = io.Copy(stdin, r.Body)
		_ = stdin.Close()
	}()
	_, copyErr := io.Copy(cw, br)
	runErr := waitWithTimeout()
	if runErr != nil || copyErr != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" && runErr != nil {
			msg = runErr.Error()
		}
		if msg == "" && copyErr != nil {
			msg = copyErr.Error()
		}
		msg = spec.redact(msg)
		if cw.n == 0 {
			http.Error(w, "代码仓库操作失败："+msg, http.StatusBadGateway)
			return http.StatusBadGateway, errors.New(msg)
		}
		if strings.Contains(msg, "remote end hung up") || strings.Contains(msg, "early EOF") {
			return http.StatusOK, nil
		}
		return http.StatusOK, errors.New("git 子进程失败：" + msg)
	}
	return http.StatusOK, nil
}

// readPktAdvertisement 从 git 子进程 stdout 读取引用广告（pkt-line 直到 flush-pkt 0000）。
// capture=false 时只校验并丢弃（POST 请求前子进程会先发一遍广告）。
func readPktAdvertisement(br *bufio.Reader, maxBytes int, capture bool) ([]byte, error) {
	var out bytes.Buffer
	for {
		var lenHex [4]byte
		if _, err := io.ReadFull(br, lenHex[:]); err != nil {
			return nil, fmt.Errorf("读取远端引用广告失败：%w", err)
		}
		n, err := strconv.ParseInt(string(lenHex[:]), 16, 32)
		if err != nil {
			return nil, fmt.Errorf("远端返回非法 pkt-line 长度 %q", string(lenHex[:]))
		}
		if capture {
			out.Write(lenHex[:])
		}
		if n == 0 {
			break
		}
		if n < 4 {
			return nil, fmt.Errorf("远端返回非法 pkt-line 长度 %d", n)
		}
		payloadLen := int(n) - 4
		if capture && out.Len()+payloadLen > maxBytes {
			return nil, errors.New("远端引用广告超过大小上限")
		}
		payload := make([]byte, payloadLen)
		if _, err := io.ReadFull(br, payload); err != nil {
			return nil, fmt.Errorf("读取远端引用广告失败：%w", err)
		}
		if capture {
			out.Write(payload)
		}
		if bytes.HasPrefix(payload, []byte("ERR ")) {
			return nil, errors.New(strings.TrimSpace(string(payload)))
		}
	}
	if !capture {
		return nil, nil
	}
	return out.Bytes(), nil
}

type limitedWriter struct {
	w   io.Writer
	max int
	n   int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n >= l.max {
		return len(p), nil
	}
	remain := l.max - l.n
	if len(p) > remain {
		p = p[:remain]
	}
	n, err := l.w.Write(p)
	l.n += n
	if err != nil {
		return n, err
	}
	return len(p), nil
}
