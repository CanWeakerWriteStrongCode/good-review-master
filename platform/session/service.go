// Package session 实现云 Harness 平台的 Session / Run / 事件模型与状态机。
package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"
	"time"

	"good-review-master/logutil"
	platformquota "good-review-master/platform/quota"
	platformsandbox "good-review-master/platform/sandbox"
	platformsecret "good-review-master/platform/secret"
	templatesvc "good-review-master/platform/template"
	"good-review-master/state"
	"good-review-master/telemetry"
)

var (
	ErrNotFound      = errors.New("platform resource not found")
	ErrInvalidInput  = errors.New("platform input invalid")
	ErrSessionClosed = errors.New("platform session is not accepting runs")
)

// Options Service 依赖。
type Options struct {
	Store         *state.Store
	Provider      platformsandbox.SandboxProvider          // 默认 LocalProcessProvider
	Bridge        Bridge                                   // Run 投递桥接器（PullQueueBridge 时走沙箱主动领取）
	Templates     *templatesvc.Service                     // 可选：CreateSession 传 template_id 时按模板渲染 SandboxSpec
	DefaultImage  string                                   // 默认沙箱镜像（未指定模板时）
	DefaultTTL    time.Duration                            // 默认沙箱 TTL
	EnvForSession func(sessionID string) map[string]string // 启动沙箱时为会话注入的环境变量（如轮询参数/短期令牌）
	Broker        *platformsecret.Broker                   // 内部短期令牌 HMAC 签名密钥
	DefaultTenant string
	DefaultApp    string
	WorkspaceRoot string
	Quota         *platformquota.Service // 可选：P5 多租户配额与停用状态校验
	// SerializePull 拉取模式下严格串行领取：仅当当前没有 running/waiting_input 的 Run 时才领取下一个 queued Run。
	SerializePull bool
	// Capabilities 当前 harness 后端能力；零值表示未显式指定，由 NewService 按 Provider/Bridge 推断。
	Capabilities Capabilities
	// SandboxHostDataRoot 远程沙箱 /workspace 在 Docker 宿主机上的外部数据根目录（Linux 绝对路径）；
	// 非空时为每个新会话创建 <root>/<session_id> 子目录挂载到 /workspace，空则不挂载（沿用容器可写层）。
	SandboxHostDataRoot string
}

// EventTypeReply 是沙箱向会话输出的通用回复事件：平台只负责落事件流（seq 有序），
// 由应用层消费后决定投递到哪个外部渠道（IM/HTTP/SSE 等），平台本身不解释具体渠道协议。
const EventTypeReply = "reply"

// BridgeEvent 桥接器（插件）回传给控制面的事件。
type BridgeEvent struct {
	SessionID        string         `json:"session_id"`
	RunID            string         `json:"run_id"`
	Type             string         `json:"type"` // message.delta / tool.called / run.completed / run.failed / 自定义
	Text             string         `json:"text"`
	Error            string         `json:"error"`
	HarnessSessionID string         `json:"harness_session_id"`
	Payload          map[string]any `json:"payload"`
}

type sessionLockEntry struct {
	mu sync.Mutex
}

// Service 平台会话服务。
type Service struct {
	store               *state.Store
	provider            platformsandbox.SandboxProvider
	bridge              Bridge
	templates           *templatesvc.Service
	defaultImage        string
	defaultTTL          time.Duration
	envForSession       func(string) map[string]string
	broker              *platformsecret.Broker
	defaultTenant       string
	defaultApp          string
	workspaceRoot       string
	quota               *platformquota.Service
	serializePull       bool
	capabilities        Capabilities
	sandboxHostDataRoot string
	wsLocksMu           sync.Mutex
	wsLocks             map[string]*sync.Mutex

	locksMu sync.Mutex
	locks   map[string]*sync.Mutex

	subsMu sync.Mutex
	subs   map[string]map[chan state.PlatformSessionEvent]struct{}

	listenersMu sync.RWMutex
	listeners   []func(state.PlatformSessionEvent)
}

// NewService 构造 Service。进程重启遗留的非终态 Run 由启动方调用 RecoverStaleRuns 清理。
func NewService(opts Options) *Service {
	if opts.DefaultTenant == "" {
		opts.DefaultTenant = "default"
	}
	if opts.DefaultApp == "" {
		opts.DefaultApp = "default"
	}
	if opts.Provider == nil {
		opts.Provider = platformsandbox.NewLocalProcessProvider(opts.WorkspaceRoot)
	}
	if opts.Capabilities == (Capabilities{}) {
		opts.Capabilities = inferCapabilities(opts.Provider, opts.Bridge)
	}
	s := &Service{
		store:               opts.Store,
		provider:            opts.Provider,
		bridge:              opts.Bridge,
		templates:           opts.Templates,
		defaultImage:        opts.DefaultImage,
		defaultTTL:          opts.DefaultTTL,
		envForSession:       opts.EnvForSession,
		broker:              opts.Broker,
		defaultTenant:       opts.DefaultTenant,
		defaultApp:          opts.DefaultApp,
		workspaceRoot:       opts.WorkspaceRoot,
		quota:               opts.Quota,
		serializePull:       opts.SerializePull,
		capabilities:        opts.Capabilities,
		sandboxHostDataRoot: strings.TrimRight(strings.TrimSpace(opts.SandboxHostDataRoot), "/"),
		wsLocks:             make(map[string]*sync.Mutex),
		locks:               make(map[string]*sync.Mutex),
		subs:                make(map[string]map[chan state.PlatformSessionEvent]struct{}),
	}
	return s
}

// Provider 返回底层计算面 Provider。
func (s *Service) Provider() platformsandbox.SandboxProvider { return s.provider }

// Capabilities 返回当前 harness 后端能力。
func (s *Service) Capabilities() Capabilities { return s.capabilities }

// inferCapabilities 在调用方未显式传 Capabilities 时（如直接构造 Service 的测试），
// 按 Provider 类型与 Bridge 的拉取语义推断默认能力。
func inferCapabilities(provider platformsandbox.SandboxProvider, bridge Bridge) Capabilities {
	caps := Capabilities{Exec: true}
	if provider != nil {
		caps.MultiSession = provider.Name() != "local"
		if _, ok := provider.(platformsandbox.PortEndpointProvider); ok {
			caps.WebUI = true
		}
	}
	if pb, ok := bridge.(interface{ PullMode() bool }); ok && pb.PullMode() {
		caps.PullMode = true
	}
	return caps
}

// CreateSessionOptions 创建会话可选参数。
type CreateSessionOptions struct {
	// WorkspaceKey 持久工作区身份（如渠道群窗口 window_key）：相同 WorkspaceKey 的多次沙箱重建复用同一宿主工作目录与 DSH 会话存储；
	// 为空时按当前平台 session_id 分配独立目录。
	WorkspaceKey string
	ExternalRef  string
	TemplateID   string
	Metadata     map[string]any
	// Image / Entrypoint：未指定 TemplateID 时覆盖默认沙箱镜像与入口命令（传了 TemplateID 则以模板为准，除非显式非空覆盖）。
	Image      string
	Entrypoint []string
	// ExtraEnvFunc 按会话 ID 生成额外环境变量，在模板 env 与 envForSession 之后合并（优先级最高）。
	// 适合注入仅本次会话有效的短期令牌、模型/知识 MCP 连接参数等，不必把密钥写进模板库。
	ExtraEnvFunc func(sessionID string) map[string]string
}

// CreateSession 按 (tenant, app, session_key) 幂等创建/复用会话并准备本地沙箱工作区。
func (s *Service) CreateSession(ctx context.Context, tenantID, appID, sessionKey string, opts CreateSessionOptions) (state.PlatformSession, bool, error) {
	if s.store == nil {
		return state.PlatformSession{}, false, errors.New("platform store not configured")
	}
	tenantID, appID = s.normalizeScope(tenantID, appID)
	// "*" 仅是跨标签授权范围通配符，绝不作为落库标签值。
	if tenantID == "*" {
		tenantID = s.defaultTenant
	}
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return state.PlatformSession{}, false, fmt.Errorf("%w: session_key 必填", ErrInvalidInput)
	}

	// 幂等快速路径：同 key 会话已存在直接返回，不重复检查配额也不重复占用额度。
	if existing, ok, err := s.store.GetPlatformSessionByKey(ctx, tenantID, appID, sessionKey); err != nil {
		return state.PlatformSession{}, false, err
	} else if ok {
		return existing, false, nil
	}

	sessionID := newID("sess")
	spec := platformsandbox.SandboxSpec{
		SessionKey: sessionKey,
		Image:      s.defaultImage,
		TTL:        s.defaultTTL,
		Metadata:   map[string]string{"tenant_id": tenantID, "app_id": appID},
	}
	if opts.TemplateID != "" && s.templates != nil {
		tv, tErr := s.templates.Get(ctx, tenantID, opts.TemplateID)
		if tErr != nil {
			return state.PlatformSession{}, false, tErr
		}
		tspec, rErr := tv.RenderSandboxSpec(sessionKey)
		if rErr != nil {
			return state.PlatformSession{}, false, rErr
		}
		tspec.Metadata = map[string]string{"tenant_id": tenantID, "app_id": appID}
		spec = tspec
	}
	if opts.Image != "" {
		spec.Image = opts.Image
	}
	if len(opts.Entrypoint) > 0 {
		spec.Entrypoint = opts.Entrypoint
	}
	// 远程沙箱外挂持久目录：传了 WorkspaceKey（如渠道群窗口）则跨会话重建共用同一目录，否则按当前平台 session_id 隔离。
	// path.Join 用正斜杠（宿主是 Linux/WSL2），子目录由 Docker 挂载时自动创建；DSH 会话历史目录单独挂到 /opt/dsh-home/sessions（不覆盖 profiles）。
	workspaceDirKey := sessionID
	if root := s.sandboxHostDataRoot; root != "" && s.provider != nil && s.provider.Name() != "local" {
		if wk := strings.TrimSpace(opts.WorkspaceKey); wk != "" {
			workspaceDirKey = SandboxWorkspaceDirName(wk)
		}
		spec.WorkspaceHostPath = path.Join(root, workspaceDirKey)
		if strings.TrimSpace(spec.WorkspaceDir) == "" {
			spec.WorkspaceDir = "/workspace"
		}
		spec.ExtraVolumes = append(spec.ExtraVolumes, platformsandbox.VolumeMountSpec{
			Name:          "dsh-sessions",
			HostPath:      path.Join(root, ".dsh-sessions", workspaceDirKey),
			ContainerPath: "/opt/dsh-home/sessions",
		})
	}
	if s.envForSession != nil {
		if spec.Env == nil {
			spec.Env = map[string]string{}
		}
		for k, v := range s.envForSession(sessionID) {
			if k == "HARNESS_HUB_AGENT_PRESET" && strings.TrimSpace(spec.Env[k]) != "" {
				continue // 模板显式指定的 agent preset 优先于平台默认值
			}
			spec.Env[k] = v
		}
	}
	if opts.ExtraEnvFunc != nil {
		if spec.Env == nil {
			spec.Env = map[string]string{}
		}
		for k, v := range opts.ExtraEnvFunc(sessionID) {
			spec.Env[k] = v
		}
	}

	var q state.PlatformQuota
	if s.quota != nil {
		var qErr error
		q, qErr = s.quota.Effective(ctx, tenantID, appID)
		if qErr != nil {
			return state.PlatformSession{}, false, qErr
		}
	}
	// 规格类限额（TTL/CPU/内存）在落库与启动沙箱前拦截，避免配额拒绝留下垃圾行或空跑容器。
	if err := platformquota.CheckSpec(q, spec); err != nil {
		recordQuotaRejectedMetric(err)
		return state.PlatformSession{}, false, err
	}

	row := state.PlatformSession{
		ID:           sessionID,
		TenantID:     tenantID,
		AppID:        appID,
		SessionKey:   sessionKey,
		ExternalRef:  strings.TrimSpace(opts.ExternalRef),
		TemplateID:   strings.TrimSpace(opts.TemplateID),
		Status:       state.PlatformSessionCreating,
		WorkspaceKey: workspaceDirKey,
		MetadataJSON: marshalMap(opts.Metadata),
	}
	createdRow, created, err := s.store.CreatePlatformSessionWithinQuota(ctx, row, q)
	if err != nil {
		recordQuotaRejectedMetric(err)
		return state.PlatformSession{}, false, err
	}
	if !created {
		return createdRow, false, nil
	}

	// 共享同一外部工作目录时串行挂载：新沙箱启动前确认同工作区的旧沙箱容器已停止，避免两个容器并发写同一目录。
	var unlockWorkspace func()
	if strings.TrimSpace(spec.WorkspaceHostPath) != "" {
		unlockWorkspace = s.lockWorkspaceDir(spec.WorkspaceHostPath)
	}
	var handle *platformsandbox.SandboxHandle
	startBegin := time.Now()
	if unlockWorkspace != nil {
		err = s.reclaimRunningSandboxesInWorkspace(ctx, workspaceDirKey, createdRow.ID)
	}
	if err == nil {
		handle, err = s.provider.Start(ctx, spec)
	}
	if unlockWorkspace != nil {
		unlockWorkspace()
	}
	if err != nil {
		telemetry.PlatformSandboxStartTotal.WithLabelValues(s.provider.Name(), telemetry.ResultError).Inc()
		telemetry.PlatformSessionStartDuration.WithLabelValues(s.provider.Name(), telemetry.ResultError).Observe(time.Since(startBegin).Seconds())
		_, _ = s.store.UpdatePlatformSessionFields(ctx, createdRow.ID, map[string]any{"status": state.PlatformSessionFailed})
		_ = s.emit(ctx, createdRow.ID, "", "session.failed", map[string]any{"error": err.Error()})
		return state.PlatformSession{}, true, err
	}
	ttl := s.sandboxIdleTTL(spec.TTL)
	_ = s.store.CreatePlatformSandboxInstance(ctx, state.PlatformSandboxInstance{
		ID: handle.ID, SessionID: createdRow.ID, Provider: s.provider.Name(), ProviderRef: handle.ID,
		Status: "running", Endpoint: handle.Endpoint, Image: spec.Image,
		ExpiresAt: time.Now().Add(ttl).Unix(),
	})
	s.refreshSandboxGauge(ctx)

	dir := spec.WorkspaceDir
	if h, ok := s.provider.(interface{ WorkspaceDir(string) string }); ok {
		dir = h.WorkspaceDir(handle.ID)
	}
	row, err = s.store.UpdatePlatformSessionFields(ctx, createdRow.ID, map[string]any{
		"status": state.PlatformSessionReady, "sandbox_id": handle.ID, "workspace_dir": dir,
	})
	if err != nil {
		return state.PlatformSession{}, true, err
	}
	_ = s.emit(ctx, row.ID, "", "session.started", map[string]any{"status": row.Status, "sandbox_id": row.SandboxID})
	return row, true, nil
}

// GetSession 获取会话并校验租户归属。
func (s *Service) GetSession(ctx context.Context, tenantID, id string) (state.PlatformSession, error) {
	if s.store == nil {
		return state.PlatformSession{}, errors.New("platform store not configured")
	}
	row, ok, err := s.store.GetPlatformSession(ctx, id)
	if err != nil {
		return state.PlatformSession{}, err
	}
	if !ok || (tenantID != "*" && row.TenantID != s.normalizeTenant(tenantID)) {
		return state.PlatformSession{}, ErrNotFound
	}
	return row, nil
}

// ListSessions 按标签分页查询会话（tenantFilter 为 "*" 或空串时不限标签，appID 同理）。
// tenant_id 在平台内只是不透明隔离标签，列表不过滤 tenants 表是否存在对应行。
func (s *Service) ListSessions(ctx context.Context, tenantFilter, appID, status string, limit, offset int) ([]state.PlatformSession, int64, error) {
	if s.store == nil {
		return nil, 0, errors.New("platform store not configured")
	}
	if tenantFilter == "*" {
		tenantFilter = ""
	}
	if appID == "*" {
		appID = ""
	}
	return s.store.ListPlatformSessionsAdmin(ctx, tenantFilter, strings.TrimSpace(appID), strings.TrimSpace(status), limit, offset)
}

// StopSession 停止会话：取消活动 Run、停止沙箱（保留工作目录文件）。
func (s *Service) StopSession(ctx context.Context, tenantID, id string) (state.PlatformSession, error) {
	row, err := s.GetSession(ctx, tenantID, id)
	if err != nil {
		return state.PlatformSession{}, err
	}
	if row.Status == state.PlatformSessionStopped {
		return row, nil
	}
	runs, err := s.store.ListActivePlatformRuns(ctx, row.ID)
	if err != nil {
		return state.PlatformSession{}, err
	}
	for _, r := range runs {
		_, _ = s.store.UpdatePlatformRunFields(ctx, r.ID, map[string]any{
			"status": state.PlatformRunCancelled, "finished_at": time.Now().Unix(), "error": "session stopped",
		})
		_ = s.emit(ctx, row.ID, r.ID, "run.cancelled", map[string]any{"reason": "session stopped"})
	}
	if row.SandboxID != "" {
		if err := s.provider.Stop(ctx, row.SandboxID); err != nil {
			logutil.Warn("平台停止沙箱失败", "session_id", row.ID, "sandbox_id", row.SandboxID, "err", err)
		}
		_ = s.store.MarkPlatformSandboxStopped(ctx, row.SandboxID, "session_stop")
		s.refreshSandboxGauge(ctx)
	}
	row, err = s.store.UpdatePlatformSessionFields(ctx, row.ID, map[string]any{"status": state.PlatformSessionStopped})
	if err != nil {
		return state.PlatformSession{}, err
	}
	_ = s.store.AppendPlatformUsageRecord(ctx, state.PlatformUsageRecord{
		TenantID: row.TenantID, AppID: row.AppID, SessionID: row.ID,
		Metric: "session.duration_seconds", Value: float64(max64(0, time.Now().Unix()-row.CreatedAt)), Unit: "seconds",
	})
	_ = s.emit(ctx, row.ID, "", "session.stopped", map[string]any{"status": state.PlatformSessionStopped})
	return row, nil
}

// CreateRun 在会话下创建 Run（单会话串行队列投递）；同 idempotency_key 幂等返回已有 Run。
func (s *Service) CreateRun(ctx context.Context, tenantID, sessionID string, input map[string]any, idempotencyKey string) (state.PlatformRun, bool, error) {
	sess, err := s.GetSession(ctx, tenantID, sessionID)
	if err != nil {
		return state.PlatformRun{}, false, err
	}
	if sess.Status == state.PlatformSessionStopped || sess.Status == state.PlatformSessionStopping || sess.Status == state.PlatformSessionFailed {
		return state.PlatformRun{}, false, ErrSessionClosed
	}
	// P5：被停用的租户/App 即使存在未关闭会话也不再接受新 Run。
	if tenant, ok, err := s.store.GetPlatformTenant(sess.TenantID); err == nil && ok && tenant.Status != "active" {
		return state.PlatformRun{}, false, &state.PlatformScopeInactiveError{Scope: "tenant", ID: sess.TenantID}
	}
	if app, ok, err := s.store.GetPlatformApp(sess.TenantID, sess.AppID); err == nil && ok && app.Status != "active" {
		return state.PlatformRun{}, false, &state.PlatformScopeInactiveError{Scope: "app", ID: sess.AppID}
	}
	if strings.TrimSpace(extractPrompt(input)) == "" {
		return state.PlatformRun{}, false, fmt.Errorf("%w: input.message 或 input.prompt 必填", ErrInvalidInput)
	}
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	run := state.PlatformRun{
		ID:             newID("run"),
		SessionID:      sess.ID,
		Status:         state.PlatformRunQueued,
		InputJSON:      string(mustMarshal(input)),
		IdempotencyKey: idempotencyKey,
	}
	row, created, err := s.store.CreatePlatformRun(ctx, run)
	if err != nil {
		return state.PlatformRun{}, false, err
	}
	if created {
		_ = s.emit(ctx, sess.ID, row.ID, "run.queued", map[string]any{"run_id": row.ID})
		s.touchSandboxActivity(sess.ID)
		go s.pump(context.Background(), sess.ID)
	}
	return row, created, nil
}

// GetRun 获取 Run 并校验租户归属。
func (s *Service) GetRun(ctx context.Context, tenantID, runID string) (state.PlatformRun, error) {
	if s.store == nil {
		return state.PlatformRun{}, errors.New("platform store not configured")
	}
	run, ok, err := s.store.GetPlatformRun(ctx, runID)
	if err != nil {
		return state.PlatformRun{}, err
	}
	if !ok {
		return state.PlatformRun{}, ErrNotFound
	}
	sess, ok, err := s.store.GetPlatformSession(ctx, run.SessionID)
	if err != nil {
		return state.PlatformRun{}, err
	}
	if !ok || (tenantID != "*" && sess.TenantID != s.normalizeTenant(tenantID)) {
		return state.PlatformRun{}, ErrNotFound
	}
	return run, nil
}

// CancelRun 取消未完成的 Run（幂等：终态 Run 直接返回）。
func (s *Service) CancelRun(ctx context.Context, tenantID, runID string) (state.PlatformRun, error) {
	run, err := s.GetRun(ctx, tenantID, runID)
	if err != nil {
		return state.PlatformRun{}, err
	}
	if isTerminalRun(run.Status) {
		return run, nil
	}
	row, err := s.store.UpdatePlatformRunFields(ctx, run.ID, map[string]any{
		"status": state.PlatformRunCancelled, "finished_at": time.Now().Unix(), "error": "cancelled by caller",
	})
	if err != nil {
		return state.PlatformRun{}, err
	}
	telemetry.PlatformRunsFinishedTotal.WithLabelValues("cancelled").Inc()
	_, _ = s.store.UpdatePlatformSessionFields(ctx, row.SessionID, map[string]any{"status": state.PlatformSessionIdle})
	_ = s.emit(ctx, row.SessionID, row.ID, "run.cancelled", map[string]any{"reason": "cancelled by caller"})
	if s.bridge != nil {
		if err := s.bridge.CancelRun(ctx, row.SessionID, row.ID); err != nil {
			logutil.Warn("平台通知插件取消 Run 失败", "run_id", row.ID, "err", err)
		}
	}
	go s.pump(context.Background(), row.SessionID)
	return row, nil
}

// WaitRun 等待 Run 进入终态或 ctx 超时/取消，返回最新 Run 状态。
func (s *Service) WaitRun(ctx context.Context, tenantID, runID string) (state.PlatformRun, error) {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		run, err := s.GetRun(ctx, tenantID, runID)
		if err != nil {
			return state.PlatformRun{}, err
		}
		if isTerminalRun(run.Status) {
			return run, nil
		}
		select {
		case <-ctx.Done():
			return run, ctx.Err()
		case <-ticker.C:
		}
	}
}

// HandleBridgeEvent 处理插件回传的会话/Run 事件（经 /internal/platform/events 调用）。
func (s *Service) HandleBridgeEvent(ctx context.Context, ev BridgeEvent) error {
	if s.store == nil {
		return errors.New("platform store not configured")
	}
	ev.SessionID = strings.TrimSpace(ev.SessionID)
	ev.RunID = strings.TrimSpace(ev.RunID)
	if ev.SessionID == "" || ev.RunID == "" || ev.Type == "" {
		return fmt.Errorf("%w: session_id、run_id、type 必填", ErrInvalidInput)
	}
	run, ok, err := s.store.GetPlatformRun(ctx, ev.RunID)
	if err != nil {
		return err
	}
	if !ok || run.SessionID != ev.SessionID {
		return fmt.Errorf("%w: run 不存在或与 session 不匹配", ErrNotFound)
	}
	// 已取消/已完成的 Run 忽略迟到状态事件，保证终态不被覆盖。
	// 沙箱有实际执行事件（模型输出/工具调用/回复）视为活跃，触发节流空闲续期。
	s.touchSandboxActivity(ev.SessionID)
	// reply 例外：它是会话输出而非状态迁移——子代理异步完成后的汇报轮次发生在首轮 Run 终态之后，
	// 只要 run_id 属于本会话（上面已校验归属），允许挂在终态 Run 下写入会话事件流。
	if ev.Type == EventTypeReply {
		text := strings.TrimSpace(ev.Text)
		if text == "" {
			if p, ok := ev.Payload["text"].(string); ok {
				text = strings.TrimSpace(p)
			}
		}
		if text == "" {
			return fmt.Errorf("%w: reply 事件的 text 不能为空", ErrInvalidInput)
		}
		payload := mergePayload(ev.Payload, nil)
		payload["text"] = text
		return s.emit(ctx, ev.SessionID, ev.RunID, EventTypeReply, payload)
	}
	if isTerminalRun(run.Status) {
		return nil
	}

	if ev.HarnessSessionID != "" {
		_, _ = s.store.UpdatePlatformSessionFields(ctx, ev.SessionID, map[string]any{"harness_session_id": ev.HarnessSessionID})
	}

	switch ev.Type {
	case "message", "message.delta":
		payload := mergePayload(ev.Payload, map[string]any{"text": ev.Text})
		return s.emit(ctx, ev.SessionID, ev.RunID, "message.delta", payload)
	case "tool.called":
		payload := mergePayload(ev.Payload, nil)
		if _, ok := payload["name"]; !ok && ev.Text != "" {
			payload["name"] = ev.Text
		}
		return s.emit(ctx, ev.SessionID, ev.RunID, "tool.called", payload)
	case "run.completed":
		result := mergePayload(ev.Payload, map[string]any{"text": ev.Text})
		updatedRun, err := s.store.UpdatePlatformRunFields(ctx, ev.RunID, map[string]any{
			"status": state.PlatformRunCompleted, "result_json": string(mustMarshal(result)),
			"finished_at": time.Now().Unix(), "error": "",
		})
		if err != nil {
			return err
		}
		_, _ = s.store.UpdatePlatformSessionFields(ctx, ev.SessionID, map[string]any{"status": state.PlatformSessionIdle})
		if err := s.emit(ctx, ev.SessionID, ev.RunID, "run.completed", result); err != nil {
			return err
		}
		telemetry.PlatformRunsFinishedTotal.WithLabelValues("completed").Inc()
		s.recordRunUsage(updatedRun)
		go s.pump(context.Background(), ev.SessionID)
		return nil
	case "run.failed":
		msg := strings.TrimSpace(ev.Error)
		if msg == "" {
			msg = fmt.Sprint(ev.Payload["error"])
		}
		payload := mergePayload(ev.Payload, map[string]any{"error": msg})
		updatedRun, err := s.store.UpdatePlatformRunFields(ctx, ev.RunID, map[string]any{
			"status": state.PlatformRunFailed, "error": msg,
			"result_json": string(mustMarshal(payload)), "finished_at": time.Now().Unix(),
		})
		if err != nil {
			return err
		}
		_, _ = s.store.UpdatePlatformSessionFields(ctx, ev.SessionID, map[string]any{"status": state.PlatformSessionIdle})
		if err := s.emit(ctx, ev.SessionID, ev.RunID, "run.failed", payload); err != nil {
			return err
		}
		telemetry.PlatformRunsFinishedTotal.WithLabelValues("failed").Inc()
		s.recordRunUsage(updatedRun)
		go s.pump(context.Background(), ev.SessionID)
		return nil
	default:
		return s.emit(ctx, ev.SessionID, ev.RunID, ev.Type, mergePayload(ev.Payload, nil))
	}
}

// ListEvents 按 seq 回放会话事件（供 SSE 断点续传）。
func (s *Service) ListEvents(ctx context.Context, tenantID, sessionID string, afterSeq int64, runID string, limit int) ([]state.PlatformSessionEvent, error) {
	sess, err := s.GetSession(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	return s.store.ListPlatformSessionEvents(ctx, sess.ID, afterSeq, runID, limit)
}

// SubscribeEvents 订阅会话实时事件；返回的 cancel 必须调用以释放订阅。
func (s *Service) SubscribeEvents(sessionID string) (<-chan state.PlatformSessionEvent, func()) {
	ch := make(chan state.PlatformSessionEvent, 256)
	s.subsMu.Lock()
	if s.subs[sessionID] == nil {
		s.subs[sessionID] = make(map[chan state.PlatformSessionEvent]struct{})
	}
	s.subs[sessionID][ch] = struct{}{}
	s.subsMu.Unlock()

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			s.subsMu.Lock()
			delete(s.subs[sessionID], ch)
			if len(s.subs[sessionID]) == 0 {
				delete(s.subs, sessionID)
			}
			close(ch)
			s.subsMu.Unlock()
		})
	}
	return ch, cancel
}

func (s *Service) emit(ctx context.Context, sessionID, runID, typ string, payload map[string]any) error {
	ev, err := s.store.AppendPlatformSessionEvent(ctx, sessionID, runID, typ, string(mustMarshal(payload)))
	if err != nil {
		logutil.Warn("平台事件落库失败", "session_id", sessionID, "type", typ, "err", err)
		return err
	}
	telemetry.PlatformEventsTotal.WithLabelValues(telemetry.PlatformEventTypeLabel(typ)).Inc()
	s.subsMu.Lock()
	for ch := range s.subs[sessionID] {
		select {
		case ch <- ev:
		default:
			logutil.Warn("平台事件订阅者缓冲已满，丢弃实时事件（客户端可通过 seq 回放补齐）", "session_id", sessionID)
		}
	}
	s.subsMu.Unlock()

	s.listenersMu.RLock()
	listeners := append([]func(state.PlatformSessionEvent){}, s.listeners...)
	s.listenersMu.RUnlock()
	for _, fn := range listeners {
		go fn(ev)
	}
	return nil
}

// AddEventListener 注册平台事件监听器（如 Webhook 投递器）；回调异步执行，不阻塞事件写入。
func (s *Service) AddEventListener(fn func(state.PlatformSessionEvent)) {
	if fn == nil {
		return
	}
	s.listenersMu.Lock()
	s.listeners = append(s.listeners, fn)
	s.listenersMu.Unlock()
}

func (s *Service) recordRunUsage(run state.PlatformRun) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	sess, ok, err := s.store.GetPlatformSession(ctx, run.SessionID)
	if err != nil || !ok {
		return
	}
	_ = s.store.AppendPlatformUsageRecord(ctx, state.PlatformUsageRecord{
		TenantID: sess.TenantID, AppID: sess.AppID, SessionID: sess.ID, Metric: "run", Value: 1, Unit: "count",
	})
	if run.StartedAt > 0 && run.FinishedAt >= run.StartedAt {
		_ = s.store.AppendPlatformUsageRecord(ctx, state.PlatformUsageRecord{
			TenantID: sess.TenantID, AppID: sess.AppID, SessionID: sess.ID,
			Metric: "run.duration_seconds", Value: float64(run.FinishedAt - run.StartedAt), Unit: "seconds",
		})
	}
}

func (s *Service) pump(ctx context.Context, sessionID string) {
	// 拉取模式（远程沙箱内插件主动轮询领取）：Run 保持 queued 直到被领取。
	if pb, ok := s.bridge.(interface{ PullMode() bool }); ok && pb.PullMode() {
		return
	}
	m := s.sessionLock(sessionID)
	m.Lock()
	defer m.Unlock()

	for {
		active, err := s.store.ListActivePlatformRuns(ctx, sessionID)
		if err != nil {
			return
		}
		var next *state.PlatformRun
		hasRunning := false
		for i := range active {
			switch active[i].Status {
			case state.PlatformRunRunning, state.PlatformRunWaiting:
				hasRunning = true
			case state.PlatformRunQueued:
				if next == nil {
					next = &active[i]
				}
			}
		}
		if hasRunning || next == nil {
			return
		}
		sess, ok, err := s.store.GetPlatformSession(ctx, sessionID)
		if err != nil || !ok || sess.Status == state.PlatformSessionStopped || sess.Status == state.PlatformSessionFailed {
			return
		}
		run, err := s.store.UpdatePlatformRunFields(ctx, next.ID, map[string]any{
			"status": state.PlatformRunRunning, "started_at": time.Now().Unix(),
		})
		if err != nil {
			return
		}
		_, _ = s.store.UpdatePlatformSessionFields(ctx, sessionID, map[string]any{"status": state.PlatformSessionRunning})
		_ = s.emit(ctx, sessionID, run.ID, "run.started", map[string]any{"run_id": run.ID})

		var input map[string]any
		_ = json.Unmarshal([]byte(run.InputJSON), &input)
		req := BridgeRunRequest{
			RunID:            run.ID,
			SessionID:        sessionID,
			HarnessSessionID: sess.HarnessSessionID,
			Prompt:           extractPrompt(input),
			WorkspaceDir:     sess.WorkspaceDir,
			Metadata:         mapStringAny(input, "metadata"),
		}
		if s.bridge == nil {
			err = errors.New("平台 Bridge 未配置")
		} else {
			var resp BridgeRunResponse
			resp, err = s.bridge.SubmitRun(ctx, req)
			if err == nil && resp.HarnessSessionID != "" {
				_, _ = s.store.UpdatePlatformSessionFields(ctx, sessionID, map[string]any{"harness_session_id": resp.HarnessSessionID})
			}
		}
		if err != nil {
			_, _ = s.store.UpdatePlatformRunFields(ctx, run.ID, map[string]any{
				"status": state.PlatformRunFailed, "error": err.Error(), "finished_at": time.Now().Unix(),
			})
			_, _ = s.store.UpdatePlatformSessionFields(ctx, sessionID, map[string]any{"status": state.PlatformSessionIdle})
			_ = s.emit(ctx, sessionID, run.ID, "run.failed", map[string]any{"error": err.Error()})
			continue
		}
		return
	}
}

// ClaimResult 沙箱内插件领取到的待执行 Run。
type ClaimResult struct {
	RunID            string `json:"run_id"`
	SessionID        string `json:"session_id"`
	Prompt           string `json:"prompt"`
	Cwd              string `json:"cwd,omitempty"`
	HarnessSessionID string `json:"harness_session_id,omitempty"`
	// Kind / Input 透传 Run input（如 kind="channel_task" 时携带 input.channel 与 input.channel_payload 原始渠道任务载荷）。
	Kind  string         `json:"kind,omitempty"`
	Input map[string]any `json:"input,omitempty"`
}

// ClaimNextRun 原子领取会话的下一个 queued Run 并置为 running（拉取模式桥接核心）。
func (s *Service) ClaimNextRun(ctx context.Context, sessionID string) (ClaimResult, bool, error) {
	if s.store == nil {
		return ClaimResult{}, false, errors.New("platform store not configured")
	}
	sess, ok, err := s.store.GetPlatformSession(ctx, sessionID)
	if err != nil || !ok {
		return ClaimResult{}, false, ErrNotFound
	}
	if sess.Status == state.PlatformSessionStopped || sess.Status == state.PlatformSessionFailed {
		return ClaimResult{}, false, nil
	}
	var run state.PlatformRun
	if s.serializePull {
		run, ok, err = s.store.ClaimNextQueuedPlatformRunIfIdle(ctx, sessionID)
	} else {
		run, ok, err = s.store.ClaimNextQueuedPlatformRun(ctx, sessionID)
	}
	if err != nil || !ok {
		return ClaimResult{}, false, err
	}
	_, _ = s.store.UpdatePlatformSessionFields(ctx, sessionID, map[string]any{"status": state.PlatformSessionRunning})
	_ = s.emit(ctx, sessionID, run.ID, "run.started", map[string]any{"run_id": run.ID})
	s.touchSandboxActivity(sessionID)
	var input map[string]any
	_ = json.Unmarshal([]byte(run.InputJSON), &input)
	kind, _ := input["kind"].(string)
	return ClaimResult{
		RunID: run.ID, SessionID: sessionID, Prompt: extractPrompt(input),
		Cwd: sess.WorkspaceDir, HarnessSessionID: sess.HarnessSessionID,
		Kind: strings.TrimSpace(kind), Input: input,
	}, true, nil
}

// RecoverOrphanSandboxes 启动时巡检 DB 中标记 running 的沙箱：后端已消失则修正台账；会话已终止但沙箱仍活着则销毁回收。
func (s *Service) RecoverOrphanSandboxes(ctx context.Context) {
	if s.store == nil {
		return
	}
	rows, err := s.store.ListRunningPlatformSandboxInstances(ctx)
	if err != nil {
		return
	}
	for _, inst := range rows {
		st, sErr := s.provider.Status(ctx, inst.ProviderRef)
		if sErr != nil || st.State != "running" {
			_ = s.store.MarkPlatformSandboxStopped(ctx, inst.ID, "provider_not_running")
			continue
		}
		sess, ok, err := s.store.GetPlatformSession(ctx, inst.SessionID)
		if err != nil || !ok || sess.Status == state.PlatformSessionStopped || sess.Status == state.PlatformSessionFailed {
			if err := s.provider.Stop(ctx, inst.ProviderRef); err == nil {
				_ = s.store.MarkPlatformSandboxStopped(ctx, inst.ID, "orphan_session_inactive")
			}
		}
	}
}

// RecoverStaleRuns 控制面启动时把上次遗留的非终态本地 Run 标记为 failed（不做断点恢复）。
func (s *Service) RecoverStaleRuns(ctx context.Context) {
	if s.store == nil {
		return
	}
	runs, err := s.store.ListNonTerminalPlatformRuns(ctx)
	if err != nil || len(runs) == 0 {
		return
	}
	for _, r := range runs {
		_, _ = s.store.UpdatePlatformRunFields(ctx, r.ID, map[string]any{
			"status": state.PlatformRunFailed, "error": "控制面重启，未完成的本地 Run 已终止",
			"finished_at": time.Now().Unix(),
		})
		_, _ = s.store.UpdatePlatformSessionFields(ctx, r.SessionID, map[string]any{"status": state.PlatformSessionIdle})
		_ = s.emit(ctx, r.SessionID, r.ID, "run.failed", map[string]any{"error": "控制面重启中断"})
	}
}

func (s *Service) sessionLock(sessionID string) *sync.Mutex {
	s.locksMu.Lock()
	defer s.locksMu.Unlock()
	if l := s.locks[sessionID]; l != nil {
		return l
	}
	l := &sync.Mutex{}
	s.locks[sessionID] = l
	return l
}

func (s *Service) normalizeTenant(t string) string {
	if strings.TrimSpace(t) == "" {
		return s.defaultTenant
	}
	return t
}

func (s *Service) normalizeScope(t, a string) (string, string) {
	t = s.normalizeTenant(t)
	if strings.TrimSpace(a) == "" {
		a = s.defaultApp
	}
	return t, a
}

func extractPrompt(input map[string]any) string {
	for _, k := range []string{"message", "prompt", "input"} {
		if v, ok := input[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	if nested, ok := input["input"].(map[string]any); ok {
		return extractPrompt(nested)
	}
	return ""
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func isTerminalRun(status string) bool {
	switch status {
	case state.PlatformRunCompleted, state.PlatformRunFailed, state.PlatformRunCancelled:
		return true
	}
	return false
}

func marshalMap(m map[string]any) string {
	if len(m) == 0 {
		return "{}"
	}
	return string(mustMarshal(m))
}

func mustMarshal(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte("{}")
	}
	return b
}

func mergePayload(base, extra map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(extra))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func mapStringAny(m map[string]any, key string) map[string]any {
	if v, ok := m[key].(map[string]any); ok {
		return v
	}
	return nil
}

func recordQuotaRejectedMetric(err error) {
	var qe *state.PlatformQuotaExceededError
	if errors.As(err, &qe) {
		telemetry.PlatformQuotaRejectedTotal.WithLabelValues(telemetry.PlatformQuotaResourceLabel(qe.Resource)).Inc()
	}
}

func (s *Service) refreshSandboxGauge(ctx context.Context) {
	if s.store == nil {
		return
	}
	rows, err := s.store.ListRunningPlatformSandboxInstances(ctx)
	if err == nil {
		telemetry.PlatformSandboxRunning.Set(float64(len(rows)))
	}
}
