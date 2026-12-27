# Harness Backend 中间层抽象（2026-12）

## 1. 背景与目标

平台要同时操控两种执行形态的 DeepSeek Harness（DSH）：

- **本地单机 harness**（`platform.runtime=local`）：复用本机单个 DSH 进程，由 `harness.Manager` 拉起/复用，Run 由控制面通过插件 HTTP 入口推送（`HTTPBridge`），每会话只分配本地目录。
- **沙盒 harness**（`platform.runtime=opensandbox`）：每个 Session 一个 OpenSandbox 容器，Run 由沙箱内插件主动拉取（`PullQueueBridge`），环境变量在创建沙箱时注入，DSH Web 界面经端口代理反代。

目标：在已有 `platform/sandbox.SandboxProvider`（实例生命周期原语）之上，再抽象一层 **Harness Backend**，把「平台操控 harness 的完整语义」收口，使：

1. 上层（`platform/session`、`/v1` API、管理台、QQ 桥接）不再出现 `runtime == "opensandbox"` 之类的字符串分支；
2. 本地 harness 与沙盒 harness 对上层是同一套 `Backend` 接口；
3. 以后扩展新沙盒（E2B、K8s、其它容器 runtime）或新本地 harness，只需实现 `SandboxProvider` / `Backend` 并注册一个名字，其它层不用改。

## 2. 现状缺口

已有 `platform/sandbox.SandboxProvider`（`Start/Stop/Status/Exec/Logs/CopyIn/CopyOut`）与可选 `PortEndpointProvider`，实现有 `LocalProcessProvider`、`OpenSandboxProvider`。但 harness 语义散落：

| 关注点 | 现在在哪 | 问题 |
| --- | --- | --- |
| Provider / Bridge / EnvForSession / SerializePull / 恢复策略 | `web/server/platform.go` 的 `getPlatformService`（3 处 `runtime == "opensandbox"`） | 新增后端要改平台装配代码 |
| 会话环境变量拼装 | `web/server/platform.go`（沙箱通用）、`app/qq_platform_bridge.go`（QQ 会话）、`harness/env.go`（本地 DSH） | 三套逻辑，模型/MCP 地址改写易漏 |
| 本地 DSH 进程生命周期 | `harness.Manager`（`app/build.go` 装配、`app/app.go` 启动） | 与 `LocalProcessProvider` 分离，本地模式 `Start` 只建目录不确保 DSH 在线 |
| DSH Web 访问 | `web/server/platform_dsh_ui.go` 直接断言 `PortEndpointProvider`，硬编码 3080 / 日志路径 / token | 本地模式只能 501，换 harness/沙盒绑死 |
| 能力判断 | `config/section_platform.go` 写死 `local|opensandbox`；`app/qq_platform_bridge.go` 写死 `runtime != "opensandbox"` | 新后端需要改多处 |

## 3. 分层设计

```
控制面（web/server / app / platform/session）
        │  只依赖 Backend 接口
        ▼
Harness Backend（platform/backend，本计划新增）
  ├── LocalBackend      → harness.Manager + LocalProcessProvider + HTTPBridge
  └── SandboxBackend    → 任意 SandboxProvider + PullQueueBridge + 环境变量注入
        │  实例生命周期原语
        ▼
SandboxProvider（platform/sandbox，已有）
  ├── OpenSandboxProvider
  ├── LocalProcessProvider
  └── 未来：E2B / K8s / ...
```

### 3.1 Backend 接口

```go
// platform/backend
type Backend interface {
    platformsandbox.SandboxProvider // Name/Start/Stop/Status/Exec/Logs/CopyIn/CopyOut

    Capabilities() platformsession.Capabilities // {Exec, WebUI, MultiSession, PullMode}
    Bridge() platformsession.Bridge             // HTTPBridge（本地推送）| PullQueueBridge（沙箱拉取）
    SerializePull() bool                        // 拉取模式下是否严格串行领取
    EnvForSession(EnvContext) map[string]string // 创建会话时注入的环境变量
    Recover(ctx context.Context, svc *platformsession.Service) // 启动恢复策略
    WebEndpoint(ctx context.Context, id string, port int) (string, error) // Web UI 端口访问地址
    WebUI() WebUIAccessor // Web UI 访问细节（端口、启动 token 提取）；不支持时返回 nil
}
```

`EnvContext{SessionID, IssueToken}` 把 `pst_` 令牌签发能力以函数注入，避免 Backend 反向依赖 `session.Service` 实例。

### 3.2 能力声明

`platformsession.Capabilities`：

- `Exec`：是否支持 `dsh-exec` / Shell 侧栏；
- `WebUI`：是否支持 `/harness-ui` 内嵌 DSH Web 反代（Sandbox 由 `PortEndpointProvider` 推断；Local 为 false）；
- `MultiSession`：是否每会话独立隔离实例（Local 为 false，QQ 任务要求 true）；
- `PullMode`：Run 是否由 harness 侧拉取（Sandbox 为 true，Local 为 false）。

上层据此决定 501 / 前置校验，不再判断 `runtime` 字符串。

### 3.3 注册与扩展

`platform/backend` 提供简单注册表：

```go
backend.Register("local", platformsession.Capabilities{Exec: true}, newLocal)
backend.Register("opensandbox", platformsession.Capabilities{Exec: true, WebUI: true, MultiSession: true, PullMode: true}, newSandbox)
b, err := backend.New(backend.Options{Name: cfg.Platform.Runtime, ...})
```

未来新增后端：实现 `Backend`（或复用 `SandboxBackend` 注入自定义 `SandboxProvider`）→ `Register("e2b", ...)` → 配置 `platform.runtime: "e2b"`。`platform/session`、`/v1` API、管理台、QQ 桥接无需改动。

## 4. 分阶段落地

### 第一期（已完成，行为不变）
- [x] 新增 `platform/backend`：`Backend` 接口、`Capabilities`/`EnvContext`、`LocalBackend`、`SandboxBackend`、注册表 `Register/New`。
- [x] `platform/session`：`Options` 增加 `Capabilities`，`Service.Capabilities()` 暴露；未显式传入时按 Provider/Bridge 推断（兼容测试直接构造）。
- [x] `web/server/platform.go`：`getPlatformService` 改为通过 `backend.New` 构建，删掉 3 处 `runtime == "opensandbox"` 分支；保存 `platformBackend` 供 DSH UI 使用。
- [x] `web/server/platform_dsh_ui.go`：用 `Backend.Capabilities().WebUI` + `Backend.WebEndpoint` 替代直接断言 `PortEndpointProvider`；`Status`/`Exec` 走 Backend；保留 DSH 专属协议（3080、日志 token、`<base>` 重写）在 DSH 反代实现内。
- [x] `app/qq_platform_bridge.go`：把 `pc.Runtime != "opensandbox"` 改为能力校验（`Capabilities.MultiSession && Capabilities.PullMode`）。
- [x] 测试：新增 `platform/backend/backend_test.go`；跑全量 `go vet` / `go test`。

### 第二期（已完成）
- [x] 本地 DSH 进程生命周期收进 `LocalBackend`：
  - `harness.Manager` 拆出非阻塞的就绪保障方法 `Ensure(ctx) error`（`ensureMu` 串行化防并发重复拉起；在线实例直接复用；本进程已拉起未退出则只等插件就绪；子进程脱离父进程）。`Manager.Run` 改为调用 `Ensure`。
  - `Backend.Options` 增加 `LocalHarness func() LocalHarnessEnsurer`，由 `web/server` 注入（`Server.SetLocalHarnessEnsurer`），避免 `platform/backend` 反向依赖 `harness` 包。`LocalBackend.Start` 先调 `Ensure` 再执行本地目录分配（`LocalProcessProvider.Start`）。
  - 说明：`App.Start` 仍保留 `go a.harness.Run(a.ctx)` 用于非平台 / legacy 本地 SuperAgent 路径的自动拉起；`Ensure` 与 `Run` 内部共用同一 `Manager` 状态与 `ensureMu`，两者并发/重复调用幂等，不会重复拉起 DSH。
- [x] DSH Web 访问细节下沉到 `Backend` 的 `WebUI() WebUIAccessor`：
  - `WebUIAccessor` 提供 `Port() int`（DSH Web 端口，当前 3080）与 `FetchLaunchToken(ctx, provider, id)`（Exec 读取 `/tmp/harness-dsh.log` 尾部并用正则提取最后一个 token）。`SandboxBackend` 在 `Capabilities().WebUI` 为真时返回 `dshWebUI{}`，`LocalBackend` 返回 nil。
  - `platform_dsh_ui.go` 不再硬编码端口与 token 日志提取，统一通过 `webUI := be.WebUI()` 获取；票据/Cookie 会话保持、`<base>` 重写、Host/Origin 重写等 HTTP 反代协议逻辑仍留在 `platform_dsh_ui.go`（属于浏览器↔DSH Web 协议适配，不属于后端生命周期）。
- [x] runtime 校验去硬编码：
  - `config/section_platform.go` 不再写死 `local|opensandbox`，只校验 `platform.runtime` 是合法标识符（字母/数字/下划线/连字符）；`qq_task_enabled` 只校验 `enabled` 与 `public_base_url` 非空。
  - `app/build.go` 启动时执行 `validatePlatformRuntime`：当 `platform.enabled=true` 时，校验 `platformbackend.Known(runtime)`（已注册后端），且 `qq_task_enabled=true` 时校验 `StaticCapabilities` 具备 `MultiSession && PullMode`。之所以放在 app 层而非 config 包，是因为 `config` 若 import `platform/backend` 会经 `session → state → config` 形成循环依赖。
  - 注册表升级为 `Register(name, staticCaps, builder)` 并新增 `StaticCapabilities(name)` 与 `Names()`（排序返回已注册后端名）。

### 后续扩展指引（新增后端时）
- 新增云沙盒：实现 `platform/sandbox.SandboxProvider`（Start/Stop/Status/Exec/Logs/Copy/可选 PortEndpoint）→ 复用 `SandboxBackend` 以 `backend.Register("xxx", caps, builder)` 注册 → 配置 `platform.runtime: "xxx"`。`platform/session`、`/v1` API、管理台、QQ 桥接（只要声明 `MultiSession && PullMode`）无需改动。
- 新增本地 harness：实现 `Backend`（自有 Bridge/Env/WebUI 能力）→ `backend.Register("yyy", ...)`。
- 新增非 DSH 的 Web 界面 harness：实现自定义 `WebUIAccessor`（`Port` 与 `FetchLaunchToken`）即可接入现有 `/harness-ui` 反代与票据/Cookie 机制。

### 第三期（扩展新后端时）
- 新增云沙盒：实现 `SandboxProvider`（Start/Stop/Status/Exec/Logs/Copy/可选 PortEndpoint）→ `backend.Register("xxx", ...)` 复用 `SandboxBackend`。
- 新增本地 harness：实现 `Backend`（自有 Bridge/Env/WebEndpoint）→ `backend.Register("yyy", ...)`。

## 5. 兼容性与风险

- 第一期是纯内部重构：`platform/session.Options` 原有字段保留，行为与配置完全不变；`config.yaml` 无需改动。
- `web/server` 测试中直接注入 `platformSessionSvc`（未走 `getPlatformService`）的场景，`getPlatformBackend` 会按已有 Provider 现场构造 Backend 兜底，不破坏现有测试。
- QQ 任务能力校验从字符串改为 `Capabilities`，`NewService` 对未显式传 Capabilities 的调用方（测试）能自动推断出 `MultiSession/PullMode`。
- 第二期对 `Backend` 接口新增了 `WebUI()` 方法，外部若自行实现了 `Backend` 接口需补该方法（内建 `LocalBackend`/`SandboxBackend` 已实现）。
