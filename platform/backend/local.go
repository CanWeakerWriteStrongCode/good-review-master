package backend

import (
	"context"

	platformsandbox "good-review-master/platform/sandbox"
	platformsession "good-review-master/platform/session"
)

func init() {
	Register("local", newLocal)
}

// LocalBackend 本地单机 harness 后端。
//
// 复用本机单个 DSH 进程（由 harness.Manager 拉起/复用）：
//   - 实例生命周期由 LocalProcessProvider 提供（只分配工作目录，不单独起进程）；
//   - Run 由控制面通过插件 HTTP 入口推送（HTTPBridge）；
//   - 无内嵌 DSH Web 反代（Capabilities.WebUI=false），不支持多会话隔离。
type LocalBackend struct {
	platformsandbox.SandboxProvider
	bridge platformsession.Bridge
}

func newLocal(opts Options) (Backend, error) {
	return &LocalBackend{
		SandboxProvider: platformsandbox.NewLocalProcessProvider(opts.WorkspaceRoot),
		bridge:          platformsession.NewHTTPBridge(opts.PluginURL, opts.HarnessToken, nil),
	}, nil
}

func (b *LocalBackend) Capabilities() platformsession.Capabilities {
	return platformsession.Capabilities{Exec: true}
}

func (b *LocalBackend) Bridge() platformsession.Bridge { return b.bridge }

func (b *LocalBackend) SerializePull() bool { return false }

// EnvForSession 本地模式不需要为会话注入环境变量（本地 DSH 环境由 harness.Manager 在拉起时注入）。
func (b *LocalBackend) EnvForSession(EnvContext) map[string]string { return nil }

// Recover 本地模式启动时清理上次进程遗留的非终态 Run。
func (b *LocalBackend) Recover(ctx context.Context, svc *platformsession.Service) {
	if svc != nil {
		svc.RecoverStaleRuns(ctx)
	}
}

// WebEndpoint 本地模式不提供内嵌 DSH Web 反代。
func (b *LocalBackend) WebEndpoint(context.Context, string, int) (string, error) {
	return "", ErrUnsupported
}
