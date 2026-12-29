package backend

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	platformsandbox "good-review-master/platform/sandbox"
	platformsession "good-review-master/platform/session"
)

func init() {
	Register("opensandbox", platformsession.Capabilities{
		Exec:         true,
		WebUI:        true,
		MultiSession: true,
		PullMode:     true,
	}, newSandbox)
}

// SandboxBackend 远程沙箱 harness 后端。
//
// 适用于任何按「每 Session 一个隔离实例 + 插件主动拉取 Run」语义工作的沙箱 Provider
// （当前为 OpenSandbox；未来 E2B/K8s 只需提供对应 SandboxProvider 即可复用本实现）。
type SandboxBackend struct {
	platformsandbox.SandboxProvider
	opts   Options
	bridge platformsession.Bridge
}

func newSandbox(opts Options) (Backend, error) {
	provider := opts.SandboxProvider
	if provider == nil {
		provider = platformsandbox.NewOpenSandboxProvider(platformsandbox.OpenSandboxConfig{
			Domain:       opts.OpenSandboxDomain,
			APIKey:       opts.OpenSandboxAPIKey,
			DefaultImage: opts.SandboxImage,
			DefaultTTL:   opts.SandboxTTL,
		})
	}
	return &SandboxBackend{
		SandboxProvider: provider,
		opts:            opts,
		bridge:          platformsession.PullQueueBridge{},
	}, nil
}

func (b *SandboxBackend) Capabilities() platformsession.Capabilities {
	_, webUI := b.SandboxProvider.(platformsandbox.PortEndpointProvider)
	return platformsession.Capabilities{
		Exec:         true,
		WebUI:        webUI,
		MultiSession: true,
		PullMode:     true,
	}
}

func (b *SandboxBackend) Bridge() platformsession.Bridge { return b.bridge }

func (b *SandboxBackend) SerializePull() bool { return true }

// EnvForSession 注入沙箱内插件回连控制面与访问模型所需的环境变量（平台层统一 HARNESS_HUB_ 前缀）。
func (b *SandboxBackend) EnvForSession(ec EnvContext) map[string]string {
	publicURL := strings.TrimSpace(b.opts.PublicBaseURL)
	preset := strings.TrimSpace(b.opts.AgentPreset)
	if preset == "" {
		preset = "minimal"
	}
	out := map[string]string{
		"HARNESS_HUB_POLL":         "1",
		"HARNESS_HUB_AGENT_PRESET": preset,
		"HARNESS_HUB_SESSION_ID":   ec.SessionID,
		"HARNESS_HUB_SESSION_CWD":  "/workspace",
		"HARNESS_HUB_LLM_MODEL":    strings.TrimSpace(b.opts.LLMModel),
		"HARNESS_HUB_LLM_API_BASE": strings.TrimSpace(b.opts.LLMBaseURL),
	}
	if ec.IssueToken != nil {
		out["HARNESS_HUB_SESSION_TOKEN"] = ec.IssueToken(ec.SessionID, 24*time.Hour)
	}
	if b.opts.LLMContextWindow > 0 {
		out["HARNESS_HUB_LLM_CONTEXT_WINDOW"] = strconv.Itoa(b.opts.LLMContextWindow)
	}
	if effort := strings.TrimSpace(b.opts.LLMReasoningEffort); effort != "" {
		out["HARNESS_HUB_LLM_REASONING_EFFORT"] = effort
	}
	if apiKey := strings.TrimSpace(b.opts.LLMAPIKey); apiKey != "" {
		out["HARNESS_HUB_LLM_API_KEY"] = apiKey
	}
	if publicURL != "" {
		out["HARNESS_HUB_URL"] = publicURL
	}
	return out
}

// Recover 沙箱模式启动时回收孤儿沙箱。
func (b *SandboxBackend) Recover(ctx context.Context, svc *platformsession.Service) {
	if svc != nil {
		svc.RecoverOrphanSandboxes(ctx)
	}
}

// WebEndpoint 返回沙箱内指定端口的可访问 HTTP 基址（依赖 Provider 实现 PortEndpointProvider）。
func (b *SandboxBackend) WebEndpoint(ctx context.Context, id string, port int) (string, error) {
	pep, ok := b.SandboxProvider.(platformsandbox.PortEndpointProvider)
	if !ok {
		return "", ErrUnsupported
	}
	return pep.PortEndpoint(ctx, id, port)
}

// WebUI 返回 DSH Web 界面访问细节（需要 Provider 支持端口代理）。
func (b *SandboxBackend) WebUI() WebUIAccessor {
	if !b.Capabilities().WebUI {
		return nil
	}
	return dshWebUI{}
}

const (
	dshWebPort      = 3080
	dshWebLogPath   = "/tmp/harness-dsh.log"
	dshWebLogMaxLen = 131072
)

var dshLaunchTokenRe = regexp.MustCompile(`token=([A-Za-z0-9_-]+)`)

// dshWebUI 是 DeepSeek Harness（DSH）Web 界面的访问细节实现。
type dshWebUI struct{}

func (dshWebUI) Port() int { return dshWebPort }

// FetchLaunchToken 从沙箱内 DSH 启动日志提取启动 token（DSH 每次进程启动随机生成并打印一次）。
func (dshWebUI) FetchLaunchToken(ctx context.Context, provider platformsandbox.SandboxProvider, id string) (string, error) {
	if provider == nil {
		return "", fmt.Errorf("读取沙箱 DSH 日志失败: provider 为空")
	}
	res, err := provider.Exec(ctx, id, []string{"sh", "-c", fmt.Sprintf("tail -c %d %s 2>/dev/null || true", dshWebLogMaxLen, dshWebLogPath)})
	if err != nil {
		return "", fmt.Errorf("读取沙箱 DSH 日志失败: %w", err)
	}
	matches := dshLaunchTokenRe.FindAllStringSubmatch(res.Stdout, -1)
	if len(matches) == 0 {
		return "", fmt.Errorf("沙箱 DSH 尚未输出 Web 启动 token（容器仍在启动中）")
	}
	return matches[len(matches)-1][1], nil
}
