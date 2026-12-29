package config

import (
	"fmt"
	"strings"
	"time"
)

// Config 运行时配置：业务代码读的那一份（internal 类型）。
//
// 它由各域（section_*.go，external 类型）经 convert.go 转换而来。
// **形状刻意与改造前保持一致**——分域只是加载期的组织方式，
// 消费者仍然写 cfg.BotNickname，一行都不用改。
// 这不只是图省事：mcpclient / router / web/server 的测试都直接构造这个结构体的字面量。
type Config struct {
	IMToken          string      // OneBot 12 接入共享 token（入站校验 + 出站 Bearer）
	IMAPIBase        string      // 所有账号默认的出站根地址
	IMAccounts       []IMAccount // 可选的按账号覆盖；api_base 为空表示沿用 IMAPIBase
	EchoSelfMessages bool        // 实现端会把机器人自己发的消息回传为事件时置 true：本地不再重复记录回复
	BotNickname      string      // 运行时设置（get_self_info 结果），不来自配置文件
	// PeerRobots 同一平台上其他机器人账号的 self openid（运行时派生，不来自配置文件）。
	// 机器人之间的发言不作触发源：@ 命中或发送者是 peer 时直接跳过。
	PeerRobots []string

	// 主动插话（非 @ 时由大模型裁决）。全局一份，所有工作空间共用。
	ProactiveEnabled      bool
	ProactiveCooldown     time.Duration // 主动发言后该群的冷却
	ProactiveMaxStreak    int           // 同一话题最多连续主动发言次数
	ProactiveJudgeEvery   time.Duration // 两次判定的最小间隔
	ProactiveJudgeTimeout time.Duration // 单次判定超时（超时=不回复）
	ProactiveJudgeImages  int           // 每次判定最多附几张图；0=图片消息不判定
	MaxCacheMsg           int           // 手动配置的环形缓冲条数上限（≈31×llm_send_count）
	LLMSendCount          int           // 每次发送 LLM 的消息条数（重置窗口）
	CacheTTL              time.Duration // 前缀缓存假定有效期；锚点超过它就当作没有；0=不判过期
	LLMTimeout            time.Duration
	MaxMsgRune            int
	ReplySendInterval     time.Duration // 分句回复的发送间隔；>0 拆成最多 5 条逐条发，0=合成一条
	IMListenAddr          string        // AstrBot sidecar 推送事件的监听地址
	WebPort               int           // Web 管理面板端口，<=0 禁用
	WebUsername           string        // Web 管理面板登录账号
	WebPassword           string        // Web 管理面板登录密码
	JWTSecret             string        // JWT 签名密钥；未配置时回退为 WebPassword
	CredentialKey         string        // 项目凭据（对象存储 SK、Git Token/私钥）落库加密口令；未配置时回退为 JWTSecret
	McpBuiltinToken       string        // 内嵌 MCP 服务端鉴权 Bearer token（空=仅本机、不校验）
	HarnessToken          string        // harness 插件回调 Go 内部接口的 Bearer token（secret.yaml 的 harness_token）
	CorsOrigins           []string      // 允许跨域访问管理面板的来源白名单；空=仅同源
	EnablePprof           bool          // 是否在已鉴权的 /api/debug/pprof/ 下开放 net/http/pprof
	ShutdownDelay         time.Duration // 优雅关闭时「先置 not-ready、等一会儿、再停监听」的等待时长；0=不等待
	MetricsAddr           string        // Prometheus /metrics 的独立监听地址；等于 config.MetricsAddrOff 表示关闭
	OTLPEndpoint          string        // OTLP/HTTP 追踪端点（如 http://localhost:4318）；空=关闭链路追踪
	LLMConfig             LLMConf
	MCPConfig             MCPConf
	Pipeline              PipelineConf
	Assets                AssetsConf
	Files                 FilesConf
	AppHarness            AppHarnessConf
	Database              DatabaseConf
	Platform              PlatformConf
}

// PlatformConf 云 Harness 平台 API 配置。
type PlatformConf struct {
	BasePath          string // API 前缀（默认 /v1）
	DefaultTenant     string // 默认租户 ID（默认 default）
	DefaultApp        string // 默认 App ID（默认 good-review）
	PublicBaseURL     string // 对外公开回调基地址（供沙箱/接入方访问，可空）
	Runtime           string // 计算面：local（默认）| opensandbox（远程沙箱）
	OpenSandboxDomain string // OpenSandbox server 地址（如 localhost:8080）
	OpenSandboxAPIKey string // OpenSandbox server API Key（空则读环境变量 OPEN_SANDBOX_API_KEY）
	SandboxImage      string // 默认沙箱镜像（未指定模板时使用）
	SandboxTTLSeconds int    // 沙箱默认存活秒数
	AgentPreset       string // 平台默认 agent preset（会话/模板未显式指定时注入沙箱，默认 minimal）
	// PreviousSecretKeys 历史加密口令列表（仅用于解密与轮换，新加密仍用主口令 credential_encryption_key/jwt_secret）。
	PreviousSecretKeys []string
	// WorkspaceRoot 平台 local 后端会话工作目录根（默认 data/superagent-sessions）。
	WorkspaceRoot string
	// PluginURL 平台 local 后端与本地插件通信的回环入口（默认 http://127.0.0.1:19300）。
	PluginURL string
	// SandboxHostDataRoot Docker 宿主机（OpenSandbox server 所在 Linux/WSL2）上的外部数据根目录；
	// 非空时远程沙箱会话在该目录下按 session_id 建子目录并挂载为容器 /workspace，空则不挂载（数据留在容器层）。
	SandboxHostDataRoot string
	// LLMAuthHeader 模型网关凭据注入的请求头名（默认 Authorization 用 Bearer；其它头名用自定义 Header 注入）。
	LLMAuthHeader string
	// SandboxLLMBaseURL 可选：沙箱访问模型网关的专用基地址（用于把本地 IP/端口地址改为标准端口 FQDN 入口以走凭据保险柜）。
	SandboxLLMBaseURL string
}

// AppHarnessConf 应用层（good-review 宿主业务）对接 Harness / Harness Hub 的配置（config.yaml 的 app_harness 段）。
// 与平台层 platform 段解耦：两边都用到的配置（default_tenant / default_app / sandbox_ttl_seconds /
// workspace_root / plugin_url）在各自段里各写一份，不做跨段自动继承。
const (
	// AppHarnessModeLocalDSH 本地启动/连接一个 DSH 进程执行 harness 任务。
	AppHarnessModeLocalDSH = "local_dsh"
	// AppHarnessModePlatformSandbox 使用 Harness Hub 平台远程沙箱执行渠道任务（不拉起本地 DSH）。
	AppHarnessModePlatformSandbox = "platform_sandbox"
)

type AppHarnessConf struct {
	// Mode 执行方式：local_dsh（本地 DSH）| platform_sandbox（平台远程沙箱），默认 local_dsh。
	Mode string
	// ChannelTaskTemplateID 可选：通讯平台任务默认使用的模板 ID；空则按 ChannelTaskImage + 内置 entrypoint 创建。
	ChannelTaskTemplateID string
	// ChannelTaskImage 通讯平台任务默认镜像（未指定模板时使用，需内置 DSH 与 superagent 插件）。
	ChannelTaskImage string
	// SandboxTTLSeconds 应用层创建/判断沙箱存活使用的 TTL 秒数（与 platform.sandbox_ttl_seconds 同义，各写一份）。
	SandboxTTLSeconds int
	// AgentPreset 应用层根会话/子代理的 agent preset（本地 DSH 与渠道沙箱环境变量都用）。
	AgentPreset string
	// MCPListenAddr 应用层内嵌 MCP 服务监听地址。
	MCPListenAddr string
	// WorkspaceRoot 应用层 harness 工作区根目录（本地会话 cwd 与资料 worker 共用）。
	WorkspaceRoot string
	// PluginURL 应用层投递本地 harness 插件 /channel/inbound 的回环入口。
	PluginURL string
	// AutoStart 本机模式（非 channel_task）下启动主程序时是否自动拉起本地 harness。
	AutoStart bool
	// Profile 本机模式拉起的 dsh profile 名。
	Profile string
	// SandboxMode 当前平台生效的会话沙箱模式（注入 DSH_PERMISSION_MODE）。
	SandboxMode string
}

// DatabaseConf PostgreSQL 连接信息（密码来自 secret.yaml / 环境变量）。
type DatabaseConf struct {
	Host     string
	Port     int
	DBName   string
	User     string
	Password string
	SSLMode  string
	Schema   string // 可选 search_path；空 = public
}

// HarnessConf 与 DeepSeek harness 对接的配置。
type HarnessConf struct {
	Enabled       bool   // 是否启用 harness 对接（固定端口 MCP 项目知识工具 + /internal 接口）
	AutoStart     bool   // 启动主程序时自动安装插件并拉起 harness
	Profile       string // 启动的 dsh profile 名（默认 web）
	AgentPreset   string // 根会话/子代理使用的 agent preset（默认 minimal）
	MCPListenAddr string // 内嵌 MCP 固定监听地址（如 127.0.0.1:19100）
	PluginURL     string // harness 插件回环入口（如 http://127.0.0.1:19300）
	SandboxMode   string // 当前平台生效的会话沙箱模式（注入 DSH_PERMISSION_MODE；Windows 默认 danger-full-access，Linux 默认 workspace-write）
	WorkspaceRoot string // harness 项目工作区根目录（默认 data/superagent-sessions）
}

// FilesConf 群文件本地存储与后台下载参数。
type FilesConf struct {
	StorageRoot        string   // 文件存储根目录（相对路径按工作目录解析）；统一网盘目录，不按项目分目录
	MaxSizeBytes       int64    // 单文件大小上限（字节）；超过不下载
	AllowedTypes       []string // 允许下载的扩展名白名单（小写、不带点）；含 "*" 表示不限
	DownloadTimeoutSec int      // 单文件下载超时（秒）
	MaxAttempts        int      // 下载失败最多尝试次数（含首次）
	Concurrency        int      // 同时下载的文件数
	ScanIntervalSec    int      // 后台扫描间隔（秒）
}

// PipelineConf 三段流水线的批量、并发、容量与关停参数。
type PipelineConf struct {
	SyncBatch        int
	SyncLinger       time.Duration
	SyncConcurrency  int
	SyncRetries      int
	AssetBatch       int
	AssetLinger      time.Duration
	AssetConcurrency int
	AssetRetries     int
	AgentMaxBatch    int
	AgentLinger      time.Duration
	AgentConcurrency int
	AgentRetries     int
	// 管理指令域：不占打标签与 Agent 的并发槽。Go 代码里 Retries 固定传 0，
	// 指令副作用不幂等（#添加人格 重试一次就是两个人格）。
	CommandBatch       int
	CommandLinger      time.Duration
	CommandConcurrency int
	PerChatCapacity    int
	GlobalCapacity     int
	DrainTimeout       time.Duration // 0 = 关停不等待存量
}

// AssetsConf 资产打标签与后台补标签参数。
type AssetsConf struct {
	BackfillEnabled      bool
	BackfillInterval     time.Duration // 0 = 关闭扫描
	BackfillBatch        int
	BackfillMaxAttempts  int
	BackfillClaimTimeout time.Duration // 领走后多久没动静算那个进程没了，必须 > 0
	JobRetention         time.Duration // 0 = 永久保留 done/missing 台账
	MessageBudget        time.Duration // 单条消息「下载 + 描述」共用的总预算；0 = 不设预算
	TagConcurrency       int
	PromptVersion        string
}

// IMAccount 一个机器人账号的出站地址覆盖。
//
// ID 是工作空间 ID（platform_account_kind_account）。只有多套实现端/多端口时才需要；
// 常见部署只配 im.api_base，账号 ID 由入站事件自动得到。
type IMAccount struct {
	ID      string
	APIBase string
}

// MCPServerConf 单个 MCP 工具服务配置
type MCPServerConf struct {
	Name      string            // 服务名（必填且全局唯一；用于日志与跨服务工具重名消歧）
	Inject    *bool             // 是否把该服务的工具注入对话（不写默认注入；指针用于区分"没写"和"写了 false"）
	Transport string            // stdio（拉起本地命令）| http（streamable HTTP 远端）
	URL       string            // transport=http：服务端点
	Token     string            // transport=http：可选 Bearer Token（也可直接写在 url 查询串里）
	Command   string            // transport=stdio：启动命令，如 npx / uvx / python
	Args      []string          // transport=stdio：命令参数
	Env       map[string]string // transport=stdio：附加环境变量，叠加到当前进程环境之上
}

// ShouldInject 该服务的工具是否注入对话（yaml 里没写 inject 时默认注入）
func (s MCPServerConf) ShouldInject() bool {
	return s.Inject == nil || *s.Inject
}

// MCPConf MCP 工具服务总配置
type MCPConf struct {
	Enabled           bool            // 总开关，false 时一个服务都不连、对话也不带工具
	ToolTimeout       time.Duration   // 单个工具调用超时
	MaxToolRounds     int             // 单次对话最大工具调用轮数，达到后强制模型直接作答
	MaxToolResultRune int             // 单个工具返回结果最大字符数，超出截断（防撑爆上下文）
	RetryInterval     time.Duration   // 连接失败后的重连间隔，<=0 表示不自动重连
	BreakerFailures   int             // 单个服务的工具连续失败多少次后熔断；-1=关闭
	BreakerCooldown   time.Duration   // 熔断后进入半开试探前的冷却时长
	Servers           []MCPServerConf // 已通过校验的服务列表
}

// LLMConf 大模型配置
type LLMConf struct {
	Provider         string
	APIKey           string
	APIBase          string
	ModelName        string
	ReasoningEffort  string   // 主回复的 thinking 档位（reasoning_effort）；空=不发该字段
	CacheHitCost     float64  // 缓存命中单价（相对值）
	CacheMissCost    float64  // 缓存未命中单价（相对值）
	MaxContextTokens int      // 单次发送大模型的上下文 token 上限（护栏，超限强制重置）
	ContextWindow    int      // 模型本身的上下文窗口（token 总数，含输入+输出；同步给 DSH harness）
	ImageMax         int      // agent「看图」：单次回复最多实际查看(下载回传)的图片张数；>0 启用，0=关（纯文本）
	ImageLocalDirs   []string // view_image 允许读取的本地图片目录（QQ 官方图片是 AstrBot 本地临时文件）
	Temperature      float64
	TopP             float64

	ReplyMaxSentences    int // 最终回复的句数上限（模型出稿后再排一次版）；0=关闭排版
	ReplyRewriteMinRunes int // 原稿不足这么多字就不排版；0=不设下限

	// 入库图片描述（全局图库）：长边/总像素限值、单张超时、失败重试、单消息并发。
	ImageNoteMaxSide     int // 降采样长边；0=关闭入库描述
	ImageNoteMaxPixels   int // 总像素上限；0=不限制
	ImageNoteTimeoutSec  int // 单张描述超时秒数；0=用 LLMTimeout
	ImageNoteRetries     int // 失败重试上限；0=不重试
	ImageNoteConcurrency int // 单条消息内并发描述数；0=按 1 处理

	RateLimitPerSec float64       // 出站全局限速（每秒允许的调用数）；0=不限速
	RateLimitBurst  int           // 令牌桶容量；0=按限速值向上取整、至少 1
	BreakerFailures int           // 连续失败多少次后熔断；-1=关闭熔断
	BreakerCooldown time.Duration // 熔断后进入半开试探前的冷却时长
}

// Validate 校验跨域的最终不变量——各域自己的规则在各自的 Validate 里，
// 这里只看"拼装完成后才成立"的那些。
//
// 放在 Config 而不是某个域上，是因为它横跨两个域：
// web_port 属于 runtime，而密码可能来自 secret.yaml，单个域看不到对方的字段。
func (cfg *Config) Validate() error {
	if cfg.WebPort > 0 && (cfg.WebUsername == "" || cfg.WebPassword == "") {
		return fmt.Errorf("web 管理面板已启用（runtime.web_port=%d）但未设置登录账号密码："+
			"请在 config.yaml 的 runtime 段配置 web_username，在 secret.yaml 配置 web_password"+
			"（本程序没有免密模式）", cfg.WebPort)
	}
	if cfg.AppHarness.Mode == AppHarnessModePlatformSandbox {
		if strings.TrimSpace(cfg.Platform.PublicBaseURL) == "" {
			return fmt.Errorf("app_harness.mode=platform_sandbox 需要配置 platform.public_base_url（沙箱回连控制面地址）")
		}
	}
	return nil
}
