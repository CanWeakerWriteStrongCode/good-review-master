package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	opensandbox "github.com/alibaba/OpenSandbox/sdks/sandbox/go"
)

// OpenSandboxConfig OpenSandboxProvider 配置。
type OpenSandboxConfig struct {
	// Domain 服务地址，如 "localhost:8080"（默认取环境变量 OPEN_SANDBOX_DOMAIN 或 "localhost:8080"）。
	Domain string
	// Protocol "http" 或 "https"（默认取 OPEN_SANDBOX_PROTOCOL 或 "http"）。
	Protocol string
	// APIKey OpenSandbox server 的 API Key（默认取 OPEN_SANDBOX_API_KEY）。
	APIKey string
	// DefaultImage 未在 Spec 指定 Image 时的兜底镜像。
	DefaultImage string
	// DefaultTTL 未在 Spec 指定 TTL 时的默认存活时间（默认 30 分钟）。
	DefaultTTL time.Duration
	// RequestTimeout 非流式 HTTP 请求超时（默认 60s）。
	RequestTimeout time.Duration
	// HTTPClient 可选自定义 HTTP 客户端。
	HTTPClient *http.Client
}

// OpenSandboxProvider 基于 alibaba/OpenSandbox 的 SandboxProvider 实现。
//
// 本地开发可接 OpenSandbox 的 Docker runtime（无需 K8s），生产规模化后
// OpenSandbox 切到 K8s runtime 时本 Provider 无需改动。
type OpenSandboxProvider struct {
	cfg       OpenSandboxConfig
	conn      opensandbox.ConnectionConfig
	lifecycle *opensandbox.LifecycleClient

	mu      sync.Mutex
	handles map[string]*opensandbox.Sandbox
}

// NewOpenSandboxProvider 构造 OpenSandboxProvider。
func NewOpenSandboxProvider(cfg OpenSandboxConfig) *OpenSandboxProvider {
	if strings.TrimSpace(cfg.Domain) == "" {
		cfg.Domain = strings.TrimSpace(os.Getenv("OPEN_SANDBOX_DOMAIN"))
	}
	if cfg.Domain == "" {
		cfg.Domain = "localhost:8080"
	}
	if strings.TrimSpace(cfg.Protocol) == "" {
		cfg.Protocol = strings.TrimSpace(os.Getenv("OPEN_SANDBOX_PROTOCOL"))
	}
	if cfg.Protocol == "" {
		cfg.Protocol = "http"
	}
	if cfg.APIKey == "" {
		cfg.APIKey = os.Getenv("OPEN_SANDBOX_API_KEY")
	}
	if cfg.DefaultTTL <= 0 {
		cfg.DefaultTTL = 30 * time.Minute
	}
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = 60 * time.Second
	}

	baseURL := strings.TrimRight(cfg.Protocol+"://"+cfg.Domain, "/") + "/v1"
	p := &OpenSandboxProvider{
		cfg: cfg,
		conn: opensandbox.ConnectionConfig{
			Domain:         cfg.Domain,
			Protocol:       cfg.Protocol,
			APIKey:         cfg.APIKey,
			RequestTimeout: cfg.RequestTimeout,
			HTTPClient:     cfg.HTTPClient,
		},
		lifecycle: opensandbox.NewLifecycleClient(baseURL, cfg.APIKey),
		handles:   make(map[string]*opensandbox.Sandbox),
	}
	return p
}

// Name 实现 SandboxProvider。
func (p *OpenSandboxProvider) Name() string { return "opensandbox" }

// Start 实现 SandboxProvider。
func (p *OpenSandboxProvider) Start(ctx context.Context, spec SandboxSpec) (*SandboxHandle, error) {
	opts := p.buildCreateOptions(spec)
	sbx, err := opensandbox.CreateSandbox(ctx, p.conn, opts)
	if err != nil {
		return nil, fmt.Errorf("opensandbox create sandbox: %w", err)
	}

	p.mu.Lock()
	p.handles[sbx.ID()] = sbx
	p.mu.Unlock()

	// 指定了工作目录时确保存在；失败则尽力回收已创建沙箱，避免泄漏。
	if dir := strings.TrimSpace(spec.WorkspaceDir); dir != "" {
		if _, err := p.Exec(ctx, sbx.ID(), []string{"mkdir", "-p", dir}); err != nil {
			_ = p.Stop(context.Background(), sbx.ID())
			return nil, fmt.Errorf("opensandbox prepare workspace %s: %w", dir, err)
		}
	}

	// 出站凭据保险柜初始化（在 Run 投递前完成；失败则 fail-closed 回收沙箱，绝不让沙箱在无凭据策略下裸跑）。
	if len(spec.Credentials) > 0 || len(spec.CredentialBindings) > 0 {
		if _, err := sbx.CreateCredentialVault(ctx, buildCredentialVaultRequest(spec)); err != nil {
			_ = p.Stop(context.Background(), sbx.ID())
			return nil, fmt.Errorf("opensandbox create credential vault: %w", err)
		}
	}

	handle := &SandboxHandle{ID: sbx.ID(), StartedAt: time.Now()}
	if ep, err := p.lifecycle.GetEndpoint(ctx, sbx.ID(), opensandbox.DefaultExecdPort, nil); err == nil && ep != nil {
		handle.Endpoint = ep.Endpoint
	}
	return handle, nil
}

// Stop 实现 SandboxProvider（删除沙箱；不存在视为已停止）。
func (p *OpenSandboxProvider) Stop(ctx context.Context, id string) error {
	p.mu.Lock()
	sbx := p.handles[id]
	delete(p.handles, id)
	p.mu.Unlock()

	var err error
	if sbx != nil {
		err = sbx.Kill(ctx)
	} else {
		err = p.lifecycle.DeleteSandbox(ctx, id)
	}
	if err != nil && !isNotFound(err) {
		return fmt.Errorf("opensandbox stop sandbox %s: %w", id, err)
	}
	return nil
}

// Status 实现 SandboxProvider。
func (p *OpenSandboxProvider) Status(ctx context.Context, id string) (SandboxStatus, error) {
	info, err := p.lifecycle.GetSandbox(ctx, id)
	if err != nil {
		if isNotFound(err) {
			return SandboxStatus{ID: id, State: "stopped", Reason: "not_found"}, nil
		}
		return SandboxStatus{}, fmt.Errorf("opensandbox status sandbox %s: %w", id, err)
	}
	return SandboxStatus{
		ID:      info.ID,
		State:   mapState(info.Status.State),
		Reason:  info.Status.Reason,
		Message: info.Status.Message,
	}, nil
}

// Exec 实现 SandboxProvider，使用 argv 方式执行命令。
func (p *OpenSandboxProvider) Exec(ctx context.Context, id string, cmd []string) (ExecResult, error) {
	if len(cmd) == 0 {
		return ExecResult{}, errors.New("sandbox exec: empty command")
	}
	sbx, err := p.getSandbox(ctx, id)
	if err != nil {
		return ExecResult{}, err
	}

	ex, err := sbx.RunCommandWithOpts(ctx, opensandbox.RunCommandRequest{Argv: cmd}, nil)
	if ex == nil {
		return ExecResult{}, fmt.Errorf("opensandbox exec: %w", err)
	}

	var sb strings.Builder
	for _, line := range ex.Stdout {
		sb.WriteString(line.Text)
		if !strings.HasSuffix(line.Text, "\n") {
			sb.WriteByte('\n')
		}
	}
	var errb strings.Builder
	for _, line := range ex.Stderr {
		errb.WriteString(line.Text)
		if !strings.HasSuffix(line.Text, "\n") {
			errb.WriteByte('\n')
		}
	}
	if ex.Error != nil && ex.ExitCode == nil {
		msg := strings.TrimSpace(ex.Error.Value)
		if msg == "" {
			msg = ex.Error.Name
		}
		errb.WriteString(msg)
		errb.WriteByte('\n')
		return ExecResult{ExitCode: -1, Stdout: sb.String(), Stderr: errb.String()},
			fmt.Errorf("opensandbox exec failed: %s: %s", ex.Error.Name, ex.Error.Value)
	}
	if err != nil && ex.Complete == nil && ex.Error == nil {
		return ExecResult{}, fmt.Errorf("opensandbox exec stream: %w", err)
	}

	res := ExecResult{ExitCode: 0, Stdout: sb.String(), Stderr: errb.String()}
	if ex.ExitCode != nil {
		res.ExitCode = *ex.ExitCode
	}
	return res, nil
}

// PortEndpoint 实现 PortEndpointProvider：取沙箱指定端口在 OpenSandbox ingress 上的代理基址
// （Windows 本机回环可达，如 http://127.0.0.1:51872/proxy/3080），转发到沙箱内 127.0.0.1:<port>。
func (p *OpenSandboxProvider) PortEndpoint(ctx context.Context, id string, port int) (string, error) {
	if strings.TrimSpace(id) == "" {
		return "", errors.New("sandbox port endpoint: empty sandbox id")
	}
	ep, err := p.lifecycle.GetEndpoint(ctx, id, port, nil)
	if err != nil {
		return "", fmt.Errorf("opensandbox get endpoint port %d: %w", port, err)
	}
	if ep == nil || strings.TrimSpace(ep.Endpoint) == "" {
		return "", fmt.Errorf("opensandbox port %d endpoint is empty", port)
	}
	u := strings.TrimRight(strings.TrimSpace(ep.Endpoint), "/")
	if !strings.Contains(u, "://") {
		u = "http://" + u
	}
	return u, nil
}

// Logs 实现 SandboxProvider。当前 OpenSandbox 容器日志需通过 diagnostic API 或 Docker 拉取，
// 这里先返回 ErrUnsupported，调用方按需降级。
func (p *OpenSandboxProvider) Logs(_ context.Context, _ string, _ int) (string, error) {
	return "", ErrUnsupported
}

// CopyIn 实现 SandboxProvider：把控制面本地文件上传到沙箱指定路径。
func (p *OpenSandboxProvider) CopyIn(ctx context.Context, id, srcPath, dstPath string) error {
	if strings.TrimSpace(srcPath) == "" || strings.TrimSpace(dstPath) == "" {
		return errors.New("sandbox CopyIn: srcPath/dstPath 不能为空")
	}
	sbx, err := p.getSandbox(ctx, id)
	if err != nil {
		return err
	}
	f, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer f.Close()

	if dir := path.Dir(dstPath); dir != "." && dir != "/" {
		res, execErr := p.Exec(ctx, id, []string{"mkdir", "-p", dir})
		if execErr != nil {
			return fmt.Errorf("opensandbox CopyIn mkdir %s: %w", dir, execErr)
		}
		if res.ExitCode != 0 {
			return fmt.Errorf("opensandbox CopyIn mkdir %s exit=%d: %s", dir, res.ExitCode, strings.TrimSpace(res.Stderr))
		}
	}

	if err := sbx.UploadFile(ctx, f, opensandbox.UploadFileOptions{
		FileName: filepath.Base(srcPath),
		Metadata: opensandbox.FileMetadata{Path: dstPath, Mode: 0o644},
	}); err != nil {
		return fmt.Errorf("opensandbox upload %s -> %s: %w", srcPath, dstPath, err)
	}
	return nil
}

// CopyOut 实现 SandboxProvider：把沙箱内文件下载到控制面本地路径。
func (p *OpenSandboxProvider) CopyOut(ctx context.Context, id, srcPath, dstPath string) error {
	if strings.TrimSpace(srcPath) == "" || strings.TrimSpace(dstPath) == "" {
		return errors.New("sandbox CopyOut: srcPath/dstPath 不能为空")
	}
	sbx, err := p.getSandbox(ctx, id)
	if err != nil {
		return err
	}
	resp, err := sbx.DownloadFileResponse(ctx, srcPath, "")
	if err != nil {
		return fmt.Errorf("opensandbox download %s: %w", srcPath, err)
	}
	defer resp.Body.Close()

	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dstPath)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, resp.Body)
	closeErr := out.Close()
	if copyErr != nil {
		return fmt.Errorf("opensandbox write local file %s: %w", dstPath, copyErr)
	}
	if closeErr != nil {
		return closeErr
	}
	return nil
}

// buildCreateOptions 把平台 SandboxSpec 翻译成 OpenSandbox 请求参数。
func (p *OpenSandboxProvider) buildCreateOptions(spec SandboxSpec) opensandbox.SandboxCreateOptions {
	image := strings.TrimSpace(spec.Image)
	if image == "" {
		image = p.cfg.DefaultImage
	}
	ttlSeconds := int(spec.TTL / time.Second)
	if spec.TTL <= 0 || ttlSeconds <= 0 {
		ttlSeconds = int(p.cfg.DefaultTTL / time.Second)
	}

	entrypoint := spec.Entrypoint
	// OpenSandbox SDK 在 Entrypoint 为空时默认填 ["tail","-f","/dev/null"]（不会使用镜像 CMD），
	// 因此平台默认 harness-sandbox 镜像必须兜底指定入口脚本，否则容器只跑 tail、DSH 不会启动。
	if len(entrypoint) == 0 && strings.Contains(image, "harness-sandbox") {
		entrypoint = []string{"/usr/local/bin/harness-entrypoint.sh"}
	}

	opts := opensandbox.SandboxCreateOptions{
		Image:          image,
		Entrypoint:     entrypoint,
		TimeoutSeconds: &ttlSeconds,
		Env:            spec.Env,
		Metadata:       spec.Metadata,
		ResourceLimits: opensandbox.ResourceLimits{},
	}
	if cpu := strings.TrimSpace(spec.Resources.CPU); cpu != "" {
		opts.ResourceLimits["cpu"] = cpu
	}
	if mem := strings.TrimSpace(spec.Resources.Memory); mem != "" {
		opts.ResourceLimits["memory"] = mem
	}
	// 未指定资源规格时，nil 让 SDK 使用其默认 ResourceLimits。
	if len(opts.ResourceLimits) == 0 {
		opts.ResourceLimits = nil
	}
	// 外部宿主目录挂载：把 Docker 宿主机上的会话子目录以 rw 挂载到沙箱工作目录（默认 /workspace）。
	// 宿主目录须落在 OpenSandbox server 的 storage.allowed_host_paths 白名单内，容器销毁后数据仍保留在宿主机。
	if hostPath := strings.TrimSpace(spec.WorkspaceHostPath); hostPath != "" {
		mountPath := strings.TrimSpace(spec.WorkspaceDir)
		if mountPath == "" {
			mountPath = "/workspace"
		}
		opts.Volumes = append(opts.Volumes, opensandbox.Volume{
			Name:      "workspace",
			Host:      &opensandbox.Host{Path: hostPath},
			MountPath: mountPath,
			ReadOnly:  false,
		})
	}
	// 额外挂载卷（如 DSH 会话历史目录，跨沙箱重建持久保留聊天转录）。
	for i, ev := range spec.ExtraVolumes {
		hp, mp := strings.TrimSpace(ev.HostPath), strings.TrimSpace(ev.ContainerPath)
		if hp == "" || mp == "" {
			continue
		}
		name := strings.TrimSpace(ev.Name)
		if name == "" {
			name = fmt.Sprintf("extra-%d", i)
		}
		opts.Volumes = append(opts.Volumes, opensandbox.Volume{
			Name: name, Host: &opensandbox.Host{Path: hp}, MountPath: mp, ReadOnly: false,
		})
	}
	// 出站凭据代理固定开启（沙箱内不放真实外部凭据，由 sidecar 保险柜按绑定注入）。
	opts.CredentialProxy = &opensandbox.CredentialProxyConfig{Enabled: true}
	// 出站网络策略固定 defaultAction=deny：白名单放行调用方 EgressAllow、平台回连地址 HARNESS_HUB_URL 与 MCP 地址主机。
	egressTargets := append([]string(nil), spec.Network.EgressAllow...)
	for _, k := range []string{"HARNESS_HUB_URL", "HARNESS_HUB_MCP_URL"} {
		if h := hostFromURL(strings.TrimSpace(spec.Env[k])); h != "" {
			egressTargets = append(egressTargets, h)
		}
	}
	egressRules := buildEgressAllowRules(egressTargets)
	opts.NetworkPolicy = &opensandbox.NetworkPolicy{
		DefaultAction: "deny",
		Egress:        egressRules,
	}
	// 若凭据绑定含明文 http（仅标准 80 端口可注入），通知 sidecar 放开 TLS 强制；
	// OpenSandbox 服务端会把该环境变量剥离给 sidecar，不会注入到沙箱容器环境。
	hasHTTPBinding := false
	for _, b := range spec.CredentialBindings {
		for _, sc := range b.Schemes {
			if strings.EqualFold(sc, "http") {
				hasHTTPBinding = true
				break
			}
		}
	}
	if hasHTTPBinding {
		envCopy := make(map[string]string, len(spec.Env)+1)
		for k, v := range spec.Env {
			envCopy[k] = v
		}
		envCopy["OPENSANDBOX_EGRESS_CREDENTIAL_VAULT_REQUIRE_TLS"] = "false"
		opts.Env = envCopy
	}
	return opts
}

// buildCredentialVaultRequest 把平台中立凭据模型翻译成 OpenSandbox Credential Vault 请求。
func buildCredentialVaultRequest(spec SandboxSpec) opensandbox.CredentialVaultCreateRequest {
	req := opensandbox.CredentialVaultCreateRequest{
		Credentials: make([]opensandbox.Credential, 0, len(spec.Credentials)),
		Bindings:    make([]opensandbox.CredentialBinding, 0, len(spec.CredentialBindings)),
	}
	for _, c := range spec.Credentials {
		req.Credentials = append(req.Credentials, opensandbox.Credential{
			Name:   strings.TrimSpace(c.Name),
			Source: opensandbox.CredentialSource{Type: opensandbox.CredentialSourceInline, Value: c.Value},
		})
	}
	for _, b := range spec.CredentialBindings {
		schemes := make([]opensandbox.CredentialScheme, 0, len(b.Schemes))
		for _, sc := range b.Schemes {
			s := strings.ToLower(strings.TrimSpace(sc))
			if s == "http" || s == "https" {
				schemes = append(schemes, opensandbox.CredentialScheme(s))
			}
		}
		if len(schemes) == 0 {
			schemes = []opensandbox.CredentialScheme{opensandbox.CredentialSchemeHTTPS}
		}
		paths := b.Paths
		if len(paths) == 0 {
			paths = []string{"/*"}
		}
		auth := opensandbox.CredentialAuth{Type: opensandbox.CredentialAuthBearer, Credential: b.Credential}
		if strings.EqualFold(strings.TrimSpace(b.AuthType), "apiKey") {
			auth = opensandbox.CredentialAuth{Type: opensandbox.CredentialAuthAPIKey, Name: b.HeaderName, Credential: b.Credential}
		}
		req.Bindings = append(req.Bindings, opensandbox.CredentialBinding{
			Name: b.Name,
			Match: opensandbox.CredentialMatch{
				Schemes: schemes,
				Hosts:   b.Hosts,
				Paths:   paths,
			},
			Auth: auth,
		})
	}
	return req
}

// Renew 滑动续期沙箱在 OpenSandbox server 侧的绝对过期时间（duration 从当前时刻起算）。
func (p *OpenSandboxProvider) Renew(ctx context.Context, id string, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = p.cfg.DefaultTTL
	}
	sbx, err := p.getSandbox(ctx, id)
	if err != nil {
		return err
	}
	if _, err := sbx.Renew(ctx, ttl); err != nil {
		return fmt.Errorf("opensandbox renew sandbox: %w", err)
	}
	return nil
}

// RotateCredential 在不重启沙箱的前提下原子替换保险柜中的指定凭据值。
func (p *OpenSandboxProvider) RotateCredential(ctx context.Context, id, credentialName, newValue string) error {
	sbx, err := p.getSandbox(ctx, id)
	if err != nil {
		return err
	}
	_, err = sbx.PatchCredentialVault(ctx, opensandbox.CredentialVaultPatchRequest{
		Credentials: &opensandbox.CredentialMutationSet{
			Replace: []opensandbox.Credential{{
				Name:   strings.TrimSpace(credentialName),
				Source: opensandbox.CredentialSource{Type: opensandbox.CredentialSourceInline, Value: newValue},
			}},
		},
	})
	if err != nil {
		return fmt.Errorf("opensandbox rotate credential: %w", err)
	}
	return nil
}

func (p *OpenSandboxProvider) getSandbox(ctx context.Context, id string) (*opensandbox.Sandbox, error) {
	p.mu.Lock()
	sbx := p.handles[id]
	p.mu.Unlock()
	if sbx != nil {
		return sbx, nil
	}
	connected, err := opensandbox.ConnectSandbox(ctx, p.conn, id)
	if err != nil {
		return nil, fmt.Errorf("opensandbox connect sandbox %s: %w", id, err)
	}
	p.mu.Lock()
	p.handles[id] = connected
	p.mu.Unlock()
	return connected, nil
}

func mapState(s opensandbox.SandboxState) string {
	switch s {
	case opensandbox.StatePending:
		return "pending"
	case opensandbox.StateRunning:
		return "running"
	case opensandbox.StatePaused, opensandbox.StatePausing:
		return "paused"
	case opensandbox.StateStopping:
		return "stopping"
	case opensandbox.StateTerminated:
		return "stopped"
	case opensandbox.StateFailed:
		return "failed"
	default:
		return "unknown"
	}
}

func isNotFound(err error) bool {
	var apiErr *opensandbox.APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

func buildEgressAllowRules(targets []string) []opensandbox.NetworkRule {
	rules := make([]opensandbox.NetworkRule, 0, len(targets))
	seen := map[string]bool{}
	for _, raw := range targets {
		t := strings.TrimSpace(raw)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		rules = append(rules, opensandbox.NetworkRule{Action: "allow", Target: t})
	}
	return rules
}

func hostFromURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	return u.Hostname()
}
