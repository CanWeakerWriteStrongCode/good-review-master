# 通讯平台任务桥接通用化（去 QQ 特化）方案 v1

> 状态：已实施（2026-12-28）
> 日期：2026-12-28
> 关联：[harness-backend-abstraction-2026-12-v1](harness-backend-abstraction-2026-12-v1.md)、[cloud-harness-platform-phasing-2026-12-v1](cloud-harness-platform-phasing-2026-12-v1.md)、[deployment](../architecture/deployment.md)
> 说明：原 `platform.qq_task_*` 能力已全链路改为通讯平台/渠道通用抽象（`channel_task_*` / `ChannelAdapter` / `channel_task`），QQ 作为首个渠道实现。当前为开发阶段，**旧配置名、旧 Run 协议、旧会话元数据、旧 HTTP/内部接口路径全部直接替换，不保留任何兼容别名或回滚双读**。

## 1. 背景与目标

原“QQ 群任务 → 平台 Session（远程沙箱内 Super Agent）”链路把 QQ 名字贯穿了配置、Run 协议、会话元数据、鉴权绑定、代码符号、沙箱环境注入与插件接口，导致接入第二个通讯平台时需要改动通用层。

本次改造目标：

1. 通用层命名与协议中不再出现 `qq`（渠道适配器内部除外）；
2. 抽出 `ChannelAdapter` 渠道适配接口，QQ 作为第一个实现；
3. 插件业务接口、Go 内部接口与配置、Run 协议、会话元数据一起改为通用命名，不做旧名兼容；
4. QQ 群任务的派活、审批、回群发送、知识/MCP scope 隔离行为保持不变；
5. 不改造 `platform/backend` / `platform/sandbox` 的 Harness Backend 抽象。

## 2. 目标分层

```
控制面（app / web/server / platform/session）
        │
        ▼
Channel Task Bridge（app/channel_platform_bridge.go）
  ├── 配置：channel_task_enabled / channel_task_template_id / channel_task_image
  ├── 会话映射：external_ref = <channel>:<workspace>:<group>，存活检查与复用
  ├── Run 投递：kind="channel_task"，input={channel, channel_payload, prompt}
  ├── 沙箱环境注入：channelSessionEnv（模型参数、GOOD_REVIEW_MCP_*、GOOD_REVIEW_AGENT_PRESET）
  └── 终态看门狗 watchPlatformRun
        │ 依赖 ▼
ChannelAdapter（app/qq_channel_adapter.go 实现）
  ├── Name() string
  ├── SessionRef(workspaceID, groupID) string
  ├── SessionKey(workspaceID, groupID, ts) string
  ├── BindingMetadata(payload) map[string]any
  └── IdempotencyKey(payload) string
        │
        ▼
QQ 渠道适配（app/qq_channel_adapter.go + app/harness_bridge.go）
  └── onebot.Event、群设置、派活权限、最近群聊 → 渠道载荷
```

插件侧（`plugins/superagent/index.js`）：

- 平台轮询领取 `kind === "channel_task"` 的 Run，按 `input.channel` 分发；`input.channel_payload` 为渠道业务载荷；
- 当前实现渠道 `qq`，调用 `handleQQChannelInboundBody`；
- 通用渠道入口 `handleChannelInboundBody` 同时服务 HTTP `POST /channel/inbound` 与平台轮询；
- 回群消息、群窗口映射、任务状态机通过插件 HTTP `/channel/*` 与 Go 内部接口 `/internal/channel/*`、`/internal/tasks/*` 完成。

## 3. 命名与协议变更（直接替换，无兼容）

| 层级 | 旧名 | 新名 |
|---|---|---|
| 配置开关 | `platform.qq_task_enabled` / `QQTaskEnabled` | `platform.channel_task_enabled` / `ChannelTaskEnabled` |
| 配置模板 | `platform.qq_task_template_id` / `QQTaskTemplateID` | `platform.channel_task_template_id` / `ChannelTaskTemplateID` |
| 配置镜像 | `platform.qq_task_image` / `QQTaskImage` | `platform.channel_task_image` / `ChannelTaskImage` |
| Run kind | `"qq_task"` | `"channel_task"` |
| Run 载荷 | `input.qq` | `input.channel = "qq"` + `input.channel_payload` |
| 会话元数据 | `qq_workspace_id` / `qq_group_id` / `qq_project_id` / `qq_root_id` | `channel_workspace_id` / `channel_group_id` / `channel_project_id` / `channel_root_id` + `channel = "qq"` |
| 外部引用 / 会话键 | `qq:<ws>:<group>` / `qq:<ws>:<group>:<ts>` | `<channel>:<ws>:<group>` / `<channel>:<ws>:<group>:<ts>`（QQ 生成结果值不变，由适配器按渠道名生成） |
| 令牌 scope 类型 | `platformQQBinding` / `platformQQBindingForToken` / `ctxKeyPlatformQQBinding` | `platformChannelBinding` / `platformChannelBindingForToken` / `ctxKeyPlatformChannelBinding` |
| Go 内部接口 | `/internal/qq/{health,sessions,session,settings,send}` | `/internal/channel/{health,sessions,session,settings,send}` |
| 插件 HTTP 接口 | `/qq/{health,shutdown,inbound,cancel}` | `/channel/{health,shutdown,inbound,cancel}` |
| 插件函数 / 状态 | `handleQQInboundBody` / `qqPlatformRuns` | 通用入口 `handleChannelInboundBody` + QQ 适配 `handleQQChannelInboundBody` / `channelPlatformRuns` |
| Go 桥接符号 | `app/qq_platform_bridge.go`、`newPlatformQQTaskBridge`、`buildQQTaskPayload` | `app/channel_platform_bridge.go`、`app/qq_channel_adapter.go`、`newQQChannelTaskBridge`、`buildQQChannelPayload` |

## 4. 实施文件

- 配置：`config/section_platform.go`、`config/config.go`、`config/section_harness.go`、`config/platform_test.go`、`config.yaml`、`config/config_example.yaml`
- 通用桥接与 QQ 适配：`app/channel_platform_bridge.go`、`app/qq_channel_adapter.go`、`app/harness_bridge.go`、`app/app.go`、`app/build.go`、`app/providers.go`
- 测试：`app/platform_runtime_test.go`、`app/qq_platform_e2e_test.go`、`app/channel_platform_bridge_test.go`、`platform/session/channel_bridge_test.go`、`web/server/channel_platform_scope_test.go`、`web/server/harness_internal_test.go`、`harness/manager_test.go`
- 服务端：`web/server/internal_platform_scope.go`、`web/server/harness_internal.go`、`web/server/platform.go`
- 平台衔接：`state/platform_channel.go`（外部引用活跃会话查询与串行领取）、`platform/backend/backend.go`（注释）、`platform/session/service.go`（注释）
- 插件与脚本：`plugins/superagent/index.js`、`plugins/embed.go`、`harness/manager.go`、`harness/env.go`、`scripts/start_harness.ps1`
- 文档：`docs/architecture/deployment.md`、本文件

## 5. 验证

- `go test ./...` 全量通过；
- 覆盖：配置新字段校验与默认值、运行时能力校验、`channel_task` Run 协议、会话元数据 `channel_*` 绑定与跨群 403、内部接口 `/internal/channel/*` 鉴权与 scope 隔离、插件健康检查 `/channel/health`。

## 6. 后续事项

- 修改插件后需重建沙箱镜像：`bash deploy/opensandbox-harness/build.sh`（镜像内 `plugins/superagent` 为构建期链接）；
- 后续新增渠道时实现 `ChannelAdapter`，并在插件 `handleChannelInboundBody` 中按 `channel` 名注册对应处理分支；配置仍为全局单桥接开关，多渠道路由在需要时再升级配置结构。
