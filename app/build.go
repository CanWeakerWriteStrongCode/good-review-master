package app

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"good-review-master/config"
	harnessmgr "good-review-master/harness"
	"good-review-master/internal/testutil"
	"good-review-master/llm"
	"good-review-master/logutil"
	platformbackend "good-review-master/platform/backend"
	"good-review-master/telemetry"
)

// Options 装配输入（都是外部环境决定、组件自己拿不到的东西）。
type Options struct {
	ConfigPath       string // config.yaml 路径
	SecretPath       string // secret.yaml 路径（可以不存在）
	SystemPromptPath string // prompt_system.yaml 路径
	TestMode         bool   // true：用 FakeLLM 顶替真实大模型，并开放 /api/debug/* 自测接口
}

// configWatchInterval 配置文件轮询间隔。
// 2 秒是"改完几乎立刻生效"与"别把磁盘刷穿"之间的折中；文件源只能轮询，
// 每次 tick 只做几次 os.Stat，开销可忽略。
const configWatchInterval = 2 * time.Second

// New 装配整个应用。
//
// **依赖图本身不在这里**——它声明在 providers.go，由 `go tool wire ./app` 生成
// wire_gen.go。本函数只做 Wire 表达不了的那部分：凡带副作用、或顺序本身即语义的动作。
//
// 具体是四类：
//
//  1. 生命周期：signal.NotifyContext 要在任何组件跑起来之前装好，
//     而且它注册的是进程级信号处理器，不是"某个依赖"；
//  2. 按运行期条件二选一：大模型实现由 GOOD_REVIEW_TEST 决定，
//     而 Wire 的图是编译期定死的，不能"看环境变量选实现"；
//  3. 首跑与日志：main 负责建模板文件，这里负责把加载结果打成启动日志；
//  4. 启动动作的时序：MCP 的 LogConfig/Start 与面板的 EnableDebug 都是
//     构造之后的**方法调用**，Wire 只接构造函数。
func New(opts Options) (*App, error) {
	// 配置只读这一次。**必须在造大模型客户端之前**：客户端的 provider 分支、
	// 接口地址、采样参数全都来自它。校验失败就在这里返回，
	// 此时还没占任何资源（信号处理器、端口、子进程都还没动）。
	sources := config.Sources{Config: opts.ConfigPath, Secret: opts.SecretPath}
	loaded, err := config.Load(sources)
	if err != nil {
		return nil, fmt.Errorf("加载配置失败：%w", err)
	}
	if err := validatePlatformRuntime(loaded); err != nil {
		return nil, err
	}

	llmClient, fakeLLM, err := buildLLMClient(opts, loaded)
	if err != nil {
		return nil, err
	}

	// 生命周期 context：MCP 会话、路由 goroutine、消息消费、配置监听都挂在它下面。
	// 它属于 App 的"状态"而不是"依赖"，所以不进依赖图，构造完再赋值。
	lifecycleCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)

	application, err := initializeApp(injectorInputs{
		Sources: sources,
		Loaded:  loadedConfig{loaded},
		PromptPaths: promptPaths{
			System: opts.SystemPromptPath,
			Custom: config.CustomPromptPath(opts.SystemPromptPath),
		},
		LLM: llmClient,
		Ctx: lifecycleCtx,
	})
	if err != nil {
		// 装配失败时还没起任何后台东西，但信号处理器已经装上了，要收掉
		stop()
		return nil, err
	}

	application.ctx = lifecycleCtx
	application.stop = stop
	application.FakeLLM = fakeLLM

	workDir, _ := os.Getwd()
	exeDir := ""
	if exe, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(exe)
	}
	if workDir == "" {
		workDir = exeDir
	}
	workspaceRoot := harnessmgr.ResolveWorkspaceRoot(workDir, loaded.AppHarness.WorkspaceRoot)
	application.workspaceRoot = workspaceRoot

	// DeepSeek harness 自动启动：启动主程序时自动装插件、注入 API key/MCP/token 并拉起 dsh。
	// 测试模式不拉起真实 harness，避免单元测试/Playwright 被外部进程拖累。
	if loaded.AppHarness.Enabled && loaded.AppHarness.AutoStart && !loaded.AppHarness.ChannelTaskEnabled && !opts.TestMode {
		application.harness = harnessmgr.New(harnessmgr.Options{
			Enabled:         true,
			AutoStart:       true,
			Profile:         loaded.AppHarness.Profile,
			WorkDir:         workDir,
			ExeDir:          exeDir,
			PluginURL:       loaded.AppHarness.PluginURL,
			WebPort:         loaded.WebPort,
			MCPListenAddr:   loaded.AppHarness.MCPListenAddr,
			HarnessToken:    loaded.HarnessToken,
			McpToken:        loaded.McpBuiltinToken,
			APIKey:          loaded.LLMConfig.APIKey,
			APIBase:         loaded.LLMConfig.APIBase,
			ModelName:       loaded.LLMConfig.ModelName,
			ReasoningEffort: loaded.LLMConfig.ReasoningEffort,
			ContextWindow:   loaded.LLMConfig.ContextWindow,
			AgentPreset:     loaded.AppHarness.AgentPreset,
			SandboxMode:     loaded.AppHarness.SandboxMode,
			SessionDir:      workspaceRoot,
		})
		if application.Web != nil {
			// 平台 local 模式：LocalBackend.Start 会通过它确保本地 DSH 真正在线（与后台 Run 共用同一 Manager，幂等）。
			application.Web.SetLocalHarnessEnsurer(application.harness)
		}
	}

	// 可观测性：注册表随依赖图一起建好了，追踪是全局状态（otel.SetTracerProvider），
	// 带副作用且失败要降级，所以留在这一层。
	shutdownTrace, traceErr := telemetry.InitTracing(loaded.OTLPEndpoint, "good-review")
	switch {
	case traceErr != nil:
		// 追踪配错了不该拦住启动：没有链路不影响机器人干活
		logutil.Warn("链路追踪初始化失败，本次运行不采集链路", "err", traceErr)
	case loaded.OTLPEndpoint != "":
		// 只在真的开了的时候说一声：这条日志是"我配的 endpoint 到底生效没有"的唯一直接证据
		logutil.Info("链路追踪已启用", "endpoint", loaded.OTLPEndpoint)
	}
	application.shutdownTrace = shutdownTrace

	// Playwright 客户端（open-websearch browser 档依赖）：缺失时用系统 npm 自动安装。
	// 必须在 Start 之前完成，子进程才能拿到模块路径；已装好时只做毫秒级检查。
	application.MCP.PreparePlaywright(lifecycleCtx)

	// MCP 工具服务：构造已经在图里完成，这里触发"连上去 + 拉工具清单"。
	// 不阻塞启动：连不上的服务由重连循环按 retry_interval_sec 接管。
	// 顺序上排在启动摘要之前，是为了让日志读起来仍是"组件先自报家门，再打总结"。
	application.MCP.LogConfig()
	application.MCP.Start()

	logStartup(application)

	if application.Web != nil && fakeLLM != nil {
		application.Web.EnableDebug(fakeLLM)
	}

	return application, nil
}

// buildLLMClient 按运行环境挑大模型实现。
//
// 这一步必须在依赖图之外：Wire 的图是编译期定死的，而"测试模式用 FakeLLM"
// 是运行期条件。所以选好的实现作为 injector 的**入参**传进去，
// 图里那一堆下游（router / 测试接口）看到的就是同一个 llm.Client。
//
// 同时返回具体的 FakeLLM：只有测试模式非 nil，Web 面板要用它注册 /api/debug/*。
func buildLLMClient(opts Options, cfg *config.Config) (llm.Client, *testutil.FakeLLM, error) {
	if opts.TestMode {
		fakeLLM := testutil.NewFakeLLM()
		logutil.Warn("测试模式已启用：使用 FakeLLM，出站地址仍由 im.api_base / im.accounts 决定")
		return fakeLLM, fakeLLM, nil
	}

	switch cfg.LLMConfig.Provider {
	case "openai":
		adapter := llm.NewOpenAIAdapter(
			cfg.LLMConfig.APIKey,
			cfg.LLMConfig.APIBase,
			cfg.LLMConfig.ModelName,
			cfg.LLMConfig.Temperature,
			cfg.LLMConfig.TopP,
			cfg.LLMConfig.ReasoningEffort,
		)
		// 出站保护（限速 + 熔断）包在适配器外面，而不是塞进适配器内部：
		// 它管的是"要不要发这一趟"，与"怎么发"是两件事，分开后各自可测。
		return llm.NewResilient(adapter, llm.ResilientOptions{
			RatePerSecond:   cfg.LLMConfig.RateLimitPerSec,
			RateLimitBurst:  cfg.LLMConfig.RateLimitBurst,
			BreakerFailures: cfg.LLMConfig.BreakerFailures,
			BreakerCooldown: cfg.LLMConfig.BreakerCooldown,
		}), nil, nil
	default:
		// 理论上到不了这里：provider 白名单已在 llmSection.Validate 里拦下。
		// 留着是为了让"加了 provider 却没加分支"立刻编译期/启动期可见，而不是静默走错。
		return nil, nil, fmt.Errorf("不支持的大模型提供商：%s（config 校验通过却无对应分支，请检查 app/build.go）",
			cfg.LLMConfig.Provider)
	}
}

// logStartup 打启动摘要。只有这里知道"哪些东西真的起来了"（面板可能被禁用、
// 指标端点可能被关掉），所以它读的是装配结果而不是配置。
func logStartup(application *App) {
	cfg := application.Config()
	logutil.Info("🚀 【不是好评大师】机器人启动成功")
	if cfg.IMAPIBase == "" && len(cfg.IMAccounts) == 0 {
		logutil.Warn("未配置 im.api_base / im.accounts：可以接收事件，但发不出任何消息")
	}
	if cfg.IMAPIBase != "" {
		logutil.Info("出站默认地址：" + cfg.IMAPIBase)
	}
	for _, account := range cfg.IMAccounts {
		logutil.Info("出站账号覆盖：" + account.ID + " → " + account.APIBase)
	}
	logutil.Info("IM 事件入口：" + cfg.IMListenAddr + "/im/event/{account}")
	if application.Workspaces != nil {
		application.Workspaces.LogSummary()
	}
}

// deriveConfig 把"只有本进程知道"的运行期值贴到一份刚加载出来的配置上，
// 得到可以发布的快照内容。
//
// 内嵌看图地址不在任何文件里（它来自本次进程绑定的端口），但必须出现在快照里，
// 否则 MCP 的工具注入看不到它。主配置已不再运行时热替换（变更只提示重启），
// 这里只在启动装配时调用一次。
//
// 本函数不改动入参之外的东西，也不打日志。
//
// 写成自由函数而不是 App 的方法：配置监听器的 provider 需要它，
// 而 App 需要监听器——方法值会把依赖变成环。
func deriveConfig(base *config.Config, addr builtinImageAddr) *config.Config {
	if addr == "" {
		return base
	}
	base.MCPConfig.Enabled = true
	// 复制一份再 append：直接 append 到切片的底层数组上，
	// 会让这份配置与"已发布出去的旧快照"共享底层数组——旧的必须保持不可变
	servers := make([]config.MCPServerConf, 0, len(base.MCPConfig.Servers)+1)
	servers = append(servers, base.MCPConfig.Servers...)
	servers = append(servers, config.MCPServerConf{
		Name:      "builtin_image",
		Transport: "http",
		URL:       string(addr),
		Token:     base.McpBuiltinToken,
	})
	base.MCPConfig.Servers = servers
	return base
}

// validatePlatformRuntime 在启动期校验 platform.runtime 已注册，并确认后端具备所需能力。
// 放在 app 层是因为 config 包不能依赖 platform/backend（会经由 state 形成 import cycle）。
func validatePlatformRuntime(cfg *config.Config) error {
	if !cfg.Platform.Enabled {
		return nil
	}
	name := strings.TrimSpace(cfg.Platform.Runtime)
	if !platformbackend.Known(name) {
		return fmt.Errorf("platform.runtime %q 未注册（已注册：%s）", name, strings.Join(platformbackend.Names(), ", "))
	}
	if cfg.AppHarness.ChannelTaskEnabled {
		caps, _ := platformbackend.StaticCapabilities(name)
		if !caps.MultiSession || !caps.PullMode {
			return fmt.Errorf("app_harness.channel_task_enabled=true 需要支持远程沙箱（多会话隔离 + 拉取模式）的 runtime，当前 %q 不支持", name)
		}
	}
	return nil
}
