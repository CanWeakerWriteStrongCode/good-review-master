package backend

import (
	"context"
	"strconv"
	"strings"
	"time"

	platformsandbox "good-review-master/platform/sandbox"
	platformsession "good-review-master/platform/session"
)

func init() {
	Register("opensandbox", newSandbox)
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

// EnvForSession 注入沙箱内插件回连控制面与访问模型所需的环境变量。
func (b *SandboxBackend) EnvForSession(ec EnvContext) map[string]string {
	publicURL := strings.TrimSpace(b.opts.PublicBaseURL)
	out := map[string]string{
		"GOOD_REVIEW_PLATFORM_POLL":       "1",
		"GOOD_REVIEW_PLATFORM_SESSION_ID": ec.SessionID,
		"GOOD_REVIEW_SESSION_CWD":         "/workspace",
		"HARNESS_LLM_MODEL":               strings.TrimSpace(b.opts.LLMModel),
		"HARNESS_LLM_API_BASE":            strings.TrimSpace(b.opts.LLMBaseURL),
	}
	if ec.IssueToken != nil {
		out["GOOD_REVIEW_PLATFORM_TOKEN"] = ec.IssueToken(ec.SessionID, 24*time.Hour)
	}
	if b.opts.LLMContextWindow > 0 {
		out["HARNESS_LLM_CONTEXT_WINDOW"] = strconv.Itoa(b.opts.LLMContextWindow)
	}
	if effort := strings.TrimSpace(b.opts.LLMReasoningEffort); effort != "" {
		out["HARNESS_LLM_REASONING_EFFORT"] = effort
	}
	if apiKey := strings.TrimSpace(b.opts.LLMAPIKey); apiKey != "" {
		out["GOOD_REVIEW_API_KEY"] = apiKey
	}
	if publicURL != "" {
		out["GOOD_REVIEW_URL"] = publicURL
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
