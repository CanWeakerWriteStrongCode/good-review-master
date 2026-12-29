// Package app 是本程序的组合根（composition root）：唯一负责构造、启动与关闭全部运行时对象的地方。
//
// 依赖关系只在这里接线，因此除 main 包外不应 import 本包——组件需要别的组件时，
// 应当在 app 里注入，而不是让组件之间互相 import 或去读包级全局。
package app

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"good-review-master/bot"
	"good-review-master/config"
	"good-review-master/config/store"
	"good-review-master/groupfiles"
	harnessmgr "good-review-master/harness"
	"good-review-master/im"
	"good-review-master/imagefiles"
	"good-review-master/internal/testutil"
	"good-review-master/knowledge"
	"good-review-master/llm"
	"good-review-master/logutil"
	"good-review-master/mcpclient"
	"good-review-master/mcpserver"
	"good-review-master/onebot"
	platformsession "good-review-master/platform/session"
	"good-review-master/projectworkspace"
	"good-review-master/speech"
	"good-review-master/telemetry"
	webserver "good-review-master/web/server"
	"good-review-master/workspace"
)

// App 是全部运行时对象的聚合体：字段在 New 中一次性装配完成，之后只读。
type App struct {
	// Config 取当前配置快照。**每次用到时调一次，不要缓存返回值**（见 config.Snapshot 的约定）。
	Config     config.Snapshot
	Prompt     *config.PromptConfig
	LLM        llm.Client
	FakeLLM    *testutil.FakeLLM // 仅测试模式非 nil
	OneBot     *onebot.Client
	MCP        *mcpclient.Manager
	BuiltinMCP *mcpserver.Server // 未启用看图（image_max<=0）或启动失败时为 nil
	Workspaces *workspace.Manager
	Router     *speech.Router // 默认工作空间的 Router（debug 触发/兼容）
	Bot        *bot.Bot
	IM         *im.Server               // OneBot 12 事件入口
	Web        *webserver.Server        // web_port<=0 时为 nil
	Metrics    *telemetry.MetricsServer // metrics_addr=off 时为 nil

	// 下面这两类**不属于依赖图**，所以没走 Wire，由 build.go 在装配后赋值：
	//
	//  - 生命周期状态：ctx/stop/closeOnce 说的是"什么时候结束"，不是"由什么造出来"；
	//  - 只在这层用到的收尾钩子：shutdownTrace 是 telemetry.InitTracing 的返回值
	//    （设置全局 TracerProvider 是副作用），webURL 只是给启动日志用的一行字。
	ctx           context.Context // 生命周期 context：收到 SIGINT/SIGTERM 或 Shutdown 时取消
	stop          context.CancelFunc
	closeOnce     sync.Once
	webURL        string // 启动时算好的面板地址，只用于启动日志
	shutdownTrace func(context.Context) error

	// 两个监听器：构造在依赖图里（见 providers.go），Start() 负责跑起来。
	// 它们不进导出字段，因为除了本包没人该碰。
	// configWatcher 只检测主配置变更并提示重启（不替换快照）；promptObserver 仍负责提示词热重载。
	configWatcher  *configWatcher
	promptObserver *store.Observer

	// harness 自动启动器：harness.enabled && auto_start 且非测试模式时由 build.go 装配。
	harness *harnessmgr.Manager

	// workspaceRoot 是解析后的 harness.workspace_root（绝对路径），
	// 与 harness.Options.SessionDir（HARNESS_HUB_SESSION_CWD）共用同一目录；
	// projectworkspace worker 按它在 projects/<workspace_id>/<project_id>/<group_ref>/
	// 群窗口内同步 code/、output/、knowledge/。
	// 由 build.go 在装配后赋值（配置与工作目录只有组合根知道）。
	workspaceRoot string
}

// Ctx 返回应用生命周期 context。
func (a *App) Ctx() context.Context { return a.ctx }

// Start 启动消息消费、IM 事件入口、Web 管理面板与配置监听，不阻塞。
// MCP 建连已在 New 中完成（内嵌看图的地址必须参与装配），故这里不再启动它。
func (a *App) Start() {
	// 任务指令桥接：workspace.Router 的 #新建任务/#项目查询/... 默认投给本地 harness 插件；
	// 当 app_harness.mode=platform_sandbox 时改投平台 Session（OpenSandbox 沙箱内的完整 Super Agent），不依赖本地 DSH。
	if a.Workspaces != nil && a.Config != nil {
		if a.Web != nil {
			// 统一渠道发送出口：平台 reply 事件投递与本地 /internal/channel/send 都经 ChannelAdapter.Send。
			qqSender := qqChannelAdapter{obClient: a.OneBot, store: a.Workspaces.StateStore()}
			a.Web.SetChannelReplySender(func(ctx context.Context, channel, ws, group, text, replyTo, mention string) error {
				switch channel {
				case qqChannelName:
					return qqSender.Send(ctx, ChannelOutbound{WorkspaceID: ws, GroupID: group, Text: text, ReplyTo: replyTo, Mention: mention})
				default:
					return fmt.Errorf("渠道 %q 未注册回复适配器", channel)
				}
			})
		}
		if a.Config().AppHarness.Mode == config.AppHarnessModePlatformSandbox {
			a.Workspaces.SetTaskBridge(newQQChannelTaskBridge(a.Config, a.Workspaces, func() (*platformsession.Service, error) {
				if a.Web == nil {
					return nil, errors.New("Web 面板未启用，平台会话服务不可用")
				}
				return a.Web.PlatformSessionServiceForApp()
			}))
			logutil.Info("通讯平台任务已接入平台远程沙箱（当前渠道：QQ；本地 DSH 不再拉起）")
		} else {
			a.Workspaces.SetTaskBridge(newHarnessTaskBridge(a.Config, a.Workspaces))
		}
		// 内嵌 MCP 允许平台沙箱用会话级 pst_ 短期令牌访问（与 McpBuiltinToken 并存）。
		if a.BuiltinMCP != nil && a.Web != nil {
			a.BuiltinMCP.SetExtraTokenValidator(a.Web.VerifyPlatformMCPToken)
			a.BuiltinMCP.SetExtraTokenScopeValidator(a.Web.VerifyPlatformMCPScope)
		}
	}

	// 消费循环先起：启动时各工作空间会从共享 state.db 按 workspace_id 恢复最近消息，
	// 这期间到达的事件在队列里等着，缓存顺序仍是"先旧后新"。
	go a.Bot.Run(a.ctx)

	// IM 入口与消费循环同时起：实现端可能立刻推事件，
	// 此时 Bot 的入站队列负责缓冲，不丢消息。
	go func() {
		if err := a.IM.Start(); err != nil {
			logutil.Error("IM 事件入口异常退出", "err", err)
		}
	}()

	// 群文件后台下载：把已映射项目群的 file 消息段拉成本地副本（项目知识的事实源）。
	if a.Workspaces != nil && a.Config != nil {
		if store := a.Workspaces.StateStore(); store != nil {
			if a.BuiltinMCP != nil {
				a.BuiltinMCP.SetKnowledge(knowledge.New(store, a.Config))
			}
			worker := groupfiles.New(store, a.Config)
			go worker.Run(a.ctx)
			// 群图片后台下载：image 消息段拉入 files.root 内容寻址库，供项目图片投影与 view_image 使用。
			imgWorker := imagefiles.New(store, a.Config)
			go imgWorker.Run(a.ctx)
			// 项目知识投影：群文件/图片/object_storage/repo_url 同步到 harness 项目工作区，供 DSH 直接读文件。
			wsWorker := projectworkspace.New(store, a.Config, a.workspaceRoot)
			go wsWorker.Run(a.ctx)
		}
	}

	// 主配置变更监听：只提示重启，不热替换运行时快照。
	go func() {
		if err := a.configWatcher.Run(a.ctx); err != nil {
			logutil.Error("配置监听退出", "err", err)
		}
	}()

	// 提示词监听同理：挂在同一个 ctx 上，退出时一起收
	go func() {
		if err := a.promptObserver.Run(a.ctx); err != nil {
			logutil.Error("提示词监听退出", "err", err)
		}
	}()

	// 指标端点：绑不上不该拖垮主流程（指标是附加能力），只记一条错误。
	// 真实场景：9100 被别的进程占了，此时机器人照常干活，只是没有指标可抓。
	if a.Metrics != nil {
		go func() {
			if err := a.Metrics.Start(); err != nil {
				logutil.Error("指标端点异常退出", "addr", a.Metrics.Addr(), "err", err)
			}
		}()
		logutil.Info("指标端点已启动", "addr", "http://"+a.Metrics.Addr()+"/metrics")
	}

	if a.Web == nil {
		return
	}
	go func() {
		if err := a.Web.Start(); err != nil {
			logutil.Error("Web 服务异常退出", "err", err)
		}
	}()
	// 错误文案的监听：也挂在这个 ctx 上，退出时一起收。
	// 它只是轮询一个目录，即使一直不启也不会堵住别的组件，但泄露一个 goroutine 总归不对。
	go func() {
		if err := a.Web.RunLocaleWatch(a.ctx); err != nil {
			logutil.Error("语言文件监听退出", "err", err)
		}
	}()
	logutil.Info("Web 管理面板已启动", "addr", a.webURL)

	// DeepSeek harness 自动启动：异步进行（首次可能要安装插件/npx 拉包），不阻塞主流程。
	if a.harness != nil {
		go a.harness.Run(a.ctx)
	}
}

// Run 启动全部组件并阻塞，直到收到退出信号；随后完成优雅关闭。
// 关闭节点的失败只记日志、不改变退出码，因此无返回值。
func (a *App) Run() {
	a.Start()
	<-a.ctx.Done()
	logutil.Info("收到退出信号，正在关闭...")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a.Shutdown(ctx)
}

// Shutdown 按序优雅关闭，幂等（重复调用只执行一次）。
// 顺序与信号触发时一致：取消 ctx → Web → 指标 → IM 入口 → 路由 goroutine → MCP → 内嵌看图 MCP。
func (a *App) Shutdown(ctx context.Context) {
	a.closeOnce.Do(func() {
		// 先取消 ctx：停消费循环、取消在途 LLM 调用，并释放信号监听
		a.stop()

		// DeepSeek harness 不随主程序退出：保留运行，下次启动直接复用已有实例。
		if a.harness != nil {
			logutil.Info("DeepSeek harness 保持运行，等待下次启动复用")
		}

		if a.Web != nil {
			if err := a.Web.Shutdown(ctx); err != nil {
				logutil.Error("Web 服务关闭失败", "err", err)
			}
		}

		if a.Metrics != nil {
			if err := a.Metrics.Shutdown(ctx); err != nil {
				logutil.Warn("指标端点关闭失败", "err", err)
			}
		}

		// IM 入口在等待路由 goroutine 之前关：先停止接收新事件，
		// 再等在途的锐评跑完，关闭语义才完整。
		if err := a.IM.Shutdown(ctx); err != nil {
			logutil.Warn("IM 事件入口关闭失败", "err", err)
		}

		if a.Workspaces != nil {
			if err := a.Workspaces.Wait(); err != nil {
				logutil.Error("等待 goroutine 退出失败", "err", err)
			}
			// 在途任务全部结束后再关库：异步写队列要先排空，否则最后几条消息会丢。
			a.Workspaces.Close()
		}

		// 关闭 MCP 会话（stdio 子进程随之终止）。Close 目前恒返回 nil——
		// 子进程退出码只记 WARN，不算关闭失败（见 mcpclient.Manager.Close 的说明）。
		if err := a.MCP.Close(); err != nil {
			logutil.Error("关闭 MCP 服务失败", "err", err)
		}
		if a.BuiltinMCP != nil {
			if err := a.BuiltinMCP.Close(); err != nil {
				logutil.Warn("关闭内嵌 MCP 服务失败", "err", err)
			}
		}

		// 追踪放最后收：它要把批处理里还没上报的 span 冲刷出去，
		// 前面那些组件的关闭动作本身也可能产生 span。
		if a.shutdownTrace != nil {
			if err := a.shutdownTrace(ctx); err != nil {
				logutil.Warn("链路追踪关闭失败（末尾一批 span 可能丢失）", "err", err)
			}
		}

		logutil.Info("已安全退出")
	})
}
