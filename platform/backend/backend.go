// Package backend 提供平台操控 harness 的中间层抽象（Harness Backend）。
//
// 平台只依赖 Backend 接口：本地单机 DSH、OpenSandbox 远程沙箱以及未来的
// E2B / K8s 等后端都实现它。Backend 在底层 SandboxProvider（实例生命周期原语）
// 之上，统一表达 harness 语义：Run 投递方式（Bridge）、会话环境变量注入、
// 启动恢复策略、Web 界面访问与能力声明（Capabilities）。
//
// 扩展新后端：实现 Backend（或复用 SandboxBackend 注入自定义 SandboxProvider），
// 在 init 中 Register 一个名字，然后配置 platform.runtime 使用该名字即可；
// platform/session、/v1 API、管理台与 QQ 桥接无需改动。
package backend

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	platformsandbox "good-review-master/platform/sandbox"
	platformsession "good-review-master/platform/session"
)

// ErrUnsupported 表示当前后端不支持该可选能力。
var ErrUnsupported = errors.New("backend: operation not supported")

// EnvContext 传给 EnvForSession 的上下文。
//
// IssueToken 由控制面注入（通常是 session.Service.IssueInternalToken），
// 避免 Backend 反向依赖 session.Service 实例。
type EnvContext struct {
	SessionID  string
	IssueToken func(sessionID string, ttl time.Duration) string
}

// LocalHarnessEnsurer 本地 DSH 进程的拉起/复用器（通常由 harness.Manager 实现）。
// LocalBackend.Start 在分配会话目录前调用 Ensure，确保本地 harness 真正在线。
type LocalHarnessEnsurer interface {
	Ensure(ctx context.Context) error
}

// WebUIAccessor harness Web 界面的访问细节（端口、启动 token 获取方式等）。
// 当前内置实现为 DeepSeek Harness（DSH）；未来其它 harness 可提供自己的实现。
type WebUIAccessor interface {
	// Port 返回 harness Web 服务在实例内监听的端口。
	Port() int
	// FetchLaunchToken 获取本次 harness 进程启动时打印的 Web 登录 token。
	FetchLaunchToken(ctx context.Context, provider platformsandbox.SandboxProvider, id string) (string, error)
}

// Backend 平台操控 harness 的中间层接口。
//
// 嵌入 SandboxProvider 复用实例生命周期原语（Name/Start/Stop/Status/Exec/Logs/CopyIn/CopyOut）；
// 其余方法表达 harness 语义。可选能力通过 Capabilities 声明，调用方按能力降级而不是判断 runtime 名称。
type Backend interface {
	platformsandbox.SandboxProvider

	Capabilities() platformsession.Capabilities
	Bridge() platformsession.Bridge
	SerializePull() bool
	EnvForSession(ec EnvContext) map[string]string
	Recover(ctx context.Context, svc *platformsession.Service)
	WebEndpoint(ctx context.Context, id string, port int) (string, error)
	// WebUI 返回 harness Web 界面访问细节；不支持 WebUI 的后端返回 nil。
	WebUI() WebUIAccessor
}

// Options 构造 Backend 所需的全部配置（由 web/server 从 config.Config 映射，避免 platform 包依赖 config）。
type Options struct {
	Name          string // platform.runtime 名称：local / opensandbox / 未来扩展
	WorkspaceRoot string // 平台本地工作目录根（local 模式建会话目录用）

	// 本地 DSH 插件回环入口与鉴权（local 模式的 HTTPBridge 用）。
	PluginURL    string
	HarnessToken string
	// LocalHarness 本地 harness 在线保障器（延迟解析：构造 backend 时 App 可能尚未创建 harness.Manager）。
	LocalHarness func() LocalHarnessEnsurer

	// 沙箱/模型/回连地址（opensandbox 等远程沙箱后端用）。
	SandboxProvider    platformsandbox.SandboxProvider // 可选：直接注入 Provider（测试或自定义 Provider）
	PublicBaseURL      string
	OpenSandboxDomain  string
	OpenSandboxAPIKey  string
	SandboxImage       string
	SandboxTTL         time.Duration
	AgentPreset        string // 平台默认 agent preset（EnvForSession 注入 HARNESS_HUB_AGENT_PRESET，空用 minimal）
	LLMBaseURL         string
	LLMModel           string
	LLMAPIKey          string
	LLMContextWindow   int
	LLMReasoningEffort string
	// LLMAuthHeader 凭据保险柜注入模型 Key 的请求头名（空或 Authorization 用 Bearer；其它头名用自定义 Header 注入）。
	LLMAuthHeader string
}

// Builder 根据 Options 构造指定名称的 Backend。
type Builder func(opts Options) (Backend, error)

type registration struct {
	caps  platformsession.Capabilities
	build Builder
}

var (
	buildersMu sync.RWMutex
	builders   = map[string]registration{}
)

// Register 注册一个后端构造器及其静态能力声明（按 platform.runtime 名称索引）。
// 静态能力用于启动期校验（如 app_harness.mode=platform_sandbox 需要 MultiSession+PullMode），
// 运行期 Backend.Capabilities() 可进一步按具体 Provider 收窄（如 WebUI 取决于 PortEndpointProvider）。
func Register(name string, caps platformsession.Capabilities, builder Builder) {
	buildersMu.Lock()
	defer buildersMu.Unlock()
	builders[name] = registration{caps: caps, build: builder}
}

// Known 返回指定名称的后端是否已注册。
func Known(name string) bool {
	buildersMu.RLock()
	defer buildersMu.RUnlock()
	_, ok := builders[name]
	return ok
}

// StaticCapabilities 返回注册时声明的静态能力。
func StaticCapabilities(name string) (platformsession.Capabilities, bool) {
	buildersMu.RLock()
	defer buildersMu.RUnlock()
	reg, ok := builders[name]
	if !ok {
		return platformsession.Capabilities{}, false
	}
	return reg.caps, true
}

// Names 返回已注册的后端名称（排序后，供错误提示用）。
func Names() []string {
	buildersMu.RLock()
	defer buildersMu.RUnlock()
	out := make([]string, 0, len(builders))
	for name := range builders {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// New 按 opts.Name 构造 Backend。
func New(opts Options) (Backend, error) {
	name := opts.Name
	if name == "" {
		name = "local"
	}
	buildersMu.RLock()
	reg, ok := builders[name]
	buildersMu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("backend: unknown harness backend %q", name)
	}
	return reg.build(opts)
}

// FromSandboxProvider 用已有 SandboxProvider 直接构造一个沙箱语义的 Backend（不经过注册表）。
// 主要用于测试或自定义 Provider 的场景。
func FromSandboxProvider(provider platformsandbox.SandboxProvider) Backend {
	if provider == nil {
		return nil
	}
	return &SandboxBackend{
		SandboxProvider: provider,
		bridge:          platformsession.PullQueueBridge{},
	}
}
