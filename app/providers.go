package app

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"good-review-master/bot"
	"good-review-master/config"
	"good-review-master/config/store"
	"good-review-master/im"
	"good-review-master/llm"
	"good-review-master/logutil"
	"good-review-master/mcpclient"
	"good-review-master/mcpserver"
	"good-review-master/onebot"
	"good-review-master/speech"
	"good-review-master/telemetry"
	webserver "good-review-master/web/server"
	"good-review-master/workspace"
)

// 本文件是组合根的 provider 声明：**每个节点只说"我由什么造出来"**，
// 顺序交给 Wire 在编译期排（wire_gen.go 是生成物，不进人手维护）。
//
// # 分界线
//
// Wire 只接**构造函数**。凡带副作用的编排一律留在 build.go：
// signal.NotifyContext、首跑建配置文件、按 testMode 挑大模型实现、
// 启动日志、Start/Shutdown 的调用顺序。那些东西没有"依赖"可言，只有"什么时候做"，
// 塞进 provider 只会把副作用藏进一个看起来像纯构造的地方。
//
// # 一条必须认下来的代价
//
// **Wire 按类型装配。** 同一个类型出现两次（两个 string、两份 *config.Config），
// 它就分不清谁是谁。所以下面这些"同一份数据的两个版本/两个同类型的值"
// 必须各自变成不同的类型——这不是为了好看，是装配本身的要求：
//
//   - loadedConfig：刚从文件读出来、还没贴派生值的配置（derive 需要昵称，
//     而昵称又来自这份配置里的 AstrBot 桥接地址；两者若是同一个节点，依赖就成环了）
//   - botNickname / builtinImageAddr：两个字面量都是 string，但一个是昵称、一个是地址
//
// 反过来说，这就是 Wire 在这类项目上的真实收益与真实成本：它把"谁在谁之前"
// 从**阅读顺序**变成了**类型**，于是编译器能替你检查；代价是凭空多出几个包装类型。

// loadedConfig 刚从文件加载出来、还没贴派生值的配置。
type loadedConfig struct{ *config.Config }

// builtinImageAddr 内嵌看图 MCP 的监听地址；空表示本会话没启用。
type builtinImageAddr string

// promptPaths 两个提示词文件的路径。
// 用结构体而不是两个 string 参数，理由同上：Wire 分不清两个 string。
type promptPaths struct {
	System string
	Custom string
}

// injectorInputs 是 Wire 拿不到、只能由 build.go 提供的东西。
//
// 打成结构体而不是散在 injector 参数表里：以后再加一项输入不用改 injector 签名，
// 而 injector 的签名是生成物 wire_gen.go 的入口，改它等于每次都要重新生成。
type injectorInputs struct {
	// Sources 既用于首轮加载（build.go 里做），也用于**重载**：
	// 配置监听器每次收到"文件变了"都要照这两个路径重读一遍。
	Sources config.Sources
	// Loaded 是 build.go 读出来的那一份原始配置。放在输入里而不是图里加载，
	// 是因为 build.go 需要它先造大模型客户端（按 provider 分支 + testMode 二选一），
	// 而 Wire 的图是编译期定死的、表达不了这种运行期条件。
	Loaded      loadedConfig
	PromptPaths promptPaths
	LLM         llm.Client
	Ctx         context.Context
}

// providerSet 是唯一的 provider 清单。
//
// 新增组件时改这里 + 重跑 `go tool wire ./app`。忘了重跑的话编译能过、
// 但跑的还是旧图——所以改完 provider 一定要看 `git status` 里有没有 wire_gen.go 的差异。
//
// **provider 清单在 wire.go**，刻意住在带 build tag 的文件里：那样
// `github.com/google/wire` 这个包不会被链进生产二进制，包级 var 初始化也少一次
// （wire.NewSet/Bind/FieldsOf 在运行期都是空操作，这个仓库的约定是启动期零副作用）。

// provideWorkspaces 按配置构造每个机器人账号的工作空间。
//
// 提示词文件由所有工作空间共享（全局 prompt_system.yaml + prompt_custom.yaml），
// 各工作空间只隔离缓存、选窗锚点、群人格与成员名。
func provideWorkspaces(cfg config.Snapshot, paths promptPaths, llmClient llm.Client,
	obClient *onebot.Client, mcp *mcpclient.Manager, ctx context.Context) (*workspace.Manager, error) {
	return workspace.New(cfg, paths.System, paths.Custom, llmClient, obClient, mcp, ctx)
}

// provideDefaultRouter 暴露默认工作空间的 Router 给 debug 触发与关闭等待。
func provideDefaultRouter(manager *workspace.Manager) *speech.Router {
	if def := manager.Default(); def != nil {
		return def.Router
	}
	return nil
}

// provideDefaultPrompt 暴露默认工作空间持有的共享提示词（保持 App.Prompt 字段语义）。
func provideDefaultPrompt(manager *workspace.Manager) *config.PromptConfig {
	if def := manager.Default(); def != nil {
		return def.Prompt
	}
	return nil
}

// provideOneBot 建 OneBot 12 出站客户端。
// 常见部署所有账号共用一个实现端地址（im.api_base）；im.accounts 只做按账号覆盖。
func provideOneBot(loaded loadedConfig) *onebot.Client {
	accounts := make([]onebot.Account, 0, len(loaded.IMAccounts))
	for _, account := range loaded.IMAccounts {
		accounts = append(accounts, onebot.Account{ID: account.ID, APIBase: account.APIBase})
	}
	return onebot.NewClient(loaded.IMAPIBase, accounts, loaded.IMToken)
}

// provideIMServer 建 IM 入站入口。
// 监听地址与 token 在启动时固化（与 Web 端口一致），配置热更新不会换端口。
func provideIMServer(cfg config.Snapshot, consumer im.EventConsumer) *im.Server {
	current := cfg()
	return im.NewServer(current.IMListenAddr, current.IMToken, consumer)
}

// provideBuiltinImageMCP 在 llm.image_max>0 时启动内嵌「看图」MCP 服务（提供 view_image）。
//
// 它绑端口，是这里唯一有真实副作用的 provider；但它的产物确实要进依赖图——
// 地址会被 derive 写进快照，不经过图就只能靠全局变量传递。
// 启动失败不致命（与改造前一致）：只记日志、返回 nil，本会话没有 view_image 工具。
func provideBuiltinImageMCP(loaded loadedConfig) *mcpserver.Server {
	if loaded.LLMConfig.ImageMax <= 0 && !loaded.AppHarness.Enabled && !loaded.AppHarness.ChannelTaskEnabled {
		return nil
	}

	builtinServer := mcpserver.New(
		mcpserver.DefaultFetcher(loaded.LLMConfig.ImageLocalDirs...),
		loaded.McpBuiltinToken,
	)
	var addr string
	var err error
	if loaded.AppHarness.ChannelTaskEnabled {
		// 通讯平台任务跑在远程沙箱时，沙箱里的插件也要访问本内嵌 MCP（查群消息、云文档、看图）：
		// 监听通配地址供沙箱访问（鉴权为 McpBuiltinToken 或平台会话短期 pst_ 令牌）。
		addr, err = builtinServer.StartAt(wildcardListenAddr(loaded.AppHarness.MCPListenAddr))
	} else if loaded.AppHarness.Enabled {
		// harness 需要稳定地址配置 mcp-client；项目知识工具与 view_image 同端点。
		addr, err = builtinServer.StartAt(loaded.AppHarness.MCPListenAddr)
	} else {
		addr, err = builtinServer.Start()
	}
	if err != nil {
		logutil.Error("内嵌 MCP 服务启动失败，本会话无 view_image/项目知识工具", "err", err)
		return nil
	}
	if !loaded.MCPConfig.Enabled {
		logutil.Warn("启用内嵌 MCP 自动开启 mcp.enabled")
	}
	logutil.Info("内嵌 MCP 服务已启动", "url", addr, "带Bearer鉴权", loaded.McpBuiltinToken != "",
		"harness对接", loaded.AppHarness.Enabled, "本地图片目录", strings.Join(loaded.LLMConfig.ImageLocalDirs, ","))
	return builtinServer
}

// provideBuiltinImageAddr 从服务句柄取出实际监听地址，供 derive 写进快照。
//
// 拆成两个 provider 是被 Wire 逼的：它只认"第二个返回值是 error 或 func()"的多返回值。
// 拆开其实更清楚——"起服务"和"问它监听在哪"本来就是两件事。
func provideBuiltinImageAddr(builtinServer *mcpserver.Server) builtinImageAddr {
	if builtinServer == nil {
		return ""
	}
	// 若监听在 0.0.0.0（为远程沙箱开放），本机客户端仍走 127.0.0.1 回环访问。
	u, err := url.Parse(builtinServer.Addr())
	if err == nil {
		switch u.Hostname() {
		case "0.0.0.0", "::", "":
			u.Host = net.JoinHostPort("127.0.0.1", u.Port())
			return builtinImageAddr(u.String())
		}
	}
	return builtinImageAddr(builtinServer.Addr())
}

func wildcardListenAddr(listenAddr string) string {
	_, port, err := net.SplitHostPort(strings.TrimSpace(listenAddr))
	if err != nil || port == "" {
		port = "19100"
	}
	return net.JoinHostPort("0.0.0.0", port)
}

// provideDerivedConfig 把"只有本进程知道"的运行期值贴到配置上，得到可以发布的快照内容。
func provideDerivedConfig(loaded loadedConfig, addr builtinImageAddr) *config.Config {
	return deriveConfig(loaded.Config, addr)
}

// provideConfigStore 建快照存储。之后所有消费者读到的都是这里发布出去的版本。
func provideConfigStore(initial *config.Config) *store.Store[config.Config] {
	return store.NewStore(initial)
}

// provideConfigSnapshot 把 Store.Get 的方法值当作 config.Snapshot 提供出去。
//
// 包一层而不是直接用配置存储：config.Snapshot 是 func() *Config，
// 消费者拿到的是"取当前快照"这个动作，而不是一个看起来恒定的指针。
func provideConfigSnapshot(target *store.Store[config.Config]) config.Snapshot {
	return target.Get
}

// provideWebServer 建 Web 管理面板；web_port<=0 时返回 nil（面板整体禁用）。
//
// 条件构造只能放进 provider：Wire 没有"按运行期条件二选一"的表达能力。
// 返回 nil 是它的惯用写法——下游要么判空，要么像 App 那样把 nil 当作"没启用"。
func provideWebServer(cfg config.Snapshot, obClient *onebot.Client, workspaces *workspace.Manager) *webserver.Server {
	if cfg().WebPort <= 0 {
		return nil
	}
	return webserver.New(cfg, obClient, workspaces)
}

// provideMetricsServer 建指标端点；metrics_addr 配成 off 时返回 nil。
func provideMetricsServer(addr string, registry *telemetry.Registry) *telemetry.MetricsServer {
	if addr == config.MetricsAddrOff {
		return nil
	}
	return telemetry.NewMetricsServer(addr, registry)
}

// configWatcher 包装主配置监听器（与 promptObserver 同为 *store.Observer，但用独立类型
// 让 Wire 能区分两个依赖）。
type configWatcher struct{ *store.Observer }

// provideConfigWatcher 建主配置变更监听器。
//
// 只检测 config.yaml / secret.yaml 是否变化并提示重启，**不再替换运行时配置快照**。
// 原因：主配置里大量字段在启动时就被各组件捕获（监听端口、鉴权中间件、MCP/OneBot 客户端、
// 限速/熔断器、harness 子进程、平台 service 缓存等），只有部分组件每次调用动态读 cfg()；
// 运行时替换快照会造成"半新半旧"的不一致状态且不易察觉。提示词与 i18n 的独立热重载
// 不受影响（见 providePromptObserver / RunLocaleWatch）。
func provideConfigWatcher(sources config.Sources) *configWatcher {
	return &configWatcher{Observer: newConfigWatcher(sources, configWatchInterval)}
}

func newConfigWatcher(sources config.Sources, interval time.Duration) *store.Observer {
	poller := store.NewFilePoller(interval, sources.Config, sources.Secret)
	return store.NewObserver(poller, func() {
		if _, err := config.Load(sources); err != nil {
			logutil.Warn("配置文件已变更，但新配置解析失败，继续使用启动时的配置；请修正后重启主程序生效", "err", err)
			return
		}
		logutil.Warn("配置文件（config.yaml / secret.yaml）已变更；主程序不会热加载主配置，请重启主程序使新配置生效（提示词与 i18n 仍支持热重载）")
	})
}

// providePromptObserver 建提示词监听器。
// 提示词只有全局两份，所有工作空间共享；变化后重读一次并重建各 Router。
func providePromptObserver(manager *workspace.Manager, paths promptPaths) *store.Observer {
	return store.NewObserver(
		store.NewFilePoller(configWatchInterval, paths.System, paths.Custom),
		manager.ReloadPrompts,
	)
}

// provideApp 组装 App。
//
// 这里用自定义 provider 而**不是** wire.Struct：
//
//   - wire.Struct 只能填导出字段，而 configWatcher / promptObserver 是非导出的，
//     它们又必须被 Start() 用到；
//   - App 上有两类东西混在一起——"依赖图里的节点"与"生命周期状态"
//     （ctx / stop / closeOnce）。后者由 build.go 在拿到 ctx 之后赋值，
//     不属于图的一部分，wire.Struct 也没法区分。
//
// 于是：图里的东西全部经参数进来、在这里落位；生命周期状态留给 build.go 收尾。
func provideApp(
	cfg config.Snapshot,
	promptCfg *config.PromptConfig,
	llmClient llm.Client,
	obClient *onebot.Client,
	mcpManager *mcpclient.Manager,
	builtinMCP *mcpserver.Server,
	workspaces *workspace.Manager,
	messageRouter *speech.Router,
	messageBot *bot.Bot,
	imServer *im.Server,
	web *webserver.Server,
	metrics *telemetry.MetricsServer,
	configWatcher *configWatcher,
	promptObserver *store.Observer,
) *App {
	return &App{
		Config:         cfg,
		Prompt:         promptCfg,
		LLM:            llmClient,
		OneBot:         obClient,
		MCP:            mcpManager,
		BuiltinMCP:     builtinMCP,
		Workspaces:     workspaces,
		Router:         messageRouter,
		Bot:            messageBot,
		IM:             imServer,
		Web:            web,
		Metrics:        metrics,
		configWatcher:  configWatcher,
		promptObserver: promptObserver,
		webURL:         fmt.Sprintf("http://localhost:%d", cfg().WebPort),
	}
}
