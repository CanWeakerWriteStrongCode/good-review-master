package app

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"good-review-master/config"
	"good-review-master/logutil"
	platformsandbox "good-review-master/platform/sandbox"
	platformsession "good-review-master/platform/session"
	"good-review-master/speech"
	"good-review-master/state"
	"good-review-master/workspace"
)

// ChannelAdapter 是通讯平台渠道适配层接口：通用任务桥接层只负责
// 「渠道任务 → 平台 Session（远程沙箱内完整 Super Agent）」的公共流程，
// 渠道命名、群窗口键、会话映射键、绑定元数据与幂等键由具体渠道实现提供。
type ChannelAdapter interface {
	Name() string
	// WindowKey 返回渠道群窗口的稳定键：<channel>:<workspace_id>:<group_id>。
	// workspace_id 标识机器人账号、group_id 标识该账号下的群；同一窗口跨沙箱重建保持不变，
	// 写入平台会话的 external_ref 与元数据 channel_window_key，用于查找/复用最近活跃会话。
	WindowKey(workspaceID, groupID string) string
	// SessionKey 返回新建平台会话的幂等键（每次新建会话唯一），由群窗口键 + 时间戳派生。
	SessionKey(workspaceID, groupID string, ts int64) string
	// BindingMetadata 生成平台会话绑定元数据（供 pst_ 令牌 scope 校验使用）。
	BindingMetadata(payload map[string]any) map[string]any
	// IdempotencyKey 根据渠道入站载荷生成 Run 幂等键（无可幂等来源时返回空）。
	IdempotencyKey(payload map[string]any) string
	// Send 把一条回复消息投递到该渠道的指定窗口（出站能力，由平台 reply 事件触发或应用内部调用）。
	Send(ctx context.Context, out ChannelOutbound) error
}

// ChannelOutbound 渠道无关的回复消息；ReplyTo / Mention 可为短引用（m<id> / u<id>）或平台 ID，由渠道实现解析。
type ChannelOutbound struct {
	WorkspaceID string
	GroupID     string
	Text        string
	ReplyTo     string
	Mention     string
}

// good-review 作为应用接入 Harness Hub 平台时直接传自己的租户与应用名（应用侧固定身份，不放配置）。
const (
	goodReviewTenantID = "default"
	goodReviewAppID    = "good-review"
)

// ChannelWindowKey 生成渠道群窗口的稳定键：<channel>:<workspace_id>:<group_id>。
// 它是「哪个机器人账号(workspace)下的哪个群」的显式标识，也是平台会话 external_ref 的取值。
func ChannelWindowKey(channel, workspaceID, groupID string) string {
	return fmt.Sprintf("%s:%s:%s", channel, workspaceID, groupID)
}

// ChannelInboundTask 是渠道适配层归一化后的入站任务指令。
type ChannelInboundTask struct {
	Channel     string
	WorkspaceID string
	GroupID     string
	Command     string
	Text        string
	Payload     map[string]any
}

type channelTaskBridge struct {
	cfg        config.Snapshot
	adapter    ChannelAdapter
	workspaces *workspace.Manager
	getSvc     func() (*platformsession.Service, error)
}

func newChannelTaskBridge(
	adapter ChannelAdapter,
	cfg config.Snapshot,
	workspaces *workspace.Manager,
	getSvc func() (*platformsession.Service, error),
) *channelTaskBridge {
	return &channelTaskBridge{cfg: cfg, adapter: adapter, workspaces: workspaces, getSvc: getSvc}
}

// Submit 把通讯平台任务指令桥接到平台 Session：按渠道窗口复用/新建会话，
// 创建 kind=channel_task 的平台 Run 交给沙箱内插件拉取执行。
func (b *channelTaskBridge) Submit(ctx context.Context, in ChannelInboundTask) error {
	if strings.TrimSpace(b.cfg().Platform.PublicBaseURL) == "" {
		return fmt.Errorf("未配置 platform.public_base_url（沙箱内插件需要靠它回连控制面）")
	}
	svc, err := b.getSvc()
	if err != nil || svc == nil {
		return fmt.Errorf("%w（平台会话服务未就绪：%v）", speech.ErrSubAgentDown, err)
	}
	// 能力校验：远程沙箱任务需要「每会话独立隔离实例 + 沙箱侧拉取 Run」能力的后端。
	if caps := svc.Capabilities(); !caps.MultiSession || !caps.PullMode {
		return fmt.Errorf("%w（当前平台后端 %s 不支持远程沙箱任务：需要多会话隔离与拉取模式）",
			speech.ErrSubAgentDown, svc.Provider().Name())
	}
	st := b.workspaces.StateStore()
	if st != nil {
		_ = st.EnsurePlatformDefaults(goodReviewTenantID, goodReviewAppID)
	}
	tenant := goodReviewTenantID

	createCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	sess, err := ensureChannelPlatformSession(createCtx, svc, st, *b.cfg(), b.adapter, in)
	cancel()
	if err != nil {
		logutil.Warn("通讯平台会话准备失败",
			"channel", in.Channel, "workspace_id", in.WorkspaceID, "group_id", in.GroupID, "err", err)
		return fmt.Errorf("%w（平台沙箱启动失败：%v）", speech.ErrSubAgentDown, err)
	}

	input := map[string]any{
		"kind":            "channel_task",
		"prompt":          strings.TrimSpace(in.Command + " " + in.Text),
		"channel":         in.Channel,
		"channel_payload": in.Payload,
	}
	run, _, err := svc.CreateRun(context.Background(), tenant, sess.ID, input, b.adapter.IdempotencyKey(in.Payload))
	if err != nil {
		return fmt.Errorf("%w（平台 Run 创建失败：%v）", speech.ErrSubAgentDown, err)
	}
	go watchPlatformRun(svc, tenant, sess.ID, run.ID, platformRunWatchdog)
	return nil
}

// platformRunWatchdog 是渠道平台 Run 的单轮终态兜底超时：正常时首轮 turn 很快完成并回传 run.completed；
// 若沙箱内插件崩溃或丢失结束事件，超时后把卡住的 Run 标记失败，避免单会话串行队列永久阻塞。
const platformRunWatchdog = 20 * time.Minute

func watchPlatformRun(svc *platformsession.Service, tenant, sessionID, runID string, timeout time.Duration) {
	if timeout <= 0 {
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	<-timer.C
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	run, err := svc.GetRun(ctx, tenant, runID)
	if err != nil || run.Status == state.PlatformRunCompleted || run.Status == state.PlatformRunFailed || run.Status == state.PlatformRunCancelled {
		return
	}
	_ = svc.HandleBridgeEvent(ctx, platformsession.BridgeEvent{
		SessionID: sessionID, RunID: runID, Type: "run.failed",
		Error: fmt.Sprintf("平台任务超过 %v 未收到终态回调，按超时失败处理", timeout),
	})
}

func ensureChannelPlatformSession(
	ctx context.Context,
	svc *platformsession.Service,
	st *state.Store,
	cfg config.Config,
	adapter ChannelAdapter,
	in ChannelInboundTask,
) (state.PlatformSession, error) {
	tenant := goodReviewTenantID
	appID := goodReviewAppID
	windowKey := adapter.WindowKey(in.WorkspaceID, in.GroupID)
	if st != nil {
		existing, ok, err := st.FindLatestActivePlatformSessionByExternalRef(ctx, tenant, windowKey)
		if err != nil {
			return state.PlatformSession{}, err
		}
		if ok {
			if channelSandboxAlive(ctx, svc, st, existing) {
				return existing, nil
			}
			// 沙箱已空闲过期或被回收：停掉旧会话清理台账，再新建会话（新会话会复用同一窗口的工作目录）。
			_, _ = svc.StopSession(ctx, tenant, existing.ID)
		}
	}

	image := strings.TrimSpace(cfg.AppHarness.ChannelTaskImage)
	opts := platformsession.CreateSessionOptions{
		WorkspaceKey: windowKey,
		ExternalRef:  windowKey,
		TemplateID:   strings.TrimSpace(cfg.AppHarness.ChannelTaskTemplateID),
		Metadata:     adapter.BindingMetadata(in.Payload),
	}
	if opts.TemplateID == "" {
		if image != "" {
			opts.Image = image
		}
		// OpenSandbox Docker runtime 下 entrypoint 为空会默认跑 tail -f /dev/null，必须显式指定入口脚本。
		opts.Entrypoint = []string{"/usr/local/bin/harness-entrypoint.sh"}
	}
	opts.ExtraEnvFunc = func(sessionID string) map[string]string {
		return channelSessionEnv(cfg, svc, sessionID)
	}

	sessionKey := adapter.SessionKey(in.WorkspaceID, in.GroupID, time.Now().UnixNano())
	row, _, err := svc.CreateSession(ctx, tenant, appID, sessionKey, opts)
	return row, err
}

// channelSessionEnv 是渠道绑定会话的通用沙箱环境注入（模型网关、MCP 与 agent preset）。
// 平台层统一使用 HARNESS_HUB_ 前缀。
func channelSessionEnv(cfg config.Config, svc *platformsession.Service, sessionID string) map[string]string {
	publicBase := cfg.Platform.PublicBaseURL
	llmSource := cfg.LLMConfig.APIBase
	if override := strings.TrimSpace(cfg.Platform.SandboxLLMBaseURL); override != "" {
		llmSource = override
	}
	llmBase := rewriteSandboxReachableURL(llmSource, publicBase)
	llmModel := cfg.LLMConfig.ModelName
	mcpURL := sandboxMCPURL(cfg.AppHarness.MCPListenAddr, publicBase)
	mcpToken := svc.IssueInternalToken(sessionID, platformsession.SandboxInternalTokenTTL)
	contextWindow := strconvItoa(cfg.LLMConfig.ContextWindow)
	if contextWindow == "" {
		contextWindow = "32768"
	}
	effort := strings.TrimSpace(cfg.LLMConfig.ReasoningEffort)
	if effort == "" {
		effort = "off"
	}
	out := map[string]string{
		"HARNESS_HUB_SESSION_CWD":          "/workspace",
		"HARNESS_HUB_AGENT_PRESET":         cfg.AppHarness.AgentPreset,
		"HARNESS_HUB_MCP_URL":              mcpURL,
		"HARNESS_HUB_MCP_TOKEN":            mcpToken,
		"HARNESS_HUB_LLM_CONTEXT_WINDOW":   contextWindow,
		"HARNESS_HUB_LLM_REASONING_EFFORT": effort,
	}
	if llmBase != "" {
		out["HARNESS_HUB_LLM_API_BASE"] = llmBase
	}
	if llmModel != "" {
		out["HARNESS_HUB_LLM_MODEL"] = llmModel
	}
	// 模型真实 Key 绝不写入沙箱环境变量：统一放占位值，由 OpenSandbox Credential Vault 出站代理注入。
	out["HARNESS_HUB_LLM_API_KEY"] = platformsandbox.PlaceholderSecretValue
	return out
}

func channelSandboxAlive(ctx context.Context, svc *platformsession.Service, st *state.Store, sess state.PlatformSession) bool {
	if strings.TrimSpace(sess.SandboxID) == "" {
		return false
	}
	inst, ok, err := st.GetActivePlatformSandboxForSession(ctx, sess.ID)
	if err != nil || !ok || inst.Status != "running" {
		return false
	}
	// 只看空闲到期时间 expires_at（随任务活动滑动续期），不再按启动总时长一刀切。
	if inst.ExpiresAt <= 0 || time.Now().Unix() >= inst.ExpiresAt {
		return false
	}
	stStatus, err := svc.Provider().Status(ctx, sess.SandboxID)
	if err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(stStatus.State), "running")
}

func platformPublicHost(publicBaseURL string) string {
	u, err := url.Parse(strings.TrimSpace(publicBaseURL))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	return u.Hostname()
}

// rewriteSandboxReachableURL 把指向本机回环（127.0.0.1/localhost/0.0.0.0）的服务地址改写成 public_base_url 的主机，
// 使远程沙箱容器能访问 Windows/WSL 宿主上的模型或 MCP 服务（端口保持原服务端口不变）。
func rewriteSandboxReachableURL(rawURL, publicBaseURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	host := platformPublicHost(publicBaseURL)
	if rawURL == "" || host == "" {
		return rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return rawURL
	}
	switch strings.ToLower(u.Hostname()) {
	case "127.0.0.1", "localhost", "0.0.0.0", "::1":
		port := u.Port()
		if port != "" {
			u.Host = net.JoinHostPort(host, port)
		} else {
			u.Host = host
		}
	}
	return u.String()
}

func sandboxMCPURL(mcpListenAddr, publicBaseURL string) string {
	host := platformPublicHost(publicBaseURL)
	if host == "" {
		return ""
	}
	_, port, err := net.SplitHostPort(strings.TrimSpace(mcpListenAddr))
	if err != nil || port == "" {
		port = "19100"
	}
	return "http://" + net.JoinHostPort(host, port) + "/mcp"
}

func strconvItoa(v int) string {
	if v <= 0 {
		return ""
	}
	return strconv.Itoa(v)
}
