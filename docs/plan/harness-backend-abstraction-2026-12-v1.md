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
    WebEndpoint(ctx context.Context, id string, port int) (string, error) // DSH Web 端口访问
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
backend.Register("local", newLocal)
backend.Register("opensandbox", newSandbox)
b, err := backend.New(backend.Options{Name: cfg.Platform.Runtime, ...})
```

未来新增后端：实现 `Backend`（或复用 `SandboxBackend` 注入自定义 `SandboxProvider`）→ `Register("e2b", ...)` → 配置 `platform.runtime: "e2b"`。`platform/session`、`/v1` API、管理台、QQ 桥接无需改动。

## 4. 分阶段落地

### 第一期（本次实施，行为不变）
- [x] 新增 `platform/backend`：`Backend` 接口、`Capabilities`/`EnvContext`、`LocalBackend`、`SandboxBackend`、注册表 `Register/New`。
- [x] `platform/session`：`Options` 增加 `Capabilities`，`Service.Capabilities()` 暴露；未显式传入时按 Provider/Bridge 推断（兼容测试直接构造）。
- [x] `web/server/platform.go`：`getPlatformService` 改为通过 `backend.New` 构建，删掉 3 处 `runtime == "opensandbox"` 分支；保存 `platformBackend` 供 DSH UI 使用。
- [x] `web/server/platform_dsh_ui.go`：用 `Backend.Capabilities().WebUI` + `Backend.WebEndpoint` 替代直接断言 `PortEndpointProvider`；`Status`/`Exec` 走 Backend；保留 DSH 专属协议（3080、日志 token、`<base>` 重写）在 DSH 反代实现内。
- [x] `app/qq_platform_bridge.go`：把 `pc.Runtime != "opensandbox"` 改为能力校验（`Capabilities.MultiSession && Capabilities.PullMode`）。
- [x] 测试：新增 `platform/backend/backend_test.go`；跑全量 `go vet` / `go test`。

### 第二期（后续，独立小步）
- [ ] 本地 DSH 进程生命周期收进 `LocalBackend`：给 `harness.Manager` 拆出 `Ensure(ctx) error`（不阻塞），`LocalBackend.Start` 在本地模式真正确保 DSH 在线；`App.Start` 不再单独拉起本地 DSH。
- [ ] DSH Web 访问细节（端口 3080、`/tmp/harness-dsh.log` token 提取、`/connect`、`<base>` 重写）收成 DSH 专属 `WebAccess` 能力对象，便于换其它 harness 时复用 `Backend` 接口。
- [ ] `config/section_platform.go` 的 runtime 校验改为查 Backend 注册表（或由 web/app 层启动时校验），去掉硬编码 `local|opensandbox`。

### 第三期（扩展新后端时）
- 新增云沙盒：实现 `SandboxProvider`（Start/Stop/Status/Exec/Logs/Copy/可选 PortEndpoint）→ `backend.Register("xxx", ...)` 复用 `SandboxBackend`。
- 新增本地 harness：实现 `Backend`（自有 Bridge/Env/WebEndpoint）→ `backend.Register("yyy", ...)`。

## 5. 兼容性与风险

- 第一期是纯内部重构：`platform/session.Options` 原有字段保留，行为与配置完全不变；`config.yaml` 无需改动。
- `web/server` 测试中直接注入 `platformSessionSvc`（未走 `getPlatformService`）的场景，`getPlatformBackend` 会按已有 Provider 现场构造 Backend 兜底，不破坏现有测试。
- QQ 任务能力校验从字符串改为 `Capabilities`，需保证 `NewService` 对未显式传 Capabilities 的调用方（测试）能自动推断出 `MultiSession/PullMode`。
- 第二期涉及本地 DSH 进程生命周期迁移，单独评估后再做，避免与本次重构混在一起。
