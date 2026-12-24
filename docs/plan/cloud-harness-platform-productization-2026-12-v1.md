# 云 Harness 平台产品化方案 v1（Cloud Harness Platform）

> 状态：Draft
> 日期：2026-12-25
> 关联：[deployment](../architecture/deployment.md)、[super-agent-knowledge-workspace-2026-12-v1](super-agent-knowledge-workspace-2026-12-v1.md)、[实施分期规划](cloud-harness-platform-phasing-2026-12-v1.md)
> 说明：原 `remote-harness-sandbox-migration-2026-12-v1.md` 已并入本文（§6 运行时抽象与选型、§11 演进路线），不再单独维护。

## 1. 一句话

把当前项目里的「沙箱运行时 + 内嵌 MCP + Git 凭证代理 + 对象存储知识 + 会话/任务管理」沉淀为一个**公司内部云 Harness 平台**：其他业务方通过标准 API/SDK 创建会话、发消息/任务、收事件与产物，即可在隔离沙箱里运行 DSH harness；现有 `good-review`（QQ 群机器人 + 项目知识）作为第一个接入的 App 保留在业务层。

**产品定位**：**开源自托管、面向企业内网的 Coding Agent Harness 平台** —— 对标 Devin API / LangGraph Platform 的会话与事件体验、AWS AgentCore 的 Runtime/Gateway/Identity 能力分层，计算面接 E2B / OpenSandbox / agent-sandbox 等开源沙箱。

## 2. 产品边界与角色

| 角色 | 职责 | 说明 |
|---|---|---|
| **平台（Cloud Harness Platform）** | 沙箱生命周期、模板/镜像、会话与事件流、知识/代码/工具能力、鉴权与配额、审计与用量 | 不感知 QQ、群、项目业务语义 |
| **业务 App（如 good-review）** | 群 ↔ 项目映射、会话窗口（群/任务）编排、提示词与插件、派活/审批/发布 | 通过平台 API/SDK 使用云 harness；可保留自己的管理页 |
| **租户 / 接入方** | 申请 App/API Key、配置知识源（git 仓库、对象存储文档）、调用平台 | 一个部门/团队一个 Tenant，下面可有多个 App |

**关键原则**：平台提供通用原语（Session、Sandbox、Template、Knowledge Source、Credential、Event、Artifact），业务编排留在 App 层。`good-review` 的 `projects` / `project_groups` / 群窗口 / QQ 回调不应进入平台核心模型；平台只存 `tenant_id` / `app_id` / `session_key` / `external_ref`。

## 2.5 业界对标与差异化

产品化方向对标三类成熟形态，取各家之长，但不照搬其绑定关系。

### 2.5.1 对标产品与可借鉴点

| 对标产品 | 类型 | 借鉴什么 | 不照搬什么 |
|---|---|---|---|
| **Devin API（Cognition）** | 闭源 Coding Agent 云服务 | 会话式 API（create session / send message / stream events）、知识/Playbook（可复用任务模板）、组织与用量视角；把 coding agent 当“可远程调用的员工” | 闭源 SaaS、绑定其 Agent；我们不绑定单一 harness/模型 |
| **LangGraph Platform** | Agent 服务化部署平台 | **Thread / Run / Streaming / Webhook / Assistant（模板）** 的资源模型；断点续传事件流；幂等 Run；SDK 与托管运维体验 | 它只管 LLM 图/Agent 服务，不管沙箱、代码仓库与凭据 |
| **AWS Bedrock AgentCore** | 托管 Agent 平台 | 能力分层与边界：**Runtime（会话隔离、生命周期钩子）/ Gateway（MCP/工具）/ Identity（凭据与权限）/ Memory / Observability**；microVM 会话隔离；工具网关统一接入 | 公有云绑定；不含 git 凭证代理与项目文档知识；私有化不适用 |
| **Google Gemini / Vertex Agent Runtime（原 Agent Engine）** | 托管 Agent 运行时 | `runtimes / sessions / sandboxes / memory_banks` 的资源拆分；与 `kubernetes-sigs/agent-sandbox` 的 K8s 原生结合 | 与 GCP 绑定；无代码仓库凭据代理 |
| **E2B / Daytona / Modal Sandboxes / Cloudflare Sandbox SDK / Runloop / Blaxel / Vercel Sandbox** | 沙箱基础设施 | 沙箱生命周期 API（create / exec / files / snapshot / kill）、模板与环境构建、配额；作为我们计算面 Provider 接入 | 只做计算面，不做 harness 会话、知识、凭据代理、业务编排 |
| **alibaba/OpenSandbox、TencentCloud/CubeSandbox、阿里云 Agent Sandbox** | 国内开源/云沙箱 | Go SDK / K8s 部署 / E2B 兼容接口；国内网络与生态适配 | 同上，纯沙箱层 |
| **OpenHands** | 开源 Agent 平台 + Runtime | 开源多租户 Agent 平台形态：runtime 隔离、会话/事件模型、API + 管理界面；社区验证的部署方式 | 绑定其 Agent 与业务模型；我们保持 harness 可替换 |
| **Vault/OpenBao、Envoy、Docker MCP Gateway / ToolHive / ContextForge** | 身份/网关/凭据组件 | Secret Broker（租户密钥、短期 STS/token、轮换）、MCP Gateway（内置+自定义 MCP 统一鉴权/审计/配额）、网关层 TLS/限流/SSE 透传 | 不直接替换我们的 git 代理；作为周边组件或设计参考 |

### 2.5.2 我们的差异化定位

一句话：**开源自托管、面向企业内网的 Coding Agent Harness 平台** —— 沙箱执行 + git 凭证代理 + 项目知识 MCP + 会话/Run/事件 API + 多租户模板/审计一体化。

- 对比 **E2B / Daytona / OpenSandbox**：我们多出 harness 会话/Run 管理、项目知识（聊天/文档/文件/图片）、git 代理与推送策略、模板/审计/业务 App 适配。
- 对比 **AgentCore / Vertex Agent Runtime / LangGraph Platform**：我们自托管/私有化、代码仓库原生（git 代理/分支策略）、对象存储文档知识，不绑公有云，也不限定 LLM Agent 图模型。
- 对比 **Devin / Cursor Background Agents**：开源可私有化、可接任意 harness/模型/知识源，业务编排（群聊/项目/派活）留在 App 层。
- 对比 **OpenHands**：不绑定自家 Agent，提供通用 harness 运行时 + 平台能力层，适合作为公司内部多个业务 App 的共用底座。

### 2.5.3 明确不做 / 不重造

- 不自研沙箱隔离与调度（容器/microVM/快照）：交给 E2B / OpenSandbox / agent-sandbox / gVisor / Kata。
- 不自研 MCP 协议实现：迁移官方 Go MCP SDK；MCP Gateway 参考 Docker MCP Gateway / ToolHive 的鉴权、审计、配额模型。
- 不做通用工作流/图编排引擎：App 侧可用 LangGraph/Temporal 等自行编排，平台只提供 Session/Run/Event 原语。
- 不做模型训练/推理平台：LLM 接入走可选 LLM Gateway（统一配额/审计/成本），不绑定模型厂商。

## 3. 目标能力（产品清单）

1. **会话与 Run 模型（对标 Devin / LangGraph）**：Session 按 `session_key` 幂等复用；每次用户输入/任务创建一个 Run（`queued / running / waiting_input / completed / failed / cancelled`），支持取消、重试、幂等键。
2. **流式事件与 Webhook（对标 LangGraph streaming）**：SSE/WebSocket 订阅（`run.started`、`message.delta`、`tool.called`、`artifact.created`、`run.completed`、`session.idle`、`session.stopped`、`session.failed`），支持 `Last-Event-ID` 续传与签名 Webhook。
3. **模板与 Playbook（对标 Devin playbooks / LangGraph assistants）**：模板 = harness 镜像 + 插件包 + 预设（agent preset、sandbox mode）+ 资源规格 + 可复用任务指令/知识挂载；版本化、灰度与回滚。
4. **沙箱生命周期（对标 AgentCore Runtime / E2B）**：每会话隔离沙箱；生命周期钩子（预热 / 加载状态 / 回收前 flush）；可选快照与恢复；空闲回收与预热池。
5. **知识源与 MCP 网关（对标 AgentCore Gateway）**：
   - Git 仓库（HTTPS Token / SSH Key，平台托管凭据，沙箱经 Git 代理访问，支持受保护分支/禁删/审计）；
   - 对象存储文档（OSS / MinIO / S3，按 scope 的 MCP 查询 + 按需下载到沙箱）；
   - 通用 MCP 工具网关（平台内置 + 租户自定义 MCP Server，统一鉴权/审计/配额）。
6. **身份与凭据（对标 AgentCore Identity）**：租户密钥加密存储（AES-256-GCM / KMS / OpenBao），沙箱只拿短期 scoped token；可选会话级记忆（Memory）持久化。
7. **隔离与策略**：每会话沙箱隔离（容器 / gVisor / microVM 可选）、出站白名单、资源配额、TTL 与空闲回收、并发限制。
8. **可观测与审计（对标 AgentCore Observability）**：会话/沙箱生命周期日志、Git 代理审计、工具调用审计、用量（沙箱时长/资源/模型 token）。
9. **管理台**：租户/App/API Key、模板/Playbook 管理、会话查询、审计查询、用量统计。
10. **开发者体验**：OpenAPI + Go/TypeScript/Python SDK + CLI（`harnessctl`）+ 示例。

## 4. 多租户与权限模型

```
Tenant（部门/公司）
  └─ App（一个业务集成，如 good-review、客服助手）
       ├─ API Key / OAuth Client（scopes: sessions:write, sessions:read, templates:read, usage:read ...）
       ├─ Templates（可用镜像/插件/规格白名单）
       ├─ Knowledge Sources（git 仓库 / 对象存储 / MCP 服务 / 模型供应商）
       ├─ Sessions（session_key 幂等键，如 group:123 / task:456）
       │    └─ Sandbox Instance（计算面资源，可销毁重建）
       └─ Usage / Audit / Quotas
```

- **隔离**：数据库按 `tenant_id` 行级隔离（或独立 schema）；对象存储按前缀/桶隔离；镜像与模板白名单；网络策略按租户/App 配置；审计按租户查询。
- **鉴权**：
  - 调用方 → 平台：API Key / OAuth2 client credentials → 短期 JWT（含 tenant_id/app_id/scopes）。
  - 沙箱 → 平台（`/internal/*`、`/gitproxy/*`）：控制面签发**绑定 tenant + app + session + exp** 的短期令牌，替代全局 `harness_token`。
  - 管理台：SSO + RBAC（平台管理员 / 租户管理员 / 只读）。
- **配额**：租户/App 级并发沙箱数、CPU/内存/磁盘、单会话 TTL、对象存储容量、工具调用/模型 token 速率；超限排队或拒绝（429/排队事件）。

## 5. API 设计（v1 草案）

Base：`/v1`，统一响应信封与错误码。资源模型对齐 **Devin API + LangGraph Platform**：Session ≈ thread，Run ≈ run，Template/Playbook ≈ assistant/playbook。

| 方法 | 路径 | 说明 |
|---|---|---|
| `POST` | `/v1/sessions` | 创建/按 `session_key` 幂等获取会话（template、knowledge sources、ttl、metadata） |
| `GET` | `/v1/sessions/{id}` | 会话状态、沙箱状态、当前分支/commit、最近 run、用量摘要 |
| `DELETE` | `/v1/sessions/{id}` | 停止并回收沙箱（保留审计与产物索引） |
| `POST` | `/v1/sessions/{id}/runs` | 发送消息/任务，创建一次 Run（异步返回 `run_id`；`wait=true` 可同步等待完成） |
| `GET` | `/v1/runs/{id}` | Run 状态、结果、错误、用量 |
| `POST` | `/v1/runs/{id}/cancel` | 取消进行中的 Run |
| `GET` | `/v1/sessions/{id}/events` | SSE 事件流（`Last-Event-ID` 断点续传；可按 `run_id` 过滤） |
| `POST` | `/v1/sessions/{id}/files` | 上传文件到沙箱工作区（multipart/预签名） |
| `GET` | `/v1/sessions/{id}/artifacts` | 列出/下载产物（对象存储预签名） |
| `POST` | `/v1/sessions/{id}/snapshots` | 可选：创建/恢复会话快照（依赖 Provider 能力） |
| `GET` | `/v1/templates` / `GET /v1/templates/{id}` | 可用模板/Playbook 与版本 |
| `POST` | `/v1/webhooks` | 注册事件回调（签名校验、重试策略） |
| `GET` | `/v1/usage` | 按 tenant/app/session 聚合用量 |
| `GET` | `/v1/audit` | 审计查询（git 代理、工具调用、沙箱生命周期） |

**约定（借鉴 LangGraph / Devin API）**：
- `Idempotency-Key` 防止重复创建 Run；cursor 分页；`X-RateLimit-*` 限流头；统一错误信封（`code / type / message / request_id`）。
- Webhook 用 HMAC 签名 + 指数退避重试，事件带 `event_id` 与 `occurred_at`。
- API Key 按 scope 授权：`sessions:read/write`、`runs:write`、`templates:read`、`files:write`、`usage:read`、`audit:read` 等。
- `/v1` 版本化，破坏性变更走 `/v2`；OpenAPI 作为唯一契约，SDK 由它生成。

**事件示例**：`session.started`、`sandbox.ready`、`run.started`、`message.delta`、`tool.called`、`artifact.created`、`run.completed`、`run.failed`、`sandbox.idle`、`session.stopped`、`session.failed`。

**SDK/CLI**：由 OpenAPI 生成 Go / TypeScript / Python SDK；CLI 支持 `session create / run / events / stop / logs`，方便其他团队本地调试。

## 6. 运行时与调度（SandboxProvider 抽象）

### 6.1 接口设计（Go 侧）

平台只依赖 `SandboxProvider` 接口，本地进程 / Docker / OpenSandbox / agent-sandbox / E2B 都是实现，避免绑定单一后端。

```go
// SandboxSpec 描述一次 harness 沙箱启动所需的最小信息。
type SandboxSpec struct {
    SessionKey   string            // 会话唯一键：tenant/app/session_key
    Image        string            // harness 镜像（含 DSH + superagent 插件）
    WorkspaceDir string            // 沙箱内会话 cwd（沿用 projects/<ws>/<proj>/<group_ref> 规范）
    Env          map[string]string // GOOD_REVIEW_URL / 短期会话令牌 / GOOD_REVIEW_SESSION_CWD 等
    Resources    SandboxResources  // CPU/内存/磁盘上限
    Network      SandboxNetwork    // 出站白名单（控制面 + 代理）、是否需要公网
    TTL          time.Duration     // 空闲/最长存活时间
}

type SandboxHandle struct {
    ID        string
    Endpoint  string // 如需直连（Exec/Files API）
    StartedAt time.Time
}

type SandboxProvider interface {
    Name() string
    Start(ctx context.Context, spec SandboxSpec) (*SandboxHandle, error)
    Stop(ctx context.Context, id string) error
    Status(ctx context.Context, id string) (SandboxStatus, error)
    // 可选能力：Exec / Logs / CopyOut（按 provider 能力探测，控制面不强依赖）
    Exec(ctx context.Context, id string, cmd []string) (ExecResult, error)
    Logs(ctx context.Context, id string, tail int) (string, error)
    CopyOut(ctx context.Context, id, srcPath, dstPath string) error
}
```

**实现顺序**：
1. `LocalProcessProvider`：包装现有 `harness/` 进程管理（安装插件、启动/停止/状态/日志），行为与现在完全一致，配置 `harness.runtime: local`（默认）| `sandbox`。
2. `DockerProvider`（可选，PoC 最快）：本地 Docker API 起容器。
3. `OpenSandboxProvider` / `AgentSandboxProvider`（K8s CRD）/ `E2BProvider`：远程实现。

### 6.2 开源沙箱后端选型

| 组件 | 形态 / 许可 | 优势 | 注意 | 适配场景 |
|---|---|---|---|---|
| **kubernetes-sigs/agent-sandbox** | K8s SIG Apps 项目，CRD `Sandbox` + 控制器，Apache-2.0 | K8s 原生标准、社区长期演进；Go client/controller-runtime 生态顺；隔离、有状态、单实例负载 | 需要已有/新建 K8s 集群；镜像与网络需按 K8s 方式治理 | 已在 K8s 或计划标准化上 K8s |
| **alibaba/OpenSandbox** | 阿里开源 AI Agent 沙箱平台，Apache-2.0；**有 Go SDK**（`github.com/alibaba/OpenSandbox/sdks/sandbox/go`）、CLI、MCP；支持 **Docker 单机 runtime（无需 K8s）** 与 K8s runtime；许可证以仓库 LICENSE 为准 | 开箱即用、国内生态友好、Go 直接接 SDK；命令流/文件 API 完整；Docker 模式可快速落地，后续切 K8s 不改上层代码 | 关注版本演进与社区活跃度；Docker 单机模式不适合生产大规模/高可用 | 想快速接远程沙箱、Go 团队省事；P4 先用 Docker runtime 验证，规模化再切 K8s runtime |
| **e2b-dev/infra** | E2B Cloud 同款运行时（Firecracker microVM），Apache-2.0，可自托管 | 强隔离（microVM）、业界验证（E2B Cloud 同源）、SDK/API 生态成熟 | 自托管需 KVM/裸金属、网络/存储运维；Go 走 REST | 面向不可信多租户、强隔离要求 |
| **TencentCloud/CubeSandbox** | 腾讯云开源 Agent 沙箱，兼容 E2B 接口，K8s 部署；许可证以仓库 LICENSE 为准 | 可作 E2B 兼容备选/迁移目标 | 社区相对新 | E2B 接口兼容的备选 |
| Daytona | 开源沙箱/开发环境平台 | 生态较活跃 | 选型前确认许可证与自托管形态 | 备选 |

**推荐**：先做 Provider 抽象；**首选 `alibaba/OpenSandbox`（Go SDK 省集成）或 `kubernetes-sigs/agent-sandbox`（已在 K8s 时）**；强隔离/多租户再评估 `e2b-dev/infra`（Firecracker）；`CubeSandbox` 作为 E2B 兼容备选。不推荐用 OpenHands / Coder 当纯 harness 启动层（过重、耦合完整 Agent 平台或 IDE 环境）。

### 6.3 协议 SDK 替换与保留自研

| 当前 | 替换为 | 收益 | 迁移方式 |
|---|---|---|---|
| `mcpserver/` 自研 MCP 协议 | **`modelcontextprotocol/go-sdk`**（官方，与 Google 合作维护）；备选 `mark3labs/mcp-go` | 跟进 MCP 新能力（Streamable HTTP、鉴权、工具注解等），减少协议维护 | 保留现有工具 handler 与 `scope` 语义，仅换传输/注册层；新旧端点可短暂并存 |
| `objectstore/` 手写 SigV4 客户端 | **`minio-go/v7`** 或 `aws-sdk-go-v2` | 重试、分片、STS、校验和、新 S3 特性随上游更新 | 保留 `objectstore.Client` 接口（`ListObjects`/`GetObject`），内部换实现，测试用现有 fake S3 回归 |

**保留自研（不替换）**：
- **`knowledge/gitproxy.go`**：git smart HTTP 凭证代理 + 协议层推送策略（仅分支、禁删分支、受保护分支）+ 审计。垂直能力强、无成熟开源替代；需要网关能力时在前面加 **Envoy / OpenResty**（ext_authz / ext_proc、限流、mTLS），不替换自身。
- **`state` + Postgres**：业务数据模型；规模扩大后再评估 Temporal（工作流）/ NATS（消息）。
- **`secretbox` + 配置密钥**：AES-GCM 足够；多租户密钥轮换需求再引入 **OpenBao**（Vault 开源分支）。
- **`projectworkspace` 群文件/图片投影**：本地 harness 继续用；远程模式由沙箱文件 API/对象存储承接，逐步收敛。

### 6.4 调度、生命周期与工作区

- **Template → SandboxSpec**：平台把 Template + Session 配置翻译为 `SandboxSpec`（镜像、插件、工作目录、环境变量、短期令牌、资源、网络、TTL）。
- **调度器**：按租户配额、模板规格、节点资源选择计算面；支持预热池（降低冷启动）、按 `session_key` 复用、空闲回收、失败重建、控制面重启后孤儿沙箱回收。
- **生命周期钩子（借鉴 AgentCore Runtime hooks）**：沙箱预热（warmup，预拉镜像/加载依赖）、启动后加载会话状态（Memory/工作区索引）、回收前 flush 产物与审计；钩子失败可观测并按策略重试。
- **快照与恢复（借鉴 E2B / Daytona）**：按 Provider 能力提供会话快照（工作区 + 关键状态），用于长任务恢复、模板预热与排障复现。
- **会话状态机**：`creating → ready → running → idle → stopping → stopped / failed`；状态与事件持久化到 Postgres，事件流可重放。
- **工作区策略**：默认临时（代码经 Git 代理 clone、文档按需下载、产物上传对象存储）；可选持久卷（按租户/模板开关）。任务产物 `output/` 在沙箱回收前由控制面 `CopyOut` 到对象存储（复用现有发布链路）。
- **鉴权与回调**：控制面签发绑定 `tenant + app + session + sandbox_id + exp` 的短期令牌，替代全局 `harness_token`；`/internal/*` 中间件兼容全局 token（本地 harness）与短期 token（远程）两种。沙箱只访问控制面入口（`GOOD_REVIEW_URL`，HTTPS），无需访问内网 git 或 MinIO；无法入站时可选反向隧道（Phase 4）。
- **兼容与回滚**：配置开关 `harness.runtime`（`local` 默认 / `sandbox`）可按环境灰度；DB 只新增 `sandbox_instances` 等表；回滚只需关闭开关并统一 `Stop` 已创建沙箱。

## 7. 平台能力层（从当前代码沉淀）

按 AgentCore 的分层组织：**Runtime / Gateway / Identity / Knowledge & Memory / Observability**，对应落地如下：

| 平台能力 | 现有实现 | 产品化改造 |
|---|---|---|
| 模板 / Playbook | 无（当前模板仅配置项） | 平台模板 = 镜像 + 插件 + 预设 + 任务指令/知识挂载，版本化；Playbook 可复用任务模板（对标 Devin Playbook / LangGraph Assistant） |
| 会话记忆（Memory，可选） | 现有 messages/tasks 由 App 存 | 平台可选保存会话级摘要/长期记忆（按 App 开关），供跨 Run 上下文复用；不替代 App 的聊天历史库 |
| Git 凭证代理 | `knowledge/gitproxy.go`（smart HTTP、推送策略、审计） | 从 `scope` 升级为 `tenant/app/session` 令牌；仓库凭据归平台托管；保留分支保护/禁删/审计；按租户限流 |
| 云文档知识 | `knowledge/docs.go` + 内嵌 MCP 工具 | 作为平台内置 MCP 工具集；知识源按 App 配置；返回 `path` 仍相对文档根 |
| MCP 网关 | `mcpserver/`（自研协议） | 迁移官方 Go MCP SDK；支持平台内置工具 + 租户自定义 MCP Server（stdio/HTTP），统一鉴权/审计/配额 |
| 凭据托管 | `state` 加密字段 + `secretbox` | 抽 Secret Broker：租户级密钥、KMS/OpenBao 可选、短期 STS/token 签发与轮换 |
| 会话/任务状态 | `state` 的 tasks/session 映射 | 平台 `sessions` / `runs` / `events` 模型；业务 `external_ref` 关联 |
| 审计 | gitproxy 内存环形 + logutil | 独立审计表（按租户/会话查询、保留策略）；平台级事件审计 |
| LLM 接入（新增） | 当前由 harness 直连模型 | 可选 LLM Gateway：平台统一模型接入、按租户配额/成本统计，沙箱不持长期模型 key |

## 8. 部署形态

```
接入层：Ingress / Envoy（TLS、mTLS、限流、鉴权前置、SSE/WS 透传）
控制面（无状态 Go 服务，多副本）：
  - Session API / Scheduler / Template Service / Secret Broker / MCP Gateway / Git Proxy / Admin API
  - Postgres（会话、租户、模板、审计、用量） + Redis/NATS（事件流、队列、缓存）
  - 对象存储（产物、文档、快照） + KMS/OpenBao（可选）
计算面：
  - K8s + agent-sandbox / OpenSandbox（容器 / gVisor / Kata）或 E2B/Firecracker 池
  - 节点池隔离（普通 / 敏感租户 / 强隔离租户）
  - 镜像仓库（平台基础镜像 + 租户白名单模板）
可观测：OpenTelemetry → Prometheus / Loki / Tempo；审计日志独立留存
```

- 起步阶段控制面可与 good-review 同进程/同库（多一个 `/v1` 入口与租户字段），但包边界按平台拆（`platform/` 或独立 Go module），后续可直接拆成独立服务。
- 计算面优先复用 K8s 集群；无 K8s 时先用 Docker / 托管沙箱（OpenSandbox / E2B）。

## 9. 安全与治理

- **默认零凭据沙箱**：git/对象存储/模型密钥只在平台侧使用；沙箱拿短期 token；出站白名单默认只允许平台入口与必要代理。
- **强隔离分级**：普通租户容器隔离；外部/敏感租户提供 gVisor / Kata / microVM（E2B/Firecracker）选项；镜像扫描与签名。
- **数据边界**：租户数据隔离（DB/对象存储前缀/日志）；产物与审计保留策略；支持私有化部署（公司内网/专有云）。
- **审计**：谁（tenant/app/user）在何时对哪个会话/仓库做了什么；Git 代理审计保留现有字段并补 tenant/app。
- **合规**：密钥托管与轮换、访问审批（可选）、日志脱敏（token/私钥不出现在日志与错误信息）。

## 10. 运营与计量

- 用量：沙箱时长、CPU/内存规格、存储、模型 token（若走 LLM Gateway）、工具调用次数；按 tenant/app 聚合，供成本分摊。
- 配额与限流：并发会话数、单会话最长时长、空闲回收、API QPS、webhook 重试上限。
- 模板版本：模板 = 镜像 tag + 插件版本 + 预设；支持灰度发布、固定版本回滚；会话记录所用模板版本。
- SLA 指标：会话启动延迟（P50/P95）、沙箱可用率、事件投递延迟、Git 代理成功率。

## 11. 分阶段演进（从当前项目到平台）

### Stage 1：模块化与租户字段（当前仓库内完成）

- 抽 `platform/`（或 `sandbox/` + `platform/`）包边界：`sandbox`（Provider/Manager）、`session`（会话状态机/事件）、`template`、`knowledge`、`gitproxy`、`mcpauth`。
- DB 增加 `tenant_id` / `app_id`（默认 `default`），现有 good-review 数据自动归入默认租户；业务表（projects/groups）留在 app 层。
- 对外暴露 `/v1` 会话 API 雏形（复用现有 scope 解析内部实现），`good-review` 逐步改为调用同一套服务层。
- 验收：现有功能与测试全部通过；`/v1/sessions` 能创建一个本地 harness 会话并收发消息。

### Stage 2：API/SDK 化与事件流

- 完成 `/v1` OpenAPI、API Key/JWT 鉴权、**Sessions/Runs/Events/Webhooks/Templates/Playbooks** 资源模型、SSE 流式 + 断点续传、Run 取消/幂等、cursor 分页；生成 Go/TS/Python SDK 与 CLI。
- 模板管理（镜像/插件/预设/规格）；管理台新增「租户/App/API Key/模板/会话」页面。
- 验收：第二个内部团队用 SDK 创建会话、发任务、收事件、拉产物，全程不接触 good-review 代码。

### Stage 3：远程沙箱与调度

- 落地 `SandboxProvider` 远程实现（OpenSandbox / agent-sandbox / Docker），会话默认跑沙箱；模板预热池、配额调度、空闲回收、重启恢复；生命周期钩子（预热/状态加载/回收 flush）、可选快照恢复。
- 沙箱短期令牌、出站策略、租户级审计与用量统计上线。
- 验收：并发多租户会话隔离；控制面重启无泄漏沙箱；用量报表可用。

### Stage 4：多集群 / 强隔离 / 商业化选项

- 多计算面（多 K8s 集群/地域）与租户绑定；强隔离租户（E2B/Firecracker/gVisor）；可选 LLM Gateway 与成本计费；Secret Broker 轮换、自定义 MCP Gateway 与身份/权限细化（对标 AgentCore Identity/Gateway）。
- 反向隧道（无入站场景）、私有化部署包、SLA 与告警体系。
- 验收：跨集群调度与故障切换演练通过；安全评审通过。

## 12. 数据模型草案（平台侧）

```
tenants(id, name, status, created_at)
apps(id, tenant_id, name, description, status)
api_keys(id, tenant_id, app_id, name, key_hash, scopes, expires_at, last_used_at)
templates(id, tenant_id nullable, name, image, plugins_json, presets_json, resources_json, playbook_json, version, status)
knowledge_sources(id, tenant_id, app_id, type, config_encrypted, status)
sessions(id, tenant_id, app_id, session_key, template_id, status, sandbox_id, workspace_policy_json, metadata_json, created_at, updated_at)  -- 落地表名 platform_sessions
sandbox_instances(id, session_id, provider, provider_ref, status, node, started_at, stopped_at, reason)
snapshots(id, session_id, provider, provider_ref, size_bytes, expires_at, created_at)
runs(id, session_id, input_json, status, result_json, started_at, finished_at)                     -- 落地表名 platform_runs
session_events(id, session_id, seq, type, payload_json, created_at)                                 -- 落地表名 platform_session_events
usage_records(id, tenant_id, app_id, session_id, metric, value, unit, recorded_at)
audit_logs(id, tenant_id, app_id, session_id, actor, action, target, status, detail_json, created_at)
webhooks(id, tenant_id, app_id, url, secret_encrypted, events_json, status)
```

> 现有 `projects` / `project_groups` / `messages` / `tasks` 留在 good-review App 层；通过 `external_ref`（如 `group:<workspace>:<group>`）映射到平台 `sessions.session_key`。

## 13. 与现有代码的映射

| 现有包/能力 | 去向 |
|---|---|
| `harness/` | 保留为 `LocalProcessProvider` 实现；长期作为开发/离线模式 |
| `sandbox/`（新增） | 平台计算面抽象：Provider 接口、Scheduler、模板渲染 |
| `knowledge/gitproxy.go` + `repo_branches.go` | 平台 Git Proxy 能力（令牌从 scope 扩展为 tenant/app/session） |
| `knowledge/docs.go` / `pull.go` | 平台内置知识 MCP 工具（按 App 知识源） |
| `mcpserver/` | 迁移官方 Go MCP SDK，升级为平台 MCP Gateway |
| `objectstore/` | 换 `minio-go/v7`，归入平台对象存储适配 |
| `projectworkspace/` | good-review 本地模式保留；远程模式由沙箱文件 API/对象存储承接 |
| `web/server` 管理端 | 拆出平台管理台（租户/模板/会话/审计）与 good-review 业务页 |
| `plugins/superagent` | 保持 App 插件；平台提供通用插件 SDK/基础插件 |

## 14. 风险与待决策

| 风险 | 缓解 |
|---|---|
| 平台与业务过早拆分导致复杂度上升 | 先模块化 + `/v1` API，同进程同库起步；等第二个 App 验证后再独立部署 |
| 多租户隔离/合规要求不明确 | 先定义租户隔离等级（共享集群 + 命名空间 / 独立节点池 / 强隔离），按租户配置 |
| 沙箱冷启动与资源成本 | 模板预热池、按会话复用、空闲回收、用量计量 |
| 模板/镜像版本漂移 | 模板版本化 + 会话记录版本 + 灰度/回滚 |
| 开源沙箱组件演进与许可 | Provider 抽象隔离；优先 K8s SIG/大厂维护项目；确认 LICENSE |
| API 设计过早固化 | 先用 1-2 个内部 App 灰度验证，再冻结 v1 与生成 SDK |

**待决策**：
1. 平台是「同仓库多包 + 独立二进制」还是直接独立仓库/模块？
2. 租户隔离基线：共享 K8s 集群 + 命名空间，还是一开始就按租户独立节点池？
3. 是否本期就做 LLM Gateway（还是先由沙箱直连模型、平台只做配额统计）？
4. 自定义 MCP Server 是否作为 v1 能力（租户挂载自己的 MCP）？
5. 会话输入模型：只支持「发消息/任务」还是同时暴露底层「执行命令/文件 API」给高级调用方？
6. 计费/成本归集粒度（租户/App/会话）与是否需要内部账单。
7. 是否把 Playbook（可复用任务指令/模板）与会话 Memory 作为 v1 能力，还是先留给 App 层？
8. 事件流协议：SSE 优先，是否需要 WebSocket/双向流（如交互式中断/审批）？

## 15. 验收标准（产品化 v1）

- 外部团队仅凭 API Key + SDK 就能：创建会话、发任务、流式收事件、拿到产物、停止会话；无需了解 good-review 的群/项目模型。
- 现有 good-review 全部功能回归通过（本地 harness 模式保留）。
- 平台侧可按 tenant/app 查询会话、审计、用量；沙箱内无任何真实长期凭据。
- 一个远程沙箱后端（OpenSandbox 或 agent-sandbox）可稳定创建/回收会话，控制面重启无孤儿沙箱。
- API 资源语义与 Devin API / LangGraph Platform 的 sessions/runs/events 对齐，并提供一页对照说明（我们的差异：自托管、沙箱、git 代理、知识源）。

## 16. 仓库拆分策略（何时新开仓库）

**结论**：可以新开仓库，但不建议现在把现有代码搬空重写；推荐「**同仓建平台模块 → 契约稳定 → 拆仓**」，或「**新仓只放平台、旧仓只留 App，用 HTTP/SDK 解耦**」两条路径二选一，避免双仓同时维护同一批核心包。

### 16.1 建议时机（满足 ≥2 条再拆仓）

1. `/v1` API 与 OpenAPI 契约稳定，已有第二个内部 App 接入验证；
2. 平台与 good-review 需要独立的发布节奏/版本 tag/镜像/部署流水线；
3. 平台有独立负责人或团队，且 good-review 不再直接 import 平台内部包（只走 API/SDK）；
4. 公司内部分发/开源/合规要求物理隔离仓库。

### 16.2 推荐路径：先同仓 `platform/`，后拆仓

- **现在（Stage 1-2）**：在当前仓库新增 `platform/`（可带独立 `go.mod`，用 `go.work` 本地联调），放 `sandbox`、`session`、`template`、`gitproxy`、`secretbroker`、`mcpgateway`、`api/openapi.yaml`、`deploy/`。good-review 作为第一个调用方，通过同一套服务层/`/v1` API 调用。
- **拆仓时（Stage 2 末）**：用 `git subtree split --prefix=platform`（或 `git filter-repo`）把 `platform/` 连同历史拆到新仓库 `cloud-harness`；旧仓库保留 App 代码并改用平台 SDK/HTTP API。
- 好处：单一 CI、一次提交同时改协议与调用方、避免早期 Go module 版本/依赖地狱。

### 16.3 如果现在就要新开仓库：边界清单

**新仓（`cloud-harness`）放：**
- 控制面：`cmd/controlplane`、`internal/{session,sandbox,template,tenant,auth,quota,audit,secret,gitproxy,mcpgateway,objectstore}`
- 接口与 SDK：`api/openapi.yaml`、`sdks/go`、`sdks/ts`、`sdks/python`、`cmd/harnessctl`
- 部署与运维：`deploy/helm`、`deploy/docker-compose`、`Dockerfile`、镜像构建脚本
- 文档与示例：`docs/`、`examples/`、平台管理台前端

**旧仓（`good-review`）保留：**
- QQ/onebot 接入、群设置、项目与群映射、任务/审批/发布、`plugins/superagent` 提示词与业务工具、good-review 管理页
- 只通过平台 `/v1` API + SDK 创建/使用会话；本地 harness 模式可继续保留为开发/离线模式

**解耦要求：**
- 两仓之间只走 HTTP/OpenAPI + 版本化 SDK，不互相 `replace` 内部包；
- 小工具（`secretbox`、`logutil`、`state` 连接封装）复制或抽成独立小模块，不把整个旧仓当依赖；
- 插件协议（env、内部回调接口）作为契约文档化并做兼容测试；模板/镜像版本固定；
- 联调用 `docker compose` 起平台控制面 + 旧仓 App，或 `go.work` 双仓本地开发。

### 16.4 不建议的做法

- 现在就把 `knowledge/`、`mcpserver/`、`objectstore/`、`gitproxy/` 复制到新仓再各自演进（必然分叉）；
- 两个仓库同时改同一套核心包、靠人工同步；
- 新仓一开始就上微服务多进程（控制面先单体 + 清晰包边界即可）。
