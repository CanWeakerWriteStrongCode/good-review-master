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
	"good-review-master/onebot"
	platformsession "good-review-master/platform/session"
	"good-review-master/speech"
	"good-review-master/state"
	"good-review-master/workspace"
)

// newPlatformQQTaskBridge 把 QQ 群任务指令桥接到平台 Session（OpenSandbox 远程沙箱内的完整 Super Agent）。
//
// 映射策略：每个 (tenant, workspace_id, group_id) 绑定一个活跃平台 Session（external_ref = qq:<ws>:<group>）。
// 会话对应沙箱仍在运行且未超过 TTL 时直接复用（沙箱内复用同一 QQ 根会话上下文）；
// 沙箱已过期/被回收/会话已停止时，自动停掉旧记录并新建一个平台 Session 与新沙箱，保证任务不丢投递。
// 群内的回复与任务状态流转由沙箱内插件直接通过 /internal/qq/*、/internal/tasks/* 完成（使用会话级 pst_ 短期令牌）。
func newPlatformQQTaskBridge(
	cfg config.Snapshot,
	workspaces *workspace.Manager,
	getSvc func() (*platformsession.Service, error),
) speech.TaskBridgeFunc {
	return func(ctx context.Context, workspaceID string, event onebot.Event, groupID, command, text string) error {
		pc := cfg().Platform
		if !pc.Enabled {
			return fmt.Errorf("平台未启用（platform.enabled=false），无法投递平台任务")
		}
		if strings.TrimSpace(pc.PublicBaseURL) == "" {
			return fmt.Errorf("未配置 platform.public_base_url（沙箱内插件需要靠它回连控制面）")
		}
		payload, err := buildQQTaskPayload(workspaces, workspaceID, event, groupID, command, text)
		if err != nil {
			return err
		}
		svc, err := getSvc()
		if err != nil || svc == nil {
			return fmt.Errorf("%w（平台会话服务未就绪：%v）", speech.ErrSubAgentDown, err)
		}
		// 能力校验：QQ 远程沙箱任务需要「每会话独立隔离实例 + 沙箱侧拉取 Run」能力的后端。
		if caps := svc.Capabilities(); !caps.MultiSession || !caps.PullMode {
			return fmt.Errorf("%w（当前平台后端 %s 不支持远程沙箱任务：需要多会话隔离与拉取模式）",
				speech.ErrSubAgentDown, svc.Provider().Name())
		}
		st := workspaces.StateStore()
		tenant := pc.DefaultTenant

		createCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
		sess, err := ensureQQPlatformSession(createCtx, svc, st, *cfg(), workspaceID, groupID, payload)
		cancel()
		if err != nil {
			logutil.Warn("QQ 平台会话准备失败", "workspace_id", workspaceID, "group_id", groupID, "err", err)
			return fmt.Errorf("%w（平台沙箱启动失败：%v）", speech.ErrSubAgentDown, err)
		}

		input := map[string]any{
			"kind":   "qq_task",
			"prompt": strings.TrimSpace(command + " " + text),
			"qq":     payload,
		}
		idemKey := ""
		if src := strings.TrimSpace(fmt.Sprint(payload["source_message_id"])); src != "" && src != "<nil>" {
			idemKey = "qqmsg-" + src
		}
		run, _, err := svc.CreateRun(context.Background(), tenant, sess.ID, input, idemKey)
		if err != nil {
			return fmt.Errorf("%w（平台 Run 创建失败：%v）", speech.ErrSubAgentDown, err)
		}
		go watchQQPlatformRun(svc, tenant, sess.ID, run.ID, qqPlatformRunWatchdog)
		return nil
	}
}

// qqPlatformRunWatchdog 是平台 QQ Run 的单轮终态兜底超时：正常时群指令首轮 turn 很快完成并回传 run.completed；
// 若沙箱内插件崩溃或丢失结束事件，超时后把卡住的 Run 标记失败，避免单会话串行队列永久阻塞。
const qqPlatformRunWatchdog = 20 * time.Minute

func watchQQPlatformRun(svc *platformsession.Service, tenant, sessionID, runID string, timeout time.Duration) {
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

func ensureQQPlatformSession(ctx context.Context, svc *platformsession.Service, st *state.Store, cfg config.Config, workspaceID, groupID string, payload map[string]any) (state.PlatformSession, error) {
	tenant := cfg.Platform.DefaultTenant
	appID := cfg.Platform.DefaultApp
	externalRef := fmt.Sprintf("qq:%s:%s", workspaceID, groupID)
	ttlSeconds := cfg.Platform.SandboxTTLSeconds
	if ttlSeconds <= 0 {
		ttlSeconds = 1800
	}

	if st != nil {
		existing, ok, err := st.FindLatestActivePlatformSessionByExternalRef(ctx, tenant, externalRef)
		if err != nil {
			return state.PlatformSession{}, err
		}
		if ok {
			if qqSandboxAlive(ctx, svc, st, existing, ttlSeconds) {
				return existing, nil
			}
			// 沙箱已过期或被回收：停掉旧会话清理台账，再新建会话。
			_, _ = svc.StopSession(ctx, tenant, existing.ID)
		}
	}

	meta := map[string]any{
		"qq_workspace_id": workspaceID,
		"qq_group_id":     groupID,
		"qq_project_id":   fmt.Sprint(payload["project_id"]),
		"qq_root_id":      fmt.Sprint(payload["root_id"]),
	}
	image := strings.TrimSpace(cfg.Platform.QQTaskImage)
	if image == "" {
		image = strings.TrimSpace(cfg.Platform.SandboxImage)
	}
	opts := platformsession.CreateSessionOptions{
		ExternalRef: externalRef,
		TemplateID:  strings.TrimSpace(cfg.Platform.QQTaskTemplateID),
		Metadata:    meta,
	}
	if opts.TemplateID == "" {
		if image != "" {
			opts.Image = image
		}
		// OpenSandbox Docker runtime 下 entrypoint 为空会默认跑 tail -f /dev/null，必须显式指定入口脚本。
		opts.Entrypoint = []string{"/usr/local/bin/harness-entrypoint.sh"}
	}
	opts.ExtraEnvFunc = func(sessionID string) map[string]string {
		publicBase := cfg.Platform.PublicBaseURL
		llmBase := rewriteSandboxReachableURL(cfg.LLMConfig.APIBase, publicBase)
		llmModel := cfg.LLMConfig.ModelName
		out := map[string]string{
			"GOOD_REVIEW_SESSION_CWD":      "/workspace",
			"GOOD_REVIEW_AGENT_PRESET":     cfg.Harness.AgentPreset,
			"GOOD_REVIEW_MCP_URL":          sandboxMCPURL(cfg.Harness.MCPListenAddr, publicBase),
			"GOOD_REVIEW_MCP_TOKEN":        svc.IssueInternalToken(sessionID, 24*time.Hour),
			"HARNESS_LLM_CONTEXT_WINDOW":   strconvItoa(cfg.LLMConfig.ContextWindow),
			"HARNESS_LLM_REASONING_EFFORT": strings.TrimSpace(cfg.LLMConfig.ReasoningEffort),
		}
		if llmBase != "" {
			out["HARNESS_LLM_API_BASE"] = llmBase
		}
		if llmModel != "" {
			out["HARNESS_LLM_MODEL"] = llmModel
		}
		if cfg.LLMConfig.APIKey != "" {
			out["GOOD_REVIEW_API_KEY"] = cfg.LLMConfig.APIKey
		}
		if out["HARNESS_LLM_CONTEXT_WINDOW"] == "" {
			out["HARNESS_LLM_CONTEXT_WINDOW"] = "32768"
		}
		if out["HARNESS_LLM_REASONING_EFFORT"] == "" {
			out["HARNESS_LLM_REASONING_EFFORT"] = "off"
		}
		return out
	}

	sessionKey := fmt.Sprintf("qq:%s:%s:%d", workspaceID, groupID, time.Now().UnixNano())
	row, _, err := svc.CreateSession(ctx, tenant, appID, sessionKey, opts)
	return row, err
}

func qqSandboxAlive(ctx context.Context, svc *platformsession.Service, st *state.Store, sess state.PlatformSession, ttlSeconds int) bool {
	if strings.TrimSpace(sess.SandboxID) == "" {
		return false
	}
	inst, ok, err := st.GetActivePlatformSandboxForSession(ctx, sess.ID)
	if err != nil || !ok || inst.Status != "running" {
		return false
	}
	if ttlSeconds > 0 && inst.StartedAt > 0 && time.Now().Unix()-inst.StartedAt >= int64(ttlSeconds) {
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
