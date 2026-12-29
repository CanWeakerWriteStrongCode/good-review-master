// Package sandbox 提供云 Harness 平台计算面抽象（SandboxProvider）。
//
// 平台只依赖 SandboxProvider 接口：本地进程、Docker、OpenSandbox、agent-sandbox、
// E2B 都是它的实现，避免控制面绑定单一沙箱后端。
package sandbox

import (
	"context"
	"errors"
	"time"
)

// ErrUnsupported 表示当前 Provider 不支持该可选能力。
var ErrUnsupported = errors.New("sandbox: operation not supported by provider")

// PortEndpointProvider 可选能力：返回沙箱内指定端口的可访问 HTTP 基址（可含路径前缀，
// 如 http://127.0.0.1:51872/proxy/3080）。供控制面反向代理沙箱内的 Web 界面使用。
type PortEndpointProvider interface {
	PortEndpoint(ctx context.Context, id string, port int) (string, error)
}

// SandboxResources 描述沙箱资源上限。
type SandboxResources struct {
	CPU      string // 如 "500m"、"1"
	Memory   string // 如 "512Mi"、"1Gi"
	PIDsHint int    // 预留：进程数上限提示，后端不支持时忽略
}

// SandboxNetwork 描述沙箱网络策略。
type SandboxNetwork struct {
	// EgressAllow 允许的出站域名/IP 白名单；为空表示由后端默认策略决定。
	EgressAllow []string
}

// PlaceholderSecretValue 沙箱环境变量中代替真实外部凭据的固定占位值（真实凭据由出站代理注入）。
const PlaceholderSecretValue = "placeholder-not-a-secret"

// CredentialSpec 出站凭据保险柜中的凭据（inline 真值仅交给 sidecar 保险柜，绝不写入沙箱环境变量）。
type CredentialSpec struct {
	Name  string
	Value string
}

// CredentialBindingSpec 凭据与目标请求特征的绑定：只有命中 Match 的出站请求才会被注入真值。
type CredentialBindingSpec struct {
	Name       string
	Credential string   // 引用 CredentialSpec.Name
	Schemes    []string // "https" / "http"
	Hosts      []string // FQDN 域名（OpenSandbox 不支持裸 IP）
	Paths      []string // 路径前缀通配（如 "/v1/*"）；为空默认 "/*"
	AuthType   string   // "bearer"（默认）或 "apiKey"（自定义 Header 注入）
	HeaderName string   // AuthType == "apiKey" 时的请求头名
}

// SandboxSpec 描述一次 harness 沙箱启动所需的信息。
type SandboxSpec struct {
	SessionKey   string   // 会话唯一键：tenant/app/session_key
	Image        string   // 镜像 URI（必填）
	Entrypoint   []string // 可选入口命令；为空用 Provider 默认
	WorkspaceDir string   // 沙箱内工作目录（存在则确保创建）
	// WorkspaceHostPath 可选：Docker 宿主机（OpenSandbox server 所在机）上的 Linux 绝对目录；
	// 非空时以 rw 方式 bind mount 到沙箱内 WorkspaceDir（空则挂到 /workspace），容器销毁后数据仍保留在宿主机。
	WorkspaceHostPath string
	Env               map[string]string // 环境变量（不应包含真实长期凭据）
	Resources         SandboxResources
	Network           SandboxNetwork
	TTL               time.Duration // 空闲/最长存活时间；<=0 用 Provider 默认
	Metadata          map[string]string
	// Credentials / CredentialBindings 沙箱启动时写入出站凭据保险柜（OpenSandbox Credential Vault）的凭据与绑定规则。
	Credentials        []CredentialSpec
	CredentialBindings []CredentialBindingSpec
	// ExtraVolumes 额外宿主目录挂载（如 DSH 会话历史目录 /opt/dsh-home/sessions）。
	ExtraVolumes []VolumeMountSpec
}

// VolumeMountSpec 描述一个额外的宿主机目录到容器路径的绑定挂载（rw）。
type VolumeMountSpec struct {
	Name          string
	HostPath      string
	ContainerPath string
}

// SandboxHandle 是启动成功后的沙箱句柄。
type SandboxHandle struct {
	ID        string
	Endpoint  string // 可选：直连端点（execd 或业务端口），无则为空
	StartedAt time.Time
}

// SandboxStatus 沙箱当前状态。
type SandboxStatus struct {
	ID      string
	State   string // pending / running / paused / stopping / stopped / failed / unknown
	Reason  string
	Message string
}

// ExecResult 一次命令执行的结果。
// 进程非零退出码通过 ExitCode 表达，不作为 Go error 返回；
// error 仅表示沙箱不可达、请求失败或执行流异常中断。
type ExecResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

// SandboxProvider 平台计算面抽象。
//
// 除 Name/Start/Stop/Status 外的能力（Exec/Logs/CopyIn/CopyOut）属于可选能力，
// 调用方在调用前应允许 ErrUnsupported 并做降级。
type SandboxProvider interface {
	Name() string
	Start(ctx context.Context, spec SandboxSpec) (*SandboxHandle, error)
	Stop(ctx context.Context, id string) error
	Status(ctx context.Context, id string) (SandboxStatus, error)
	Exec(ctx context.Context, id string, cmd []string) (ExecResult, error)
	Logs(ctx context.Context, id string, tail int) (string, error)
	CopyIn(ctx context.Context, id, srcPath, dstPath string) error
	CopyOut(ctx context.Context, id, srcPath, dstPath string) error
}
