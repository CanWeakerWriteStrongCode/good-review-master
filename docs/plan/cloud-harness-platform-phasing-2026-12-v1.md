# 云 Harness 平台实施分期规划 v1

> 状态：Draft
> 日期：2026-12-25
> 关联：[cloud-harness-platform-productization-2026-12-v1](cloud-harness-platform-productization-2026-12-v1.md)、[deployment](../architecture/deployment.md)
> 说明：本文是产品化方案的落地拆解，按「可独立合并、可回滚、每期有验收」的原则把 Stage 1-4 细化为 P0-P5 六期。

## 当前前置验证进展（2026-12-25）

- 已在 WSL2（Ubuntu-26.04，Docker Engine 29.1.3，**无需 Docker Desktop / K8s**）部署 OpenSandbox server 1.3.1（systemd 服务 `opensandbox-server.service`，Docker runtime，`localhost:8080`），Windows 侧可直连。
- 已提前落地 `platform/sandbox/`：`SandboxProvider` 接口（`provider.go`）与 `OpenSandboxProvider`（`opensandbox.go`，基于官方 Go SDK v1.3.1，支持 `Start/Stop/Status/Exec/CopyIn/CopyOut`）。
- 真实冒烟测试（`OPENSANDBOX_E2E=1 go test ./platform/sandbox -run TestOpenSandboxSmoke -v -count=1`）已通过：创建 → 状态 → 命令执行/非零退出码 → 多级目录上传 → 产物下载 → 停止回收，耗时约 3.2s，无残留容器。

## 1. 规划原则与前提假设

1. **同仓起步，先不拆仓**：在现有仓库新增 `platform/` 子包（先与主程序同一 `go.mod`，避免早期 module 依赖地狱）；P3 末按产品化方案 §16.1 的条件评估是否独立 `go.mod` / 拆仓（`git subtree split --prefix=platform`）。
2. **复用现有基础设施**：Postgres + `state` 的手动 DDL 迁移（当前 `schemaVersion=23`，平台表从 v24 起只做加法）；`web/server`（gin）同时挂 `/api`（管理端 JWT）与新增 `/v1`（平台 API Key/JWT）；现有 `knowledge`、`gitproxy`、`mcpserver`、`objectstore`、`harness` 逐步沉淀为平台能力，不推倒重写。
3. **good-review 零回归**：现有 QQ 群机器人、项目管理、群窗口、插件工具、`/internal/*`、`/gitproxy/*` 行为不变；平台能力由配置开关 `platform.enabled`（默认关闭）控制，关闭时路由不注册、不建平台表。
4. **契约先行**：`platform/api/openapi.yaml` 是唯一契约；接口先定义再实现，Go/TS/Python SDK 与 CLI 由 OpenAPI 生成。
5. **先本地 harness 打通，再接远程沙箱**：P1-P3 用现有 `harness.Manager` 包装成 `LocalProcessProvider` 验证 Session/Run/Event 模型；P4 再落远程沙箱与调度。
6. **已完成的迁移项**：`mcpserver/` 已改用官方 `github.com/modelcontextprotocol/go-sdk`（v1.7.0，见 `go.mod`），原迁移计划中该项无需再做；仅 `objectstore/` 仍需评估替换 `minio-go/v7`。

### 1.1 平台内核与外接租户插件职责边界（2026-12-26 架构决策）

> 核心结论：**平台本身不做多租户业务体系**（租户、组织、成员、角色权限、套餐计费、账单结算均不在平台内建）。平台只提供「沙箱/会话/Run/事件/Shell 原语 + 标准化开放接口」。租户体系作为**外接式插件由使用方自行实现**；本项目中如果以后需要租户能力，由 **good-review 业务体系作为外接的租户插件**来实现（good-review 已有项目、群/工作区、成员权限、审批与 `pst_` 群级 scope 体系）。

**职责对照**

| 维度 | 平台侧（本仓库 `platform/` + `/v1` + `/harness-ui/`） | 使用方 / 租户插件（如未来的 good-review 多租户模块） |
|---|---|---|
| 核心职责 | 沙箱生命周期、Session/Run 队列、事件流（SSE）、模板、工作区、内嵌 DSH 聊天反代与 Shell、QPS/并发机械配额原语 | 用户/组织/角色模型、登录鉴权、成员与项目/群的归属关系、谁能看/操作哪个 Harness、计费与商业封禁 |
| 隔离语义 | 提供**不透明隔离标签**（对外 JSON/DB 字段名沿用 `tenant_id`，语义等价于 `namespace`/`label`）。平台**不解释标签含义、不要求标签预先在 `tenants` 表注册** | 把自有业务键映射为标签（例如 `tenant_id = "gr:<project_id>"` 或 `"gr:team:<team_id>"`），负责维护标签与用户的授权关系 |
| 凭据发放 | 提供管理员 JWT、普通标签受限 API Key（锁定单一标签）、网关级 API Key（`tenant_id="*"`，跨标签） | 持有平台凭据的后端网关，向自己的终端用户签发**业务侧会话/令牌**；终端用户**不持有平台密钥或管理员 JWT** |
| 事件与用量 | Webhook 推送（原样携带标签与 `metadata`）、`platform_usage_records` 用量原语、`platform_audit_logs` 技术审计 | 消费 Webhook 与用量记录，映射回自有租户/项目做账单、额度扣减与业务审计 |
| 管理台 | `/platform-console/` 是**平台运维/管理员全局视角**（看全部 Harness、全局配额与 Key 管理），不是「租户自助后台」 | 使用方如需租户自助门户，自行开发前端/后台，后端通过 `/v1` 按标签过滤查询 |

**外接契约三原语**

1. **不透明标签 `tenant_id`（label / namespace）**
   - 平台业务表（`platform_sessions`、`platform_api_keys` 等）的 `tenant_id` 列**无外键依赖** `tenants` 表，天然支持任意标签字符串（如 `gr:proj:42`）。
   - 标签值规范：非空字符串、≤128 字符、不含空白字符；`"*"` 是**保留的授权范围通配符**，**禁止作为落库标签值**（`CreateSession` 落库标签永远是具体标签，未指定时落 `default_tenant`）。
   - 请求显式指定标签的三种位置（仅对具备跨标签权限的主体生效）：Header `X-Platform-Tenant`、`?tenant_id=` 查询参数、`POST /v1/sessions` JSON 中的可选 `tenant_id` 字段。
2. **两级 API Key 鉴权（`hk_...`）+ 管理员 JWT**
   - **普通标签受限 Key**（`platform_api_keys.tenant_id = "<具体标签>"`）：平台强制将该请求锁定在此标签下。无论请求方在 query/header/body 传什么其他标签一律忽略或拒绝（创建会话传了不一致的 `tenant_id` 返回 `403`；按 ID 访问其他标签的 Session/Run 返回 `404`，不泄露资源是否存在）。
   - **网关级 Key**（`tenant_id = "*"`，建议搭配 `app_id = "*"` 与最小必要 scopes）：供使用方后端持有。可跨标签按 ID 访问 Session/Run、列表跨标签查询、指定任意标签创建会话；指定了具体标签的请求仍按该标签做 QPS/机械配额检查。
   - **JWT**：面板管理员 JWT（无 `tenant_id` claim 或 claim 为 `"*"`）具备跨标签运维能力；携带具体 `tenant_id` claim 的内部 JWT 按该标签受限（兼容 P5 内部测试令牌）。
   - `GET /v1/info` 返回 `{tenant_id, app_id, subject, cross_namespace}`，`cross_namespace=true` 表示当前凭据具备跨标签权限。
3. **原样透传与回调外吐**
   - `Session.metadata`、`Session.external_ref`（唯一外部关联键，如 `qq:<ws>:<group>` 或业务单号）原样存储与返回，使用方可免建映射表或做幂等映射。
   - `GET /v1/sessions`（新增）：支持标签过滤分页（受限 Key 只能看到自身标签；网关 Key / 管理员 JWT 默认看全部或按 `tenant_id` 过滤）。
   - `POST /v1/sessions/{id}/dsh-ticket`（新增）：使用方后端用自己持有的平台凭据为指定会话换取短期（5 分钟）一次性聊天入口 URL，且先做 `GetSession` 标签归属校验。使用方后端校验完自己用户权限后把 URL 交给前端 iframe 或直接 `302` 跳转浏览器；浏览器打开后自动换取 `Path=/harness-ui/<session_id>` 的 HttpOnly 反代 Cookie 并跳干净地址。**终端用户全程拿不到平台 API Key 和管理员 JWT。**
   - Webhook 与用量记录原样带 `tenant_id`（标签）与关联信息，业务计费/封禁全部在使用方消费端完成。

**内置简易租户台账（P5 `tenants/apps` CRUD 与停用拦截）的定位**
- `tenants/apps` 表和 `/api/platform/tenants` 只是平台附带的**简易标签登记与运维开关**，**不是核心必需依赖**：核心 `Session/Run/Key` 不校验标签是否在 `tenants` 表存在；查不到台账行时请求照常放行。
- 保留 `tenantQuotaMiddleware` 的「停用标签拒绝其请求 + 标签级 QPS」原语供不需要自建治理的小团队直接使用：受限 Key 和指定了具体标签的请求照常生效；跨标签通配（`filter="*"`）请求跳过单标签治理，避免把所有标签错误地挤进一个 `"*"` 桶。商业层面的「套餐到期/欠费封禁」由使用方在自己的网关层执行。

**good-review 以后作为外接租户插件的映射方式**
- 标签：`tenant_id = "gr:<project_id>"`（项目维度）或 `"gr:ws:<workspace_id>"`（群窗口维度）。
- `external_ref`：沿用 `"qq:<ws>:<group>"` 或业务任务 ID，与现有 `channel_task_enabled` 桥接天然衔接；`pst_` 群级 scope 已证明「业务侧绑定标签 + 最小权限工具集」可行。
- 接入链路：good-review 后端作为网关持有网关级 API Key（或使用方每个业务线发一把标签受限 Key）→ 校验本系统用户对某项目/群的权限 → 调 `/v1/sessions`、`/v1/sessions/{id}/runs`、`/v1/sessions/{id}/dsh-ticket` → 将短期聊天 URL 或 SSE 流转发给自己的终端用户。

## 2. 分期总览

| 期 | 主题 | 对应产品化 Stage | 参考工期（单人） | 核心交付 |
|---|---|---|---|---|
| **P0** | 平台基座与契约骨架（✅ 已完成） | Stage 1 | 3-5 人日 | `platform/` 包边界、`tenants/apps` 表与默认租户、`/v1` 路由与鉴权中间件、OpenAPI 骨架、开关与迁移 |
| **P1** | 会话 / Run / 事件最小闭环（本地 harness，✅ 代码与模拟插件 e2e 完成，待真实 DSH 联调） | Stage 1 | 8-10 人日 | `platform_sessions/platform_runs/platform_session_events` 表、`LocalProcessProvider`、`POST/GET/DELETE /v1/sessions`、`POST /v1/sessions/{id}/runs`、Run 取消、SSE 事件流、幂等键、插件 `/platform/inbound` 桥接 |
| **P2** | 模板、知识源与 Git 代理租户化（✅ 代码与 e2e 已完成） | Stage 2 | 8-10 人日 | `platform_templates/platform_knowledge_sources/platform_audit_logs/platform_artifacts` 表、模板 CRUD/版本/回滚、知识源按 App 配置与加密脱敏、Git 代理平台令牌（`psess~` scope 绑定 session/source）、Secret Broker 雏形、`objectstore` 换 `minio-go/v7` |
| **P3** | API 契约冻结、Webhook 与 SDK/CLI（✅ 已完成；拆仓决策：暂不拆仓，继续同仓 `platform/`） | Stage 2 | 6-8 人日 | `platform_api_keys/platform_webhooks/platform_usage_records` 表、API Key + scopes、API Key 限流、Webhook 签名重试、SSE `Last-Event-ID` 续传（P1 已落）、OpenAPI 1.0.0 定稿、Go/TS/Python SDK + `harnessctl`、cursor 分页与用量统计 |
| **P4** | 远程沙箱 Provider 与调度（🔶 核心与 Harness 沙箱镜像 + 真沙箱 LLM Run 联调已完成；预热池/K8s 多集群/完整快照 API 待后续） | Stage 3 | 12-15 人日 | `platform_sandbox_instances`/`platform_snapshots` 表、`OpenSandboxProvider` 接入 Session 生命周期、模板 → SandboxSpec、拉取式 Run 桥接（原子 claim）、沙箱短期 `pst_` 令牌、孤儿沙箱回收 |
| **P5** | 多租户治理、管理台与拆仓评估（✅ 后端治理 + 内嵌管理台已完成；可选增强项延后） | Stage 4 起步 | 8-10 人日 | 租户/App/API Key/模板/会话/审计/用量管理台页面、配额与用量报表、OTel 指标、可选强隔离/快照、拆仓决策与执行 |

**总计约 45-58 人日**（含单测与联调，不含跨团队评审等待）。2 人并行（后端 + 前端/插件）可压缩到约 7-8 周；P2 与 P3 部分工作可并行。

**依赖关系**：

```
P0 ──► P1 ──► P2 ──► P4 ──► P5
        │      │
        └──► P3 ┘（P3 依赖 P1 的会话/事件模型，与 P2 可部分并行）
```

## 3. 分期详情

### P0 平台基座与契约骨架（3-5 人日）

**目标**：把「平台」作为独立包边界立起来，`/v1` 能启动、能鉴权、能落默认租户，现有功能零变化。

**任务清单**
- 新增 `platform/` 目录与子包骨架：`platform/api`（OpenAPI 与路由）、`platform/tenant`、`platform/session`、`platform/sandbox`、`platform/audit`、`platform/store`。
- `state` 迁移 `schemaVersion` 23 → 24：新增 `tenants`、`apps`（`id/tenant_id/name/status/created_at`）；启动时 seed 默认租户 `default` 与默认 App `good-review`；现有业务表不改结构。
- 配置新增 `platform:` 段（`enabled`、`api_base_path`、`default_tenant`、`default_app`、`public_base_url`），默认 `enabled: false`。
- `web/server` 新增 `platform` 路由组：`/v1/health`、`/v1/openapi.json`（或静态 `openapi.yaml`）；平台鉴权中间件骨架（先支持内部管理 JWT / 预留 API Key 接口），与现有 `/api` JWT、`/internal` Bearer 互不干扰。
- `platform/api/openapi.yaml` v0 骨架：统一错误信封 `{code,type,message,request_id}`、分页与幂等头约定、`/v1/health`。
- 在 `docs/architecture/deployment.md` 补平台开关与新增表说明。

**交付物**：可编译的 `platform/` 包、迁移 v24、`/v1/health`、OpenAPI 骨架、配置示例更新。

**验收标准**
- `go build ./...`、`go vet ./...`、现有全量 `go test -count=1 ./...` 通过；`platform.enabled=false` 时行为与当前完全一致。
- 开启开关后自动幂等 seed 默认租户/App；`platform.enabled=false` 时不注册路由、不 seed（v24 只做加法迁移建空表，现有业务表与行为不变）。
- `curl /v1/health` 返回统一信封；未带凭证访问受保护 `/v1/*` 返回 401 统一错误码。

**不做**：不实现 Session/Run、不接 harness、不做管理台页面、不拆仓。

**回滚**：关闭 `platform.enabled` 即不注册路由；新表为加法，旧程序可忽略（注意 schemaVersion 高于旧程序会拒绝启动，回滚需同时回退程序版本或保留 v24 兼容）。

---

### P1 会话 / Run / 事件最小闭环（本地 harness，8-10 人日）

**目标**：外部调用方用 API 创建一个 Session、发一个 Run、通过 SSE 收到事件并结束，底层跑在现有本地 harness 上。

**关键设计（P1 spike 已验证可行）**
- **Run 投递通道（结论：可行，无需降级）**：DSH 插件上下文已支持 `ctx.agents.create({sessionId, meta})`、`ctx.agents.resume({resumeSessionId})`、`ctx.agents.get(id)`，向会话投递用户消息用 `agent.followup(createUserMessage({content, source:{kind:'user'}}))`（现有 `plugins/superagent` 的 `/channel/inbound` 就是这么做的，见 `index.js`）。P1 只需在插件侧增加平台 Run 桥接（插件 HTTP 入口新增 `/platform/inbound` 供控制面投递 Run，或插件轮询 `/internal/platform/runs/pending`），再监听 DSH 会话消息/轮次结束事件把 `message.delta`、`run.completed` 回传控制面 `/internal/platform/runs/{id}/events`。
- **本地模式边界**：`LocalProcessProvider` 包装现有单 DSH 进程（`harness.Manager`），Session 在平台侧有独立记录与工作目录映射，但计算资源共享；真正的每会话隔离在 P4。

**任务清单**
- 迁移 v25：`sessions`（`id, tenant_id, app_id, session_key, template_id, status, sandbox_id, workspace_policy_json, metadata_json, created_at, updated_at`，唯一约束 `(tenant_id, app_id, session_key)`）、`runs`（`id, session_id, input_json, status, result_json, error, idempotency_key, started_at, finished_at`）、`session_events`（`id, session_id, seq, type, payload_json, created_at`，唯一 `(session_id, seq)`）。
- `platform/session`：会话状态机 `creating → ready → running → idle → stopping → stopped / failed`；按 `session_key` 幂等创建；Run 状态机 `queued / running / waiting_input / completed / failed / cancelled`；单会话串行 Run 队列 + 取消。
- `platform/sandbox`：`SandboxProvider` 接口（按产品化文档 §6.1）+ `LocalProcessProvider`（包装 `harness.Manager`，映射工作目录 `projects/<ws>/<proj>/<group_ref>` 或平台默认目录）。
- `platform/api` 实现：
  - `POST /v1/sessions`（幂等：同 `session_key` 返回已有会话）
  - `GET /v1/sessions/{id}`、`DELETE /v1/sessions/{id}`
  - `POST /v1/sessions/{id}/runs`（`Idempotency-Key`，`wait=true` 可选同步）
  - `GET /v1/runs/{id}`、`POST /v1/runs/{id}/cancel`
  - `GET /v1/sessions/{id}/events`（SSE；先支持进程内订阅 + 从 `session_events` 回放，`Last-Event-ID` 最小可用）
- 事件总线：进程内 pub/sub + 落库 `session_events`（`seq` 单调递增），事件类型先支持 `session.started/stopped`、`run.started`、`message.delta`、`run.completed/failed`。
- `/internal/platform/*`：bridge 拉取待执行 Run、回传事件；鉴权沿用 `harness_token`（P4 换短期令牌）。
- 测试：`platform/session` 状态机单测、真实 Postgres 集成测试、`/v1` 路由 httptest、SSE 测试；一条 e2e：创建 Session → 发 Run → 收事件 → 完成/停止。

**交付物**：可用的 `/v1` 会话闭环、bridge 插件、迁移 v25、OpenAPI 更新、e2e 测试。

**验收标准**
- 用 `curl`/测试脚本即可创建会话、发任务、SSE 收事件、取消 Run、停止会话；同一 `Idempotency-Key` 重复提交不产生重复 Run。
- `platform.enabled=false` 时现有功能与测试全过；good-review 现有 QQ 流程回归通过。
- 控制面重启后会话/Run/事件记录可查，`running` 状态的 Run 被标记为 `failed`（本地模式不做恢复）。

**不做**：不做模板、知识源、API Key 体系、Webhook、SDK、远程沙箱。

**风险**：DSH 插件 API 驱动会话的可行性（spike 前置）；本地单 DSH 进程多 Session 并发隔离弱（在文档中明确为本地模式限制）。

---

### P2 模板、知识源与 Git 代理租户化（8-10 人日）

**目标**：平台能管理模板与知识源；Git 代理从 `scope` 升级为 `tenant/app/session` 令牌；对象存储客户端换用成熟 SDK。

**任务清单**
- 迁移 v26：`templates`（`id, tenant_id nullable, name, image, plugins_json, presets_json, resources_json, playbook_json, version, status`）、`knowledge_sources`（`id, tenant_id, app_id, type, config_encrypted, status`）、`audit_logs`（`id, tenant_id, app_id, session_id, actor, action, target, status, detail_json, created_at`）、`artifacts`（`id, session_id, name, storage_key, size_bytes, created_at`）。
- `platform/template`：模板 CRUD + 版本化（新版本不可变、可回滚）；`Template → SandboxSpec` 渲染函数。
- `platform/knowledge`：知识源 CRUD（git 仓库 / 对象存储文档 / MCP 服务），复用 `state` 的 AES-GCM 加密（`secretbox`）；平台侧按 `tenant/app` 隔离；现有 `knowledge.Service` 的 `Resolve(scope)` 增加「平台令牌解析」分支，映射到 `(tenant, app, session)` 对应知识源。
- **Git 代理令牌升级**：`knowledge/gitproxy.go` 的 `ProxyURLForScope` 增加平台令牌形态（HMAC 绑定 `tenant + app + session + project/repo + exp`）；推送策略、受保护分支、审计保持不变；`auditGitProxy` 同时写 `audit_logs` 表（保留现有内存环形与 `/api/gitproxy/audits` 兼容）。
- **Secret Broker 雏形**（`platform/secret`）：统一凭据加解密、短期令牌签发与校验（HMAC），为 P4 沙箱短期令牌做准备；不引入 KMS/OpenBao（P5 评估）。
- **对象存储替换**：`objectstore/` 内部由手写 SigV4 换为 `minio-go/v7`（保持 `objectstore.Client` 接口、错误脱敏、连接测试接口不变）；现有 `client_test.go`、`knowledge`、`web/server` 相关测试回归。
- API：`GET /v1/templates`、`GET /v1/templates/{id}`、`POST/GET/PATCH/DELETE /v1/knowledge-sources`（管理端或平台 API，按权限区分）。
- 管理端（可选最小页）：模板列表、知识源列表只读展示（完整管理台放 P5）。

**交付物**：模板/知识源 API、Git 代理平台令牌、`audit_logs` 落库、`minio-go/v7` 替换、迁移 v26。

**验收标准**
- 用平台令牌经 `/gitproxy` 拉取/推送仓库成功；跨租户/跨会话使用令牌被拒；受保护分支与审计行为与现有测试一致。
- `minio-go/v7` 替换后现有对象存储单测、连接测试、云文档 e2e 全过（本地 MinIO 验证）。
- 模板 CRUD 与版本回滚测试通过；知识源凭据密文落库、接口不回显明文。

**不做**：不做自定义 MCP Server 挂载（P5 评估）、不做 KMS/OpenBao、不做模板 UI 完整版。

---

### P3 API 契约冻结、Webhook 与 SDK/CLI（6-8 人日）

**目标**：平台 API 达到「外部团队可自助接入」水平：API Key、scopes、限流、Webhook、SSE 续传、生成 SDK 与 CLI。

**任务清单**
- 迁移 v27：`api_keys`（`id, tenant_id, app_id, name, key_hash, scopes, expires_at, last_used_at`）、`webhooks`（`id, tenant_id, app_id, url, secret_encrypted, events_json, status`）、`usage_records`（`id, tenant_id, app_id, session_id, metric, value, unit, recorded_at`）。
- 鉴权：`/v1/*` 支持 `Authorization: Bearer <api_key>`（SHA-256 哈希比对、scopes 校验、过期/吊销）；管理端 JWT 继续管 `/api/platform/*`（API Key 创建/列表/吊销）。
- API 完善：cursor 分页、`X-RateLimit-*`、`Idempotency-Key` 全链路、统一错误码表；SSE 支持 `Last-Event-ID` 断点续传与按 `run_id` 过滤。
- Webhook：事件投递（HMAC-SHA256 签名、`event_id`/`occurred_at`、指数退避重试、失败记录）；`POST/GET/DELETE /v1/webhooks`。
- 用量：`GET /v1/usage`（按 tenant/app/session 聚合沙箱时长、Run 数、工具调用数；模型 token 预留字段）；`GET /v1/audit`。
- 文件与产物：`POST /v1/sessions/{id}/files`（multipart 或预签名上传到对象存储）、`GET /v1/sessions/{id}/artifacts`（预签名下载）。
- OpenAPI v1 定稿；生成 `sdks/go`、`sdks/ts`、`sdks/python` 与 `cmd/harnessctl`（`session create/run/events/stop/logs`）；示例代码。
- 评估拆仓：若满足产品化方案 §16.1 的 ≥2 条，则执行 `platform/` 独立 `go.mod` 或 `git subtree split`；否则继续同仓。

**交付物**：API Key 体系、Webhook、SDK/CLI、OpenAPI v1、迁移 v27、拆仓决策记录。

**验收标准**
- 第二个内部调用方仅凭 API Key + SDK 完成：创建会话 → 发任务 → SSE 收事件 → 拉产物 → 停止会话，全程不接触 good-review 代码。
- Webhook 签名校验、失败重试、事件去重测试通过；API Key 越权 scope 返回 403。
- OpenAPI 校验通过，SDK 生成物可编译并有最小示例测试。

**不做**：不做计费账单、不做多副本事件总线（单实例 SSE；多副本方案 P5 评估）。

---

### P4 远程沙箱 Provider 与调度（12-15 人日）

**目标**：Session 默认跑在隔离的远程沙箱里；`SandboxProvider` 可切换后端；生命周期、调度、回收、短期令牌、审计闭环。

**前置决策**：P4 先用 **`alibaba/OpenSandbox` 的 Docker 单机 runtime** 快速落地（**不需要安装 K8s**，只需 Docker + OpenSandbox server；Go SDK 走 `github.com/alibaba/OpenSandbox/sdks/sandbox/go`）；规模化/多租户生产阶段再切其 K8s runtime 或 `kubernetes-sigs/agent-sandbox`（Provider 抽象不变）。需确认：部署机是否有 Docker（Linux 或 Docker Desktop Linux 容器）、镜像仓库、沙箱是否允许出网访问模型 API。

**任务清单**
- 迁移 v28：`sandbox_instances`（`id, session_id, provider, provider_ref, status, node, started_at, stopped_at, reason`）、`snapshots`（`id, session_id, provider, provider_ref, size_bytes, expires_at, created_at`）。
- `platform/sandbox`：`SandboxProvider` 接口补齐 `Exec/Logs/CopyOut` 能力探测；实现 `DockerProvider`（最简本地 PoC，可选）与 `OpenSandboxProvider`（先接 OpenSandbox Docker runtime，无需 K8s；后续切 K8s runtime / `agent-sandbox` 只换 Provider 实现）；`SandboxManager`（按 `session_key` 查找/创建/回收、单飞锁、孤儿回收）。
- 调度与生命周期：`Template → SandboxSpec`；按租户配额/模板规格选节点；预热池、空闲 TTL、最长存活、并发上限与排队；生命周期钩子（warmup / 加载状态 / 回收前 flush）；控制面重启后扫描孤儿沙箱并回收。
- 沙箱鉴权：控制面签发绑定 `tenant + app + session + sandbox_id + exp` 的短期令牌；`/internal/*` 与 `/gitproxy/*` 中间件同时兼容全局 `harness_token`（本地）与短期令牌（远程）；跨会话/跨项目拒绝。
- 工作区与产物：沙箱内 `code/` 经 Git 代理 clone、`knowledge/` 按需下载、`output/` 在回收前由控制面 `CopyOut` 到对象存储；桥接插件在镜像内预装。
- 镜像：构建 harness 镜像（DSH + superagent/平台 bridge 插件 + git/基础工具），固定版本；模板记录镜像 tag。
- 事件/审计：沙箱创建/回收/失败事件入 `audit_logs` 与 `session_events`；管理端可查会话沙箱状态。
- 可选：快照创建/恢复（按 Provider 能力探测，不支持则明确报错）。

**交付物**：远程沙箱 e2e、Docker/远程 Provider、调度与回收、短期令牌、镜像构建脚本与部署文档、迁移 v28。

**完成状态补充（2026-12-25 真沙箱 LLM 联调）**：
- 已新增 `deploy/opensandbox-harness/`（Dockerfile + `entrypoint.sh` + `build.sh`）与 `scripts/verify_opensandbox_harness.py`：Node 24 镜像预装 DSH、`pnpm@10` 与 `superagent` 插件（`link:/opt/superagent`），entrypoint 按模板 env 生成 LLM runtime patch 并前台常驻 DSH。
- 已在本机 WSL2 OpenSandbox 1.3.1 + 本地 llama-server（Qwen3.5-4B）上跑通**真实 LLM 远程编码 Run**：模板 → 会话（自动注入 `pst_` 令牌与拉取参数）→ 沙箱内插件轮询领取 → `bash` 工具真实写入 `/workspace/hello.txt`（10 字节精确内容校验）→ `tool.called`/`message.delta`/`run.completed` 事件流与 SSE 实时回流 → 第 2 轮经 `harness_session_id` 续聊 → `DELETE` 会话销毁容器零残留。
- 关键排障结论：① OpenSandbox 在模板 `entrypoint` 为空时用 `tail -f /dev/null` 覆盖镜像 CMD，模板必须显式写 `entrypoint: ["/usr/local/bin/harness-entrypoint.sh"]`；② DSH 插件管理器依赖 PATH 上的 `pnpm`；③ npm 11 需放行 DSH 原生包安装脚本；④ Windows 主机与 WSL2 容器网络双向默认不通，可用 SSH `-R` 反向隧道或把控制面放进 WSL 解决（详见 `docs/architecture/deployment.md`）。
- 仍未完成/待后续：模型 API Key 目前通过模板 `env` 注入沙箱（联调用本地受限 Key），后续生产化需收敛为 LLM 凭证代理或短期网关令牌；另含预热池、K8s runtime、快照 API 与 P4 验收中「经 Git 代理拉代码/推代码」的全链路串测（平台 Git 代理本身已在 P2 单独测通）。

**验收标准**
- 一条完整 e2e：远程沙箱内 bridge 拉取 Run → MCP 查云文档 → `download_project_doc` → `pull_project_code`（经 `/gitproxy`）→ 本地改代码/commit → `push_project_code` 或原生 `git push` → 产物回收，全程通过。
- 检查沙箱环境变量、`.git/config`、文件系统：无任何真实仓库/对象存储/模型长期凭据。
- 并发多会话互不串扰；杀沙箱/重启控制面后无泄漏实例；空闲超时自动回收。
- 本地 `harness.runtime=local` 模式回归全过，可随时切回。

**风险**：沙箱冷启动（预热池/镜像缓存）；控制面回调地址可达性（内网域名/反代 TLS，必要时 P5 反向隧道）；远程 Provider 社区版本/许可变化（Provider 抽象隔离）。

---

### P5 多租户治理、管理台与拆仓评估（8-10 人日）

**目标**：平台可面向公司内多个团队运营：管理台可视化、配额与用量、可观测、安全治理完善，并完成拆仓决策。

**任务清单**
- 管理台（前端 `web/frontend` 新增平台页签/独立路由）：租户/App/API Key 管理、模板/Playbook 管理、会话查询（状态/沙箱/最近 Run）、审计查询（合并 git 代理、工具调用、沙箱生命周期）、用量统计图表。
- 配额与限流：租户/App 级并发会话数、CPU/内存/磁盘规格、单会话 TTL、API QPS、Webhook 重试上限；超限 429 或排队事件。
- 可观测：OpenTelemetry 指标（会话启动延迟 P50/P95、沙箱可用率、事件投递延迟、Git 代理成功率）；Prometheus 告警规则；结构化日志补 `tenant_id/app_id/session_id`。
- 安全治理：Secret Broker 轮换（可选接 OpenBao/KMS）；镜像扫描/签名；日志脱敏检查（token/私钥不落日志）；出站白名单策略。
- 可选增强（按需）：强隔离后端（E2B/Firecracker/gVisor/Kata）作为第二 Provider；反向隧道（无入站场景）；自定义 MCP Server 挂载与 MCP Gateway 鉴权限流；LLM Gateway（统一模型接入/配额/成本）。
- 多副本事件总线评估：单实例 SSE → Redis Pub/Sub 或 Postgres `LISTEN/NOTIFY`（若需要控制面多副本）。
- 拆仓执行（若 P3 决策为拆）：`git subtree split --prefix=platform` 拆到 `cloud-harness` 仓库，旧仓改用平台 SDK/HTTP API，写双仓联调与发布文档。

**交付物**：平台管理台、配额与用量、OTel 指标与告警、治理文档、拆仓（如决定）。

**完成状态（2026-12-25，范围经确认收敛为「后端治理 + 内嵌管理台」并附 OpenSandbox 出站白名单实测）**：
- ✅ 配额与限流：v29 迁移（`platform_quotas`、`platform_webhooks.max_attempts`）、`platform/quota` 服务（租户默认 + App 非 0 覆盖、`CheckSpec`、QPS 令牌桶）、`state.CreatePlatformSessionWithinQuota`（事务 + 咨询锁 + 幂等 + 并发会话/沙箱计数 + 租户/App 状态校验）、`429 QUOTA_EXCEEDED` / `403 SCOPE_INACTIVE` 错误映射、`/v1` 租户级 QPS 中间件、Webhook `max_attempts` 截断。
- ✅ Secret Broker 多版本密钥轮换：`enc:v1:<kid>.<payload>` 密文格式 + `previous_secret_keys` + `RotateStore`（幂等、失败不泄漏密文）；日志脱敏 `ScrubProxyLogError` 接入 Git 代理审计。
- ✅ 管理端 API `/api/platform/*`：概览、租户/App、API Key、模板与回滚、Webhook、配额、会话与 Run、审计游标、用量按天、密钥状态与轮换；写操作全部落 `platform_audit_logs`。
- ✅ 内嵌管理台 `GET /platform-console/`：Go embed 单页原生 H5（不走 uni-app），9 个标签页覆盖上述管理能力。
- ✅ 可观测：7 个 `platform_*` Prometheus 指标（低基数 label 归一化）+ `deploy/prometheus-alerts.yml` 5 条告警规则 + `telemetry` 单测。
- ✅ 出站白名单：模板 `egress_allow` → `SandboxSpec.Network.EgressAllow` → OpenSandbox `NetworkPolicy{DefaultAction:"deny", Egress}`（自动放行 `GOOD_REVIEW_URL` 主机；未配置时不下发策略），含单测与 `OPENSANDBOX_E2E=1` 真机验证。2026-12-25 WSL2 OpenSandbox 1.3.1 实测通过（8.83s）：白名单内 `registry.npmmirror.com` 200、白名单外 `www.baidu.com` 被 DNS 拦截（curl exit 6），测试后无残留容器/沙箱。
- ✅ 拆仓决策：**维持同仓 `platform/`，暂不拆仓**（理由见下文「P5 拆仓决策」）。
- ⏸ 延后项（按需再评估）：KMS/OpenBao 外置密钥、多副本事件总线（Redis Pub/Sub 或 `LISTEN/NOTIFY`）、镜像扫描/签名、强隔离第二 Provider（E2B/Firecracker/gVisor/Kata）、反向隧道、自定义 MCP Server 挂载与 MCP Gateway、LLM Gateway、配额排队（当前超限直接 429）、前端 `web/frontend` 内嵌平台页签（当前用独立内嵌 H5 管理台替代）。

**P5 拆仓决策（2026-12-25）**：
- 结论：**继续同仓 `platform/`，不执行 `git subtree split`**。
- 依据（对照产品化方案 §16.1）：① 平台仍直接复用 `state`（GORM/PG 迁移）、`config`、`knowledge`（Git 代理）、`objectstore`、`harness`、`telemetry` 与 `web/server` 的 JWT/路由组，拆仓会把这些耦合变成跨仓 API 或复制代码；② 当前只有一个内部调用方（good-review）与少量灰度 App，SDK/CLI 与 `/v1` 契约已独立，外部接入无需读内部包；③ 平台能力仍在快速迭代（P4/P5 刚落地），拆仓会显著抬高双仓联调与发布成本。
- 未来触发条件（满足任一即重新评估）：出现 ≥2 个独立业务仓库需要直接依赖 `platform/` Go 包；或需要独立发布节奏/权限/团队归属；或平台需脱离 good-review 单机部署形态（多副本/独立集群）。
- 届时执行路径不变：`git subtree split --prefix=platform` 拆到 `cloud-harness` 仓库，旧仓改用 SDK/HTTP API。

**验收标准**
- 管理台可完成租户/App/API Key/模板/会话/审计/用量全部查询与管理操作；前端 `pnpm test`、`build:h5` 通过并同步静态资源。
- 配额超限、限流、审计查询、用量报表测试通过；关键指标可在 Prometheus 查看。
- 若拆仓：旧仓不 import 平台内部包，双仓通过 SDK/HTTP 联调 e2e 通过。

## 4. 数据模型迁移节奏

| 期 | schemaVersion | 新增表/字段（只做加法） |
|---|---|---|
| P0 | 24 | `tenants`、`apps`（seed 默认租户/App） |
| P1 | 25 | `platform_sessions`、`platform_runs`、`platform_session_events`（落地加 `platform_` 前缀避免与业务表混淆） |
| P2 | 26 | `platform_templates`、`platform_knowledge_sources`、`platform_audit_logs`、`platform_artifacts` |
| P3 | 27 | `platform_api_keys`、`platform_webhooks`、`platform_usage_records` |
| P4 | 28 | `platform_sandbox_instances`、`platform_snapshots` |
| P5 | 29 | `platform_quotas`（配额）、`platform_webhooks.max_attempts`（重试上限列） |

> 现有 `projects/project_groups/messages/tasks/group_settings` 等业务表不改；good-review 作为默认租户下的 App，通过 `sessions.external_ref`（如 `group:<workspace>:<group>`）映射平台 Session。

## 5. 接口契约分期

| 期 | 新增/定稿接口 |
|---|---|
| P0 | `GET /v1/health`、OpenAPI 骨架、错误信封约定 |
| P1 | `POST/GET/DELETE /v1/sessions`、`POST /v1/sessions/{id}/runs`、`GET /v1/runs/{id}`、`POST /v1/runs/{id}/cancel`、`GET /v1/sessions/{id}/events` |
| P2 | `GET /v1/templates`、`GET /v1/templates/{id}`、`/v1/knowledge-sources` CRUD；`/api/platform/*` 管理端基础接口 |
| P3 | `/v1/sessions/{id}/files`、`/v1/sessions/{id}/artifacts`、`/v1/webhooks`、`/v1/usage`、`/v1/audit`；OpenAPI v1 冻结 |
| P4 | `/v1/sessions/{id}/snapshots`（可选） |
| P5 | 管理台所需 `/api/platform/*` 完整接口、配额接口 |

## 6. 每期合并门禁

- `go build ./...`、`go vet ./...`、相关包 `go test -count=1` 全过；涉及前端的 `pnpm test` 与 `build:h5` 通过并同步 `web/server/static/frontend`。
- 涉及 DB 的：迁移在空库与 v23 旧库上各验证一次（升级幂等、版本过高拒绝）。
- 涉及 `platform.enabled` 的：开关关闭时现有全量测试与手工流程不变。
- 文档同步：`docs/architecture/deployment.md`、OpenAPI、必要时的 `docs/plan/` 决策记录。
- 每期一个独立提交（或小 PR），提交信息按模块拆分，便于回滚。

## 7. 风险与待决策

| 风险/决策 | 影响期 | 应对 |
|---|---|---|
| DSH 插件 API 能否被平台侧驱动投递 Run | P1 | ✅ spike 已确认可行：`ctx.agents.create/resume/get` + `agent.followup`（现有 `/channel/inbound` 已使用） |
| 本地单 DSH 进程多 Session 共享 | P1-P3 | 文档明确为本地模式限制；隔离靠 P4 远程沙箱 |
| 首个远程沙箱后端选型与 Docker/K8s 现状 | P4 | 先用 OpenSandbox Docker runtime（无需 K8s）快速验证；规模化再切 K8s runtime / agent-sandbox；Provider 抽象隔离 |
| 沙箱出网与模型 API key 放置 | P4 | 默认只放短期/受限 key 或走 LLM Gateway；出站白名单 |
| `objectstore` 换 `minio-go/v7` 回归风险 | P2 | 保持 `Client` 接口、fake S3 测试、本地 MinIO e2e 回归 |
| SSE 多副本/水平扩展 | P3/P5 | 先单实例；需要多副本时用 Redis Pub/Sub 或 Postgres LISTEN/NOTIFY |
| 平台与业务过早拆分 | P3/P5 | 同仓 `platform/` 起步，按 §16.1 条件拆仓 |
| API 过早冻结 | P3 | 先用 good-review 自身 + 一个内部 App 灰度验证再冻结 v1 |

## 8. 建议开工顺序（P0 首批任务）

1. `state` v24 迁移与默认租户 seed（`state/schema.go` + 新增 `state/platform.go`）。
2. `config` 新增 `platform` 配置段与默认值（`config/section_*.go`、`config_example.yaml`）。
3. `platform/` 包骨架与 `/v1/health` 路由挂载（`web/server/server.go`、`platform/api`）。
4. `platform/api/openapi.yaml` 骨架与统一错误信封/请求 ID 中间件。
5. P1 技术验证 spike：确认 DSH 插件驱动会话的可行路径（决定 P1 的 Run 投递实现方式）。

> 待决策确认后即可从第 1 项开始编码；建议每期结束做一次简短演示（demo）再进入下一期。
