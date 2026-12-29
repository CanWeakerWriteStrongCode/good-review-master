# 部署

## 形态

一台机器跑三样东西：AstrBot（带桥接插件）、本进程、模型服务（可以是本机也可以是远端）。没有容器编排，没有反向代理也能跑，全程内网通信。

```mermaid
flowchart TB
  subgraph "机器 A"
    direction TB
    A1["AstrBot :6199 动作服务"]
    A2["onebot_bridge 插件"]
    G["good-review-master<br/>:18090 入站 / :17090 面板 / :9100 指标"]
    F[("工作目录<br/>config.yaml / secret.yaml / log/")]
    PG[("PostgreSQL :5432<br/>good_review")]
    A1 --- A2
    A2 -->|推事件| G
    G -->|调动作| A1
    G --- F
    G --- PG
  end
  subgraph "机器 B 或本机"
    M["OpenAI 兼容模型<br/>:9070/v1"]
  end
  G --> M
```

## 文件放哪

所有路径都相对**进程的工作目录**（`apppath.ExeDir` 先取 cwd，取不到才退回可执行文件目录），所以启动前先 `cd` 到放配置文件的那一层。

| 路径 | 谁生成 | 说明 |
| --- | --- | --- |
| `config.yaml` | 首次运行自动生成 | 非敏感配置（含 `database` 段），可进版本库 |
| `secret.yaml` | 首次运行自动生成，权限 0600 | API Key、面板密码、IM token、`database_password`，禁止进版本库 |
| PostgreSQL `good_review` 库 | 首次启动自动建表 | 全部消息、档案、统计（表结构见 [domains/state](../domains/state.md)） |
| `log/bot.log` | 运行中 | 单文件 20 MB 切割，留 30 个旧文件、最多 30 天 |
| `web/server/static/frontend/` | 构建脚本拷进来 | 内嵌进二进制的 H5 面板 |
| `sidecar/astrbot_plugin_onebot_bridge/` | 仓库自带 | 拷到 AstrBot 的插件目录 |

## 先起谁

先 AstrBot（`qq_official` 适配器和插件都起来，6199 能连），再起本进程。本进程的 IM 入口在 `runtime.im_listen_addr` 上等事件，AstrBot 推不通只会让对方报错，这边不会有提示。

启动成功后日志里能看到两行地址：`指标端点已启动 addr=http://127.0.0.1:9100/metrics` 和 `Web 管理面板已启动`。没有这两行说明对应的配置被关了或绑定失败——绑定失败只记错误，进程照常干活。

**配置生效方式**：`config.yaml` / `secret.yaml` 在启动时读取一次并固定为运行时快照；运行期间修改文件，主程序轮询发现变化后只在日志里提示「请重启主程序使新配置生效」，不会热替换主配置（避免监听端口、鉴权中间件、平台 service 缓存、harness 子进程等启动期组件出现半新半旧的不一致状态）。提示词（`prompt_*.yaml`）与 i18n 文案仍支持热重载，不受影响。

## 端口

| 端口 | 默认值 | 要不要对外 |
| --- | --- | --- |
| 18090 | `runtime.im_listen_addr` | 不用，只让 AstrBot 访问 |
| 17090 | `runtime.web_port` | 需要的话自己加反代 + TLS；关掉就填 0 |
| 9100 | `runtime.metrics_addr` | 只给 Prometheus；填 `off` 关掉 |
| 6199 | `im.api_base` 指向 | 出站，不监听 |

面板和指标刻意分成两个端口：面板要过 JWT，Prometheus 抓取带不了 token；而且面板关掉时指标依然值得看。

## 构建

两种方式，都先构建前端再编译 Go。

```bash
# 直接跑（开发）
start_main.bat     # Windows，等价于 ./start_main.sh
# 1. pnpm install --frozen-lockfile && pnpm run build:h5
# 2. 产物拷到 web/server/static/frontend/
# 3. sync_wire.bat（wire 图没变就跳过）
# 4. go run ./cmd/good-review

# 出可执行文件
build_exe.bat      # Windows，等价于 ./build_linux.sh
# 同上三步，最后交叉编译 4 个平台到 dist/
# 版本号取 git tag，无 tag 用 commit hash，有未提交改动加 -dirty
```

前端产物是嵌入的（`web/server` 的 `static` 目录），所以只拷二进制不带前端目录，面板会返回"前端资源未构建"的提示页，API 仍然可用。

## 配置从哪来

四层，后面的覆盖前面的：

1. `config.yaml` —— 业务参数，带完整注释，改之前先看那段注释，很多默认值是算过的。
2. `secret.yaml` —— 密钥。不给就用环境变量兜：`GOOD_REVIEW_LLM_API_KEY`、`GOOD_REVIEW_WEB_PASSWORD`、`GOOD_REVIEW_IM_TOKEN`、`GOOD_REVIEW_HARNESS_TOKEN`、`GOOD_REVIEW_DATABASE_PASSWORD`。
3. 环境变量 —— 只覆盖上面这些密钥。
4. PostgreSQL 的 `settings` 表 —— `pipeline`、`assets` 两段的运行时覆盖，键是段名、值是同名字段 JSON。面板改参数就是写这里。

改 `config.yaml` 不用重启：`config/store` 的监听器会换快照。少数字段要重启才生效，例如 `metrics_addr`（监听地址在启动时绑定）、`web_port`。

## DeepSeek harness 与项目知识工作区

- **启动与重启**：`app_harness.auto_start` 只负责确保 DSH 在线；已在线就直接复用，不因插件指纹变化自动重启（重启会打断在途会话和目录亲和）。插件/配置更新后需要手动执行 `restart_harness.bat`（等价于 `scripts/start_harness.ps1 -Restart`）：停 DSH、同步 profile 插件、再启动。
- **统一工作区根目录**：`app_harness.workspace_root`（默认 `data/superagent-sessions`）同时注入 DSH 的 `HARNESS_HUB_SESSION_CWD` 并供 Go 的 `projectworkspace` worker 使用。每个 `(workspace_id, project_id, group_id)` 一个独立群窗口（目录里的 `<group_ref>` 是群短号 `g<groups.id>`，如 `g12`）：
  - `projects/<workspace_id>/<project_id>/<group_ref>/`：DSH 会话 cwd（可写区），`code/` 放 `repo_url` 对应 git 工作副本（按窗口独立克隆），`output/` 放任务产物；
  - 同一窗口内 `knowledge/`：Go 同步的资料区（位于 cwd 内，按只读约定使用），包含 `manifest.json`、`.sync.json`、`files/`、`images/`、`docs/`；同一项目的不同群窗口各自独立投影互不混用；
  - 未关联项目的群使用 `groups/<workspace_id>_<group_ref>/` 兜底（插件侧建 `code/`、`output/`、`knowledge/`）。
  - 旧二维布局不保留：数据库升级到 schema v22 时一次性清空旧 `harness_session_id`（插件按新窗口重建会话），worker 同步时清理旧 `projects/<project_id>/` 与根 `knowledge/`。schema v23 把群目录段从平台长 `group_id` 改成群短号 `g<groups.id>`，同样清空旧会话映射，worker 同步时把旧 `projects/<ws>/<proj>/<平台 group_id>/` 目录整体改名迁移到新目录。
- **项目知识通道（按需拉取模式）**：聊天历史通过内嵌 MCP 的 `search_project_messages` / `get_message_context` 查询（限当前 `scope` 所属群窗口）。后台 `projectworkspace` worker 只把群文件、群图片投影到窗口 `knowledge/files/`、`knowledge/images/` 和 `manifest.json`（启动一次 + 每 2 分钟增量），**不再预同步或定期更新云文档与代码仓库**——窗口 `knowledge/docs/` 与 `code/` 初始保持干净。模型看项目云文档先用内嵌 MCP 的 `list_project_docs` / `search_project_docs` 查清单（`read_project_doc` 仅作不落盘快速预览），再用 harness 本机插件工具 `download_project_doc`（传相对 `path`）按需下载：插件按调用会话自动识别 `scope`（根会话 `r<id>`、子代理 `t<id>`），携带 `harness_token` 调 Go 内部接口 `POST /internal/knowledge/doc/download`，由 Go 服务端校验 `scope` 与项目映射、解密 SK/STS 后经 S3 拉取字节流返回，插件在 harness 本机原子写入 `<cwd>/knowledge/docs/<path>` 并只回给模型本地路径/大小/SHA256（二进制或大文件也能拉，凭据不进模型上下文）。模型想看代码仓库时调插件本地工具 `pull_project_code`：插件向 Go `POST /internal/knowledge/repo/proxy-url` 取带短期令牌的 git 代理地址（`http://<scope>:<令牌>@<go-host>/gitproxy/repo`，令牌 HMAC 绑定 scope+项目+过期时间，不是真实仓库凭据），在 harness 本机执行原生 `git clone` 把仓库拉到 `<cwd>/code/` 并把 `origin` 配成该代理地址。之后沙箱内可直接运行原生 git 命令（`git fetch / pull / checkout / merge / commit / push`），无需专用工具：`GET /gitproxy/repo/info/refs`、`POST /gitproxy/repo/git-upload-pack`、`POST /gitproxy/repo/git-receive-pack` 由 Go 代理校验令牌与 scope 后流式转发到上游——https/http 上游直接转发并注入项目 Token（客户端代理令牌绝不透传上游），ssh / 本机路径上游由 Go 起 `git-upload-pack` / `git-receive-pack` 子进程桥接 stdin/stdout（SSH 私钥只在 Go 临时文件里存在、用完即删）。真实 git 凭据从头到尾不出 Go 进程、不进模型上下文。代理对 receive-pack 解析 pkt-line 命令做推送策略：仅允许 `refs/heads/*`、禁止删除远端分支、禁止直推受保护分支（项目弹窗「受保护分支」填写 `main,master`，对应 knowledge JSON 的 `repo_protected_branches`），并记录审计日志（管理端 `GET /api/gitproxy/audits?project_id=&limit=` 查询最近 500 条内存环形记录，项目卡片「审计」按钮可查看拉取/推送/策略拒绝明细）；`git://` 协议不支持，保存与代理都会提示改用 https:// 或 ssh://；代理令牌 24 小时过期，git 报 401/认证失败时重新调用 `pull_project_code` 刷新 `origin` 即可（`push_project_code` 为等价于原生 `git push origin <branch>` 的便捷封装）。本地 harness 与跨机云 harness 走同一套“Go 代理 + harness 本机原生 git”链路：云 harness 只需能访问 Go（`HARNESS_HUB_URL` + `HARNESS_HUB_INTERNAL_TOKEN` 用于取代理地址），无需直连内网 git 或 MinIO，Go 本机路径仓库也可用。对象存储 SK/STS Token 与 `repo_credential` Token/私钥均以 AES-256-GCM（`enc:v1:`）加密落库，密钥取 `secret.yaml` 的 `credential_encryption_key`（或环境变量 `GOOD_REVIEW_CREDENTIAL_ENCRYPTION_KEY`，未配置回退 `jwt_secret`），上线后不可随意更换。RAG 目前仅保存配置，尚未实现检索消费者。
- **沙箱**：`app_harness.sandbox_mode` 支持 `read-only` / `workspace-write` / `danger-full-access`，按平台分别配置 `sandbox_mode.windows` 与 `sandbox_mode.linux`（也兼容旧的单值写法）：Linux 默认 `workspace-write`（macOS 等非 Windows 也取 `linux`），Windows 默认 `danger-full-access`——Windows 的 `workspace-write` 依赖 ACL 标签与 `SeSecurityPrivilege`，未提权账号会准备失败；修改该配置后必须手动重启 harness 才生效。

## 云 Harness 平台 API（/v1，P0 骨架）

- **启动方式**：平台（Harness Hub）随主程序启动始终运行，`/v1` 路由与 `/platform-console` 始终挂载（不再有 `platform.enabled` 开关）；应用是否把渠道任务交给平台执行由 `app_harness.mode` 控制。数据库结构版本为 **v32**：v24 `tenants`/`apps`，v25 `platform_sessions`/`platform_runs`/`platform_session_events`，v26 `platform_templates`/`platform_knowledge_sources`/`platform_audit_logs`/`platform_artifacts`，v27 `platform_api_keys`/`platform_webhooks`/`platform_usage_records`，v28 `platform_sandbox_instances`/`platform_snapshots`，v29 `platform_quotas` 与 `platform_webhooks.max_attempts` 列，v30 任务表去 `task_id` 业务键、关联列与发起人改 `BIGINT`，v31 `platform_*` 表统一补自增 `id` 主键并把原 TEXT `id` 业务键列改名（改名后仍唯一）。v32 新增 `platform_sessions.workspace_key` 与 `platform_sandbox_instances.expires_at`（迁移时清空旧沙箱台账）。
- 开启后启动时在 `tenants`/`apps` 幂等 seed 默认租户（`platform.default_tenant`，默认 `default`）与默认 App（`platform.default_app`，默认 `default`），重复启动不覆盖人工改过的名称/状态。
- **平台与使用方职责边界（外接式租户插件，2026-12-26 定稿，详见 `docs/plan/cloud-harness-platform-phasing-2026-12-v1.md` §1.1）**：
  - 平台本身**不内建租户业务体系**（用户/组织/角色权限/套餐计费归使用方自行实现）。字段 `tenant_id` 在平台内是**不透明隔离标签（namespace）**，平台不解释含义、不要求预先在 `tenants` 表建记录（`platform_sessions`/`platform_api_keys` 的 `tenant_id` 无外键）。`"*"` 是保留的授权范围通配符，不能作为落库标签。
  - **两级 API Key**：① 普通标签受限 Key（`tenant_id="<具体标签>"`）锁定在自身标签，跨标签按 ID 访问返回 `404`、创建会话传其他标签返回 `403`；② 网关级 Key（`tenant_id="*"`）供使用方后端持有，可跨标签按 ID 操作、跨标签列表、指定标签创建会话，通过 Header `X-Platform-Tenant`、query `?tenant_id=` 或 `POST /v1/sessions` body 的 `tenant_id` 指定目标标签。面板管理员 JWT（无具体 `tenant_id` claim）同样具备跨标签运维权限。`GET /v1/info` 返回 `cross_namespace` 标识。
  - **外接方接口**：`GET /v1/sessions`（按标签过滤分页，返回 `data.items`/`data.total`）、`POST /v1/sessions/:id/dsh-ticket`（API Key scopes `sessions:read` + 标签归属校验后签发 5 分钟聊天票据 URL）。使用方后端校验完自己用户权限后，把票据 URL（拼上平台域名）交给浏览器 iframe 或 302 跳转，浏览器自动换 HttpOnly Cookie 进入聊天，**终端用户不持有平台密钥**。
  - 内置 `tenants/apps` CRUD 与 `tenantQuotaMiddleware` 只是可选的简易标签登记/治理原语，核心 `Session/Run/Key` 不依赖它存在。
- 接口：
  - `GET {base_path}/health`（默认 `/v1/health`）：公开健康检查，返回 `{data:{status,time},request_id}`。
  - `GET {base_path}/openapi.yaml`：OpenAPI 契约文档。
  - `GET {base_path}/info`：受保护接口，当前要求面板 JWT（`Authorization: Bearer <jwt>`，与 `/api/login` 同一 `jwt_secret`）。
  - P1 会话闭环（均需 JWT；JWT 里带 `tenant_id`/`app_id` claim 时按之隔离，否则用默认租户/App）：
    - `POST {base_path}/sessions`（按 `session_key` 幂等，201 新建 / 200 复用）、`GET /sessions/{id}`、`DELETE /sessions/{id}`（停止会话并取消活动 Run）；
    - `POST /sessions/{id}/runs`（支持 `Idempotency-Key` 头、`?wait=true&timeout_sec=60`）、`GET /runs/{id}`、`POST /runs/{id}/cancel`；
    - `GET /sessions/{id}/events`（SSE，`Last-Event-ID` 头或 `after_seq` 参数断点续传，`run_id` 过滤，15s 心跳；服务端自动续写超时）。
  - 内部回调：插件通过 `/internal/platform/events`（Bearer `harness_token` 或会话级 `pst_`）回传 `message.delta` / `tool.called` / `run.completed` / `run.failed` / `reply`（通用渠道回复事件，见下文“群回复回传与渠道协议解耦”）；控制面通过 `platform.plugin_url` 的 `/platform/inbound`、`/platform/cancel` 投递/取消平台 Run。
  - 本地模式说明：Session 使用 `LocalProcessProvider` 分配工作目录（`<platform.workspace_root>/platform/` 下），计算面复用现有单 DSH 进程；单会话多个 Run 串行队列投递，控制面重启遗留的非终态 Run 启动时标记为 `failed`。
  - P2 模板/知识源/平台 Git 代理：
    - 模板：`GET/POST /v1/templates`（按 `name` 自动递增版本、历史版本不可变，支持平台全局模板 `tenant_id=""` 与租户模板）、`GET /v1/templates/{id}`、`POST /v1/templates/{id}/rollback`（以历史版本内容生成新版本回滚）。
    - 知识源：`GET/POST /v1/knowledge-sources`、`GET/PUT/DELETE /v1/knowledge-sources/{id}`；类型 `git` / `object_storage` / `mcp`，凭据 JSON 经 `platform/secret`（AES-256-GCM，`enc:v1:` 前缀）加密落库，接口只返回脱敏视图（密钥显示 `"***"`），更新时传 `"***"` 或省略保持旧值；`git://` 与不符合协议的凭据直接拒绝。
    - 平台 Git 代理：知识源 scope 形如 `psess~<sessionID>` 或 `psess~<sessionID>~<sourceID>`（用 `~` 而不用 `:`，避免 git BasicAuth 把用户名截断在冒号）；`POST /v1/sessions/{id}/git-proxy-url`（body 可带 `source_id`）或 `POST /internal/knowledge/repo/proxy-url`（`scope` 传 `psess~...`）签发 24h 令牌，HMAC 绑定 `scope + sourceID + exp`，与项目级 Git 令牌域隔离；严格校验知识源属于会话的 tenant/app，推送策略（禁删、受保护分支）与原代理一致。
    - 审计：平台 Git 代理拉取/推送/策略拒绝同时写内存环形与 `platform_audit_logs` 表（带 `tenant_id/app_id/session_id`），`GET /v1/audit` 查询。
    - `objectstore` 已切换底层为 `minio-go/v7`（`objectstore.Client` 接口、ListObjectsV2 分页、虚拟主机/path 寻址与错误脱敏保持不变）。
  - P3 API Key / Webhook / 用量 / SDK：
    - API Key：管理接口 `GET/POST /v1/api-keys`、`DELETE /v1/api-keys/{id}`（需 JWT 或 `apikeys:admin` scope）。签发时明文 `hk_<48hex>` 仅返回一次，库里只存 SHA-256 哈希与前缀；调用 `/v1` 时用 `Authorization: Bearer hk_...`，按 scopes（如 `sessions:read/sessions:write/runs:write/templates:read/usage:read/audit:read`）校验，越权返回 `403 FORBIDDEN`；吊销或过期返回 `401`。JWT 视为管理/内部全权限令牌。
    - 限流：API Key 按 Key 维度做内存令牌桶限流（默认 100 QPS、burst=200），超限返回 `429 RATE_LIMITED` 与 `X-RateLimit-Limit`。
    - Webhook：`GET/POST /v1/webhooks`、`DELETE /v1/webhooks/{id}`（secret 加密落库，仅创建时返回一次明文）。事件投递带 `X-Platform-Event`、`X-Platform-Event-ID`（重试复用同一 ID 供去重）、`X-Platform-Signature-256: sha256=<hex>`，失败按 1s/3s/10s 指数退避重试，按订阅 `events` 与 `app_id` 过滤。
    - 用量与审计：`GET /v1/usage`（聚合 `run` 次数、`run.duration_seconds`、`session.duration_seconds` 等指标）；审计接口 `GET /v1/audit` 支持 `id` 游标 `cursor`，列表类接口支持 `limit`/`cursor`（不透明 base64 偏移）并在响应顶层返回 `next_cursor`。
    - 契约与客户端：OpenAPI 定稿 `1.0.0`；Go SDK 在 `sdks/go`（`package harness`），CLI 为 `go run ./cmd/harnessctl`（子命令 `session create/get/run/events/stop`、`run get/cancel`，环境变量 `HARNESS_BASE_URL`/`HARNESS_API_KEY`），TypeScript SDK 在 `sdks/ts/client.ts`，Python SDK 在 `sdks/python/harness_client.py`（纯标准库）。
  - P4 OpenSandbox 远程沙箱模式（`platform.runtime: opensandbox`）：
    - 配置：`runtime: opensandbox`、`opensandbox_domain`（默认 `localhost:8080`，可指 WSL 或远端 Docker runtime，无需 K8s）、`opensandbox_api_key`（或环境变量 `OPEN_SANDBOX_API_KEY`）、`sandbox_image`（默认 `alpine:latest`，生产换内置 DSH+插件的 harness 镜像）、`sandbox_ttl_seconds`（默认 1800）、`public_base_url`（沙箱可回连控制面的基地址，推荐 WSL2 NAT 网关地址 `http://<vEthernet(WSL) IP>:<web_port>` 并配合防火墙放行；用 SSH 反向隧道时填 `http://172.17.0.1:<web_port>`）。
    - 会话创建支持 `POST /v1/sessions` 传 `template_id`：按模板渲染 `SandboxSpec`（镜像、entrypoint、CPU/内存、TTL、env、工作目录）并调用 `OpenSandboxProvider.Start` 创建远程沙箱；沙箱台账写 `platform_sandbox_instances`。
    - 拉取式 Run 桥接（沙箱只需出站访问控制面，无需入站端口）：拉取模式下 Run 保持 `queued`；沙箱内插件每 1.5s 调 `POST /internal/platform/runs/claim` 原子领取（`FOR UPDATE SKIP LOCKED` 防重复领取）并 `agent.followup` 执行，事件仍回传 `/internal/platform/events`。
    - 沙箱短期令牌：启动沙箱注入 `HARNESS_HUB_SESSION_TOKEN`（`pst_...` HMAC 令牌，绑定 `session_id` 和有效期，24h），不注入全局 `harness_token`；`/internal/platform/events` 与 `/internal/platform/runs/claim` 接受全局 token 或匹配 `session_id` 的短期令牌（跨 session 冒领返回 401）。插件在远程模式需把仓库作为 `opensandbox` runtime 启动镜像内的 superagent 插件并设置 `HARNESS_HUB_PLUGIN_PORT` 等环境。
    - 生命周期回收：停止会话会停止沙箱并把台账置为 `stopped`；服务首次构建 Service 时执行 `RecoverOrphanSandboxes`（后端已消失的实例修正台账，会话已停止但沙箱仍活着的销毁回收）。
    - 本地验证：配置 `platform.runtime: opensandbox`、`opensandbox_api_key`（或 env），启动后即可通过 `/v1` 操作远程沙箱。
  - P5 多租户治理（配额/限流、密钥轮换、管理端 API、内嵌管理台、指标告警、出站白名单）：
    - **配额与限流**：`platform_quotas` 表按 `tenant_id + app_id` 配置（`app_id` 为空表示租户级默认，App 级非 0 字段覆盖默认）：`max_concurrent_sessions`、`max_concurrent_sandboxes`、`max_session_ttl_seconds`、`max_cpu_millicores`、`max_memory_mb`、`api_qps`、`max_webhook_attempts`。会话创建在事务内用 `pg_advisory_xact_lock(hashtext('plat-sess-quota:'||tenant))` 串行化：先做幂等检查，再校验租户/App 状态、并发会话与并发沙箱计数，超限回滚不残留会话行；规格类限额（TTL / CPU 毫核 / 内存 MB，支持 `500m`/`2` 与 `512Mi`/`4Gi` 解析）在启沙箱前拦截。错误码：`429 QUOTA_EXCEEDED`（响应 `data` 含 `resource/max/current/unit`）、`403 SCOPE_INACTIVE`（租户或 App 被停用）、`400 INVALID_SCOPE`。租户级 QPS 限流中间件按 `api_qps` 做内存令牌桶（burst = `max(2, ceil(2*qps))`），停用租户直接 403；`QuotaService` 未启用时不生效。
    - **Webhook 重试上限**：创建 Webhook 时可传 `max_attempts`（0-16，0 表示用默认退避策略），投递时按订阅值截断总尝试次数；`platform_webhooks.max_attempts` 落库。
    - **Secret Broker 多版本密钥轮换**：密文格式升级为 `enc:v1:<kid>.<base64url>`（`kid = hex(sha256("platform-secret-broker-kid/v1|"+passphrase)[:4])`，旧无 kid 密文继续可解）。配置 `platform.previous_secret_keys`（或对应 env 列表）后，`RotateStore` 会把所有旧密钥密文（知识源凭据、Webhook secret）用当前密钥重加密，二次执行幂等。管理端 `GET /api/platform/secrets/status`、`POST /api/platform/secrets/rotate` 查看/触发轮换，返回 `{active_key_id, scanned, rotated, already_current, failures}`（`failures` 仅含 `资源类型:ID`，不含密文/口令）。轮换流程：先在 `previous_secret_keys` 里加入旧口令 → 重启加载 → 调用 `/secrets/rotate` 成功后再从配置移除旧口令。
    - **日志脱敏**：Git 代理审计/错误日志统一经 `knowledge.ScrubProxyLogError` 处理（去 `://user:pass@`、`token=/access_token=/api_key=/password=`、`Bearer xxx`、PEM 私钥块、`pst_`/`hk_` 令牌，截断 512 字）。
    - **管理端 API**（`/api/platform/*`，挂载在现有面板 JWT 组内，`AuthMiddleware` 解析出的 `username` 作为操作人写入审计；所有写操作落 `platform_audit_logs`）：
      - `GET /overview`（租户/App/会话/Run/沙箱/API Key/Webhook 计数与运行状态）；
      - `GET/POST /tenants`、`PUT /tenants/:id`（默认租户不可停用）、`GET/POST /apps`、`PUT /apps/:tenant/:app`（默认 App 不可停用）；
      - `GET/POST /api-keys`（`tenant_id`/`app_id` 缺省用默认租户/App）、`DELETE /api-keys/:id?tenant_id=`；
      - `GET/POST /templates`、`POST /templates/:id/rollback`；
      - `GET/POST /webhooks`（含 `max_attempts`）、`DELETE /webhooks/:id`；
      - `GET/PUT/DELETE /quotas`（按 `tenant_id` + `app_id`）；
      - `GET /sessions?limit=&offset=`（返回 `total`）、`GET /sessions/:id`（聚合 `session/sandboxes/runs/events`）、`DELETE /sessions/:id`、`POST /runs/:id/cancel`；
      - `GET /audit`（支持 `tenant_id/app_id/session_id/action/cursor_id/limit`，返回 `next_cursor_id`）、`GET /usage?days=`（汇总 + 按天）、`GET /secrets/status`、`POST /secrets/rotate`。
    - **内嵌管理台**：`GET /platform-console`（及 `/platform-console/`，随平台始终注册）返回 `web/server/static/platform/index.html`（`//go:embed static/platform`，原生 HTML/CSS/JS 单页、零外部依赖，不走 uni-app 构建）。登录支持用 `POST /api/login` 换 JWT 或直接粘贴 Token（存 localStorage）；9 个标签页：概览 / 租户与 App / API Key / 模板 / 配额 / 会话 / Webhook / 审计 / 用量；模板 env 中 `*KEY*/*TOKEN*/*SECRET*/*PASSWORD*` 变量只显示 `***`。
    - **Prometheus 指标与告警**：`telemetry/platform_metrics.go` 注册到 `/metrics`（`platform_session_start_duration_seconds{provider,result}` Histogram、`platform_sandbox_start_total{provider,result}`、`platform_sandbox_running` Gauge、`platform_runs_finished_total{status}`、`platform_events_total{type}`、`platform_quota_rejected_total{resource}`、`platform_git_proxy_requests_total{action,result}`；label 均经归一化函数限制基数）。告警规则见 `deploy/prometheus-alerts.yml`（沙箱启动失败率 >30%、会话启动 P95 >30s、Run 失败率 >30%、配额拒绝激增、运行沙箱过多），在 Prometheus 主配置 `rule_files` 中引入即可。
    - **出站白名单（OpenSandbox NetworkPolicy）**：模板新增 `egress_allow: ["host[:port]", ...]`（也支持带协议的完整 URL，渲染为域名/端口规则），经 `SandboxSpec.Network.EgressAllow` 传给 `OpenSandboxProvider`。仅当 `egress_allow` 非空时才下发 `NetworkPolicy{DefaultAction:"deny", Egress:[...]}`，并自动附带 `HARNESS_HUB_URL` 的主机（保证沙箱能回调控制面）；未配置时不下发任何网络限制，行为与 P4 一致。
      - 依赖：OpenSandbox server 侧需要 `opensandbox/egress:release-1.3.0` 镜像（`.sandbox.toml` 的 `[egress] image/mode="dns"`），sidecar 以 DNS 方式拦截非白名单域名。镜像需提前拉到 OpenSandbox 所在 Docker（`docker pull opensandbox/egress:release-1.3.0`）；本机 WSL 直连 Docker Hub/镜像源极慢时，可临时把 dockerd 的 HTTPS 代理指向 Windows 本地代理（SSH `-R 127.0.0.1:7898:127.0.0.1:7897` + `/etc/systemd/system/docker.service.d/proxy.conf`，拉完恢复原 `daemon.json` 与 drop-in）。
      - 真机验证用例：`OPENSANDBOX_E2E=1 OPENSANDBOX_DOMAIN=localhost:8080 OPENSANDBOX_PROTOCOL=http OPENSANDBOX_API_KEY=<key> go test ./platform/sandbox -run TestP5OpenSandbox出站白名单 -v -count=1`（可用 `OPENSANDBOX_EGRESS_IMAGE` 覆盖沙箱镜像，默认 `harness-hub/harness-sandbox:latest`）。2026-12-25 本机 WSL2 OpenSandbox 1.3.1 实测通过（8.83s）：白名单内 `https://registry.npmmirror.com/pnpm` 返回 `200`，白名单外 `https://www.baidu.com/` 被 DNS 拦截（`curl: (6) Could not resolve host`，HTTP 码 `000`）；测试后 `docker ps -a` 与 `/v1/sandboxes` 均无残留。
- 约定：平台 API 使用真实 HTTP 状态码（401/404/500 等），错误信封 `{code,type,message,request_id}`；每个响应带 `X-Request-ID`（客户端传 `X-Request-ID` 会透传）。
- 相关配置段：`platform` 只放平台层自身配置（`platform.base_path / default_tenant / default_app / public_base_url / runtime / opensandbox_* / sandbox_image / sandbox_ttl_seconds / agent_preset / previous_secret_keys / workspace_root / plugin_url / sandbox_host_data_root / llm_auth_header / sandbox_llm_base_url`）；应用层对接与渠道桥接配置独立放在顶层 `app_harness` 段（`mode（local_dsh | platform_sandbox）/ channel_task_template_id / channel_task_image / sandbox_ttl_seconds / agent_preset / mcp_listen_addr / workspace_root / plugin_url / auto_start / profile / sandbox_mode`）。两段解耦、不做跨段自动继承：共用的 `sandbox_ttl_seconds / workspace_root / plugin_url` 在 `platform` 与 `app_harness` 中各写一份相同值。`platform.base_path` 不能占用 `/api`、`/internal`、`/gitproxy` 等现有前缀。

### Harness 远程沙箱镜像与真沙箱 LLM 联调（已实测通过）

**镜像构建**（在 Linux 或 WSL2 的 Docker 中构建，无需 K8s）：

```bash
# 在仓库根目录执行（默认镜像 tag：harness-hub/harness-sandbox:latest）
bash deploy/opensandbox-harness/build.sh
# 可选覆盖：
#   NPM_REGISTRY=https://registry.npmjs.org DSH_SPEC=@deepseek-ai/dsh@0.3.0-rc.4 \
#   bash deploy/opensandbox-harness/build.sh registry.example.com/harness-sandbox:0.1.0
```

- 镜像内容（`deploy/opensandbox-harness/Dockerfile`）：`node:24-bookworm-slim`（当前 DSH `0.3.0-rc.4` 要求 Node `^24.22.3 || >=26.13.1`，不能用 Node 22）+ `pnpm@10` + 全局预装 `@deepseek-ai/dsh`（带 `--allow-scripts=@deepseek-ai/dsh-subprocess-local,koffi,node-pty,protobufjs`，否则原生工具链缺二进制）+ `git/curl/python3`；插件 `plugins/superagent` 在构建期通过 `dsh plugin --profile web add link:/opt/superagent` 装进 `DSH_HOME=/opt/dsh-home`，冷启动无需再联网拉包。
- 容器入口脚本 `deploy/opensandbox-harness/entrypoint.sh`：根据 `HARNESS_HUB_LLM_API_BASE` / `HARNESS_HUB_LLM_MODEL` / `HARNESS_HUB_LLM_CONTEXT_WINDOW`（默认 32768）/ `HARNESS_HUB_LLM_REASONING_EFFORT`（默认 `off`）生成 `/tmp/harness-runtime.patch.yml`（与 `harness.BuildRuntimePatch` 同构的 `good-review` provider 路由），后台常驻启动 `dsh --profile web --patch ... --no-open`（日志同时写容器 stdout 与 `/tmp/harness-dsh.log`，`OpenSandboxProvider.Logs` 未实现时可用 `Exec cat` 查看）。
- **OpenSandbox entrypoint 关键坑（实测确认）**：
  - OpenSandbox Docker runtime 会把容器 `entrypoint` 强制设为 `/opt/opensandbox/bootstrap.sh`（bootstrap 先起 `execd` 再前台运行容器命令，因此 `Provider.Exec/CopyIn/CopyOut` 始终可用），并把 `SandboxCreateOptions.Entrypoint` 作为 `cmd`。
  - **`entrypoint` 传空时 OpenSandbox 默认使用 `tail -f /dev/null`，不会使用镜像的 `CMD`**！因此使用本镜像的模板**必须显式设置** `"entrypoint": ["/usr/local/bin/harness-entrypoint.sh"]`。
- **模型凭据**：镜像与平台本身不预置长期 LLM Key；模板 `env` 里通过 `HARNESS_HUB_LLM_API_KEY` 传入模型网关 Key。联调/生产建议配受限或短期 Key（或在网关侧按来源限权），后续由 LLM 凭证代理进一步收敛。

**模板 JSON 示例**（`POST /v1/templates`）：

```json
{
  "name": "dsh-llm-sandbox",
  "image": "harness-hub/harness-sandbox:latest",
  "entrypoint": ["/usr/local/bin/harness-entrypoint.sh"],
  "workspace_dir": "/workspace",
  "ttl_seconds": 1800,
  "resources": {"cpu": "2", "memory": "4Gi"},
  "env": {
    "HARNESS_HUB_LLM_API_BASE": "http://172.17.0.1:19070/v1",
    "HARNESS_HUB_LLM_MODEL": "qwen3.5-4B",
    "HARNESS_HUB_LLM_CONTEXT_WINDOW": "32768",
    "HARNESS_HUB_LLM_REASONING_EFFORT": "off",
    "HARNESS_HUB_LLM_API_KEY": "<模型网关API Key>",
    "DSH_PERMISSION_MODE": "danger-full-access"
  }
}
```

**控制面网络可达性（WSL2 Docker runtime 重点）**：

- 沙箱内的 `HARNESS_HUB_URL`（取 `platform.public_base_url`）与 `HARNESS_HUB_LLM_API_BASE` 必须能从**沙箱容器**内访问。**推荐走 WSL2 NAT 网关直连（无需 SSH 反向隧道）**：WSL2 默认 NAT 模式下，Windows 的 `vEthernet (WSL)` 网卡 IP（即 WSL 默认网关，WSL 内 `ip route | grep default` 查看，如 `172.21.48.1`）就是容器和 WSL 访问 Windows 宿主机的直达网关；把它配进 `public_base_url`（如 `http://172.21.48.1:17090`），沙箱内 MCP 地址与 `HARNESS_HUB_LLM_API_BASE` 的主机都会自动跟着派生。
- **前提：Windows 防火墙放行入站**。注意两点：① 程序启动弹窗点「允许」只生成按 exe 路径的普通程序级规则，换二进制/换 `go run` 临时路径就可能失效，还可能被历史 `Block` 规则覆盖；② **WSL→Windows 的入站流量还会被 Hyper-V 防火墙的 `DefaultInboundAction=Block` 拦截**，必须显式加 Hyper-V 规则。管理员 PowerShell 执行一次：
  ```powershell
  New-NetFirewallHyperVRule -Name "good-review-wsl-in" -DisplayName "good-review: allow WSL containers to host" `
    -VMCreatorId "{40E0AC32-46A5-438A-A0B2-2B479E8F2E90}" -Direction Inbound -Action Allow -Protocol TCP `
    -LocalPorts 17090,19100,9070
  New-NetFirewallRule -Name "good-review-wsl-in" -DisplayName "good-review: allow WSL containers to host" `
    -Direction Inbound -Action Allow -Protocol TCP -LocalPorts 17090,19100,9070 -RemoteAddress 172.16.0.0/12
  ```
  来源限定 `172.16.0.0/12`（WSL 网关段 + docker 网段），不对局域网/公网开放；`9070` 为本地模型服务端口（不用本机模型可去掉）。撤销：`Remove-NetFirewallHyperVRule -Name good-review-wsl-in` 与 `Remove-NetFirewallRule -Name good-review-wsl-in`。
  - **推荐直接用 Python 脚本配置**（避免 PowerShell 粘贴出错或漏建 Hyper-V 规则）：`python scripts/allow_wsl_firewall.py`（非管理员会自动请求 UAC 提权；自动同时建好普通防火墙端口规则与 Hyper-V 规则，`--check` 只读检查、`--remove` 撤销）。WSL 的 NAT 网关 IP 在 Windows 重启/大版本更新后可能变化，变了按 `ip route` 当前值同步改 `public_base_url`。
- **备选（不改防火墙时）**：Windows → WSL 的 SSH 反向隧道（WSL sshd 设 `GatewayPorts clientspecified`），在 `172.17.0.1` 上监听并转发回 Windows 回环：
  ```bash
  ssh -N -R 172.17.0.1:17090:127.0.0.1:17090 -R 172.17.0.1:19100:127.0.0.1:19100 -R 172.17.0.1:9070:127.0.0.1:9070 \
    -i ~/.ssh/<wsl_key> -p 2222 xcxia@localhost
  ```
  此时 `public_base_url` 用 `http://172.17.0.1:<web_port>`。若控制面本身直接跑在 WSL2 内（Linux 二进制），沙箱直接访问 `http://172.17.0.1:<web_port>` 即可，无需防火墙或隧道。

**通讯平台任务接入平台远程沙箱（`app_harness.mode`，当前接入渠道：QQ）**：

- **作用与前置**：`app_harness.mode: platform_sandbox` 时，已接入的通讯平台（当前为 QQ）群任务指令（`#新建任务` / `#项目查询` / `#修改任务` / `#开始任务` / `#取消任务`）不再投递给本机 DSH 的 `/channel/inbound`，而是由 `app/channel_platform_bridge.go` 的通用渠道任务桥接（`channelTaskBridge` + `ChannelAdapter` 接口，QQ 适配实现见 `app/qq_channel_adapter.go`）创建平台 Run 交给 OpenSandbox 远程沙箱内的完整 Super Agent（保留群根会话、`dispatch_task` 子代理、任务计划/审批状态机、`send_group_message` 回群、云文档/代码按需拉取）。前置条件校验分两层：config 层校验 `app_harness.mode=platform_sandbox` 需 `platform.public_base_url` 非空且 `platform.runtime` 支持多会话+拉取模式（`platform.runtime` 只要求是合法标识符，不写死 `local|opensandbox`）；app 启动时 `validatePlatformRuntime` 再校验 `platform.runtime` 已在 `platform/backend` 注册表注册、且其静态能力具备 `MultiSession && PullMode`（内建后端中只有 `opensandbox` 满足），不满足则启动报错。该模式不依赖本地 DSH。
- **关闭本地 DSH**：`app_harness.mode=platform_sandbox` 时 `app/build.go` 不再自动拉起本地 DSH（即使 `app_harness.auto_start=true`），任务分发改走平台会话桥接；内嵌 MCP 改为监听通配地址 `0.0.0.0:<app_harness.mcp_listen_addr 端口>` 供沙箱访问（本机客户端地址仍归一化为 `127.0.0.1`），本机已有的旧 DSH 进程需手动停掉一次。`app_harness.mcp_listen_addr` 配成 `127.0.0.1:19100` 也会被通配监听——生产请确保机器防火墙/内网边界可信，因为 19100 端口会对非本机网卡开放（仍有 Bearer 鉴权兜底）。
- **群窗口 ↔ 平台会话**：应用层把「机器人账号(workspace) × 群」显式定义为**群窗口键** `window_key = "<channel>:<workspace_id>:<group_id>"`（QQ 渠道为 `qq:<workspace_id>:<group_id>`，由 `ChannelAdapter.WindowKey` / `ChannelWindowKey` 生成），并作为平台会话的 `external_ref` 落库（同时写入 metadata 的 `channel_window_key`）。投递时按该键查找最近活跃会话并检查台账 running、未超 `sandbox_ttl_seconds` 且 `Provider.Status` 为 running：存活则直接复用（沙箱内复用同一群根会话上下文），否则先 `StopSession` 再新建。未指定 `channel_task_template_id` 时使用 `channel_task_image`（默认 `harness-hub/harness-sandbox:latest`）并显式传 `entrypoint: ["/usr/local/bin/harness-entrypoint.sh"]`。
- **串行领取与终态**：后端具备拉取模式（`Capabilities.PullMode`，如 `runtime=opensandbox`）时平台 Run 开启 `SerializePull`（SQL 层 `NOT EXISTS` 保证同一 Session 有 running/waiting_input Run 时不领取下一个 queued Run）。渠道 Run 的 `input` 为 `{"kind":"channel_task","prompt":...,"channel":"qq","channel_payload":<原 /channel/inbound 载荷>}`；沙箱插件领取到 `kind=channel_task` 后按 `input.channel` 分发到对应渠道适配分支（QQ 走 `handleQQChannelInboundBody`，与原 HTTP `/channel/inbound` 共用逻辑），首轮 `turn/end` 通过 `channelPlatformRuns` 映射回传 `run.completed` / `run.failed`（首轮未调用 `send_group_message` 时先兜底上报 `reply` 再回传终态）。渠道根会话的 DSH 会话续聊同样归平台会话管理：领取 `channel_task` 时插件把 `claim` 返回的 `harness_session_id`（取自 `platform_sessions`，由上一轮终态事件回写）作为恢复会话 ID 传给根会话，本沙箱内 `resume` 失败才新建；平台模式下插件**不读也不回写**宿主 `group_settings.harness_session_id`（跳过 `/internal/channel/sessions` 恢复与 `/internal/channel/session` 回写，避免不同沙箱容器/本地 DSH 互相污染会话 ID），这两个接口仅供 `local_dsh` 本地模式使用。Go 侧 `watchPlatformRun` 20 分钟未收到终态会兜底置失败，防止串行队列永久卡死。
- **群回复回传与渠道协议解耦**：平台模式下沙箱插件不再直接调用 `/internal/channel/send`（该接口写死 OneBot），而是把 `send_group_message` 与首轮 `turn/end` 兜底回复统一通过 `deliverReply` 上报为通用会话事件 `type="reply"` 到 `/internal/platform/events`（`payload` 携带 `text` / `reply_to`（`m<id>`）/ `mention`（`u<id>`）短引用）。平台层只校验 `run_id` 属于该 `session_id` 后写入 `platform_session_events`（允许挂在已终态 Run 下，用于子代理异步汇报轮次；不修改 Run 终态，空文本返回 400），并由 `Service.emit` 通知监听器。控制面 `web/server/platform_reply_dispatch.go` 内的回复分发器以当前 `MaxPlatformSessionEventID` 为启动基线（重启不重投历史回复），按事件自增 `id` 升序消费 `reply` 事件，从会话 `metadata` 读取 `channel` / `channel_workspace_id` / `channel_group_id`（非渠道绑定的通用 API 会话只留在事件流供 SSE/Webhook 消费，不做外部投递），再交给应用层注册的 `ChannelReplySender` 调用具体渠道的 `ChannelAdapter.Send`（QQ 实现为 `qqChannelAdapter.Send`：解析 `m<id>`/`u<id>` 短引用回 QQ 消息号与 QQ 号后调 OneBot，解析失败降级为不引用/不 @ 发送，不丢正文；单条投递失败只记日志并推进游标，不阻塞后续回复）。插件侧在 `turn/end` 中先 `await` 回复事件落库再上报 `run.completed`/`run.failed`，保证 `reply` 的 `seq` 在终态事件之前；离线期间 `reply` 同样进入插件 `outbox` 按序补发。本地 `local_dsh` 模式仍由 `deliverReply` 直接调 `/internal/channel/send`；Go 侧 `/internal/channel/send` 也优先委托给应用层注册的同一渠道发送回调（`ChannelReplySender` → `ChannelAdapter.Send`，支持可选 `channel` 字段，默认 `qq`），短引用解析与跨群 403 校验保留在接口层，发送失败返回 502（业务失败，插件直接报错给模型而不入离线队列），仅未注册回调时才回退旧的 `obClient` 直连。
- **平台层命名（Harness Hub）**：平台注入沙箱的环境变量统一使用 `HARNESS_HUB_` 前缀（`HARNESS_HUB_URL`、`HARNESS_HUB_SESSION_ID`、`HARNESS_HUB_SESSION_TOKEN`、`HARNESS_HUB_POLL`、`HARNESS_HUB_INTERNAL_TOKEN`、`HARNESS_HUB_MCP_URL`、`HARNESS_HUB_MCP_TOKEN`、`HARNESS_HUB_LLM_API_KEY`、`HARNESS_HUB_LLM_API_BASE`、`HARNESS_HUB_LLM_MODEL`、`HARNESS_HUB_LLM_CONTEXT_WINDOW`、`HARNESS_HUB_LLM_REASONING_EFFORT`、`HARNESS_HUB_SESSION_CWD`、`HARNESS_HUB_PLUGIN_PORT`、`HARNESS_HUB_OUTBOX_FILE`、`HARNESS_HUB_AGENT_PRESET`、`HARNESS_HUB_PLUGIN_BUILD`），不再保留任何旧名兼容别名。宿主进程的 `GOOD_REVIEW_*` 密钥环境变量（如 `GOOD_REVIEW_WEB_PASSWORD`）属于 good-review 应用自身配置，不在此列。
- **沙箱环境注入**：除平台原有的 `HARNESS_HUB_SESSION_TOKEN`（`pst_`）、`HARNESS_HUB_POLL=1`、`HARNESS_HUB_URL` 外，通用渠道会话注入 `channelSessionEnv` 额外注入 `HARNESS_HUB_MCP_URL`（`http://<public_base_url host>:<mcp_port>/mcp`）、`HARNESS_HUB_MCP_TOKEN`（会话级 `pst_` 24h）、`HARNESS_HUB_SESSION_CWD=/workspace`、`HARNESS_HUB_AGENT_PRESET`、`HARNESS_HUB_LLM_API_BASE`（若原配置是 `127.0.0.1/localhost` 回环，自动把主机改写为 `public_base_url` 的 host 并保留端口）、`HARNESS_HUB_LLM_MODEL`、`HARNESS_HUB_LLM_API_KEY`、`HARNESS_HUB_LLM_CONTEXT_WINDOW`、`HARNESS_HUB_LLM_REASONING_EFFORT`。插件自带的 `cordis.patch.yml` 会读取 `HARNESS_HUB_MCP_URL` / `HARNESS_HUB_MCP_TOKEN` 自动挂载 `mcp-good-review` MCP 客户端。`HARNESS_HUB_AGENT_PRESET` 优先级：应用层 `ExtraEnvFunc`（`app_harness.agent_preset`）> 模板 `env` 显式指定值 > 平台默认 `platform.agent_preset`（平台 `EnvForSession` 注入，默认 `minimal`）> 镜像 `ENV` 与插件代码兜底 `minimal`。
- **权限隔离（最小权限）**：`pst_` 令牌只有会话 `metadata` 带有 `channel`、`channel_workspace_id`/`channel_group_id`（即渠道绑定平台会话）且状态非 `stopped` 才能访问 `/internal/channel|tasks|knowledge` 与内嵌 MCP，且仅限绑定群窗口：群 settings/session/send 强制核对 `workspace_id+group_id`；任务读写按已存任务的群归属校验（含 `t<id>` 短号）；`/internal/knowledge/*` 的 `scope`（`r<id>`/`t<id>`）必须属于该群；`pst_` 调 MCP 工具同样逐次校验 `scope` 属于绑定群（`SetExtraTokenScopeValidator`），且禁止用裸 `url` 调 `view_image`（收敛 SSRF）。未绑定群窗口的普通平台会话令牌调 MCP 会被拒绝；全局 `harness_token` 保持全权限兼容本地模式。`/internal/platform/claim|events` 仍按 `session_id` 精确绑定校验 `pst_`。
- **群文件/图片按需拉取**：本地 `projectworkspace` worker 照旧在本机维护窗口 `knowledge/files|images/` 与 `manifest.json`；新增 `GET /internal/knowledge/group-manifest?workspace_id&group_id` 与 `GET /internal/knowledge/group-file?workspace_id&group_id&path`（只读流式返回，限定 `knowledge/files/`、`knowledge/images/` 前缀并防目录穿越）。沙箱插件每次接到渠道任务先拉最新 manifest 写到窗口 `knowledge/manifest.json`；模型通过本地工具 `download_group_file(path, refresh?)` 把需要的文件/图片下载进沙箱本地窗口目录后再读取（本地已有副本默认直接复用）。
- **沙箱 `/workspace` 外挂宿主目录（`platform.sandbox_host_data_root`）**：非空（如 `/home/xcxia/harness-sandboxes`）时，每个新远程沙箱会话在该根目录下按平台 `session_id`（`sess_<hex>`）建子目录，通过 OpenSandbox `Volumes`（`Host` bind mount，rw）挂载为容器 `/workspace`（同时作为 `SandboxSpec.WorkspaceDir` 落库与 Run `cwd`）。容器停止/TTL 回收后宿主目录仍保留，模型下载的群文件、云文档副本与 clone 的代码仓库不会因容器重建丢失；不同会话子目录互相隔离。留空 `""`（默认）不挂载，沿用容器可写层。注意：该路径必须是 OpenSandbox server 所在 Linux/WSL2 文件系统的绝对路径（不要填 Windows 路径或 `/mnt/c`、`/mnt/d`），且必须配置到 OpenSandbox server 配置文件（默认 `~/.sandbox.toml`）的 `[storage] allowed_host_paths` 白名单并重启 `opensandbox-server` 服务（服务端默认 `allowed_host_paths = []` 时拒绝一切 Host 绑定挂载）。
- **出站凭据代理（OpenSandbox Credential Vault，沙箱内零真实模型 Key）**：OpenSandbox 远程沙箱固定开启 `credentialProxy`（要求 OpenSandbox server `~/.sandbox.toml` 中 `[egress] mode = "dns+nft"`）与出站网络策略 `defaultAction: "deny"`（自动放行 `platform.network`/调用方白名单、`HARNESS_HUB_URL` 主机、`HARNESS_HUB_MCP_URL` 主机与模型网关主机）。`EnvForSession` 与渠道 `channelSessionEnv` 注入沙箱的 `HARNESS_HUB_LLM_API_KEY` 一律为固定占位值 `placeholder-not-a-secret`，真实 Key 只交给 sidecar Credential Vault。当沙箱侧模型地址 `HARNESS_HUB_LLM_API_BASE` 为 **FQDN 域名 + 标准端口（https:443 / http:80）** 时，`SandboxBackend.Start` 自动生成 `bearer`（默认，或 `platform.llm_auth_header` 指定 `Authorization`）或 `apiKey`（自定义头名）绑定注入规则；若含 `http` 绑定则通过请求 env 给 sidecar 传 `OPENSANDBOX_EGRESS_CREDENTIAL_VAULT_REQUIRE_TLS=false`（服务端会剥离该变量给 sidecar，不进沙箱容器）。本地 IP / 非标准端口模型网关（如 `http://172.21.48.1:9070/v1`）不绑保险柜，沙箱直接用占位 Key 走白名单直连（本地服务无需外部密钥）；需要给本地 HTTP 网关注入真 Key 时用 `platform.sandbox_llm_base_url` 配标准端口 FQDN 入口。绑定路径匹配同时含基路径本身与 `基路径/*` 子路径。`SandboxBackend.RotateCredential` / `OpenSandboxProvider.RotateCredential` 支持不重启沙箱热轮换密钥（`PatchCredentialVault`）。Vault 初始化失败会 fail-closed 回收沙箱。
- **工作区与 DSH 会话历史跨沙箱持久化（算力壳解耦）**：配置 `platform.sandbox_host_data_root`（WSL Linux 绝对路径，需在 OpenSandbox server `~/.sandbox.toml` 的 `[storage] allowed_host_paths` 白名单中）后，远程沙箱的外部挂载按 **`WorkspaceKey`** 分配目录：渠道会话传 `window_key`（`qq:<ws>:<group>`），映射为确定性安全目录段 `<可读前缀>_<sha256前8位>`，存放在 `<root>/<dirKey>` 并挂载为容器 `/workspace`；同一群窗口即使沙箱空闲过期、平台 Session 重建（换新的 `session_id`），新沙箱仍挂载**同一个宿主工作目录**，已 clone 的代码仓库与下载资料直接复用。未传 `WorkspaceKey` 的普通平台会话按 `session_id` 建目录隔离。此外每个远程沙箱把宿主 `<root>/.dsh-sessions/<dirKey>` 精准挂载到 `/opt/dsh-home/sessions`（DSH sqlite 会话库所在目录），**不覆盖** `/opt/dsh-home/profiles`（保留镜像内 `web` profile 与插件软链接），使新沙箱能 `resume` 回同窗口之前的 DSH 会话历史。并发安全：新沙箱挂载前按 `workspace_key` 加互斥锁，并主动停止/轮询确认同工作区其它会话遗留的 running 沙箱容器已退出后才挂载同一目录。离线 `outbox` 不跨容器持久化。
- **空闲 TTL 与 `pst_` 令牌滑动续期**：沙箱 `sandbox_ttl_seconds` 语义为**空闲超时**而非启动总寿命。`platform_sandbox_instances.expires_at` 记录下次空闲回收时间；新 Run 入队、领取 Run 或收到沙箱执行事件时会触发节流续期（仅当剩余有效期不足 `TTL/2` 时调用 OpenSandbox `RenewExpiration` 并更新台账 `expires_at`）。桥接层 `channelSandboxAlive` 只按 `expires_at` 判断沙箱是否可复用。`pst_` 会话令牌与 MCP 令牌初始有效期为 72h（`SandboxInternalTokenTTL`）；沙箱插件每 1.5s 轮询 `runs/claim` 时，若当前 `pst_` 剩余有效期不足 24h，控制面在 `claim` 响应中附带下发新 `session_token` 与 `token_expires_at`（未领到 Run 也下发），插件用内存 + 容器本地 `/tmp/.harness_session_token`（权限 0600）保存最新令牌，进程重启也不会退回使用启动时的旧过期 env 令牌。
- **改插件后必须重建镜像**：镜像在构建期通过 `dsh plugin add link:/opt/superagent` 把 `plugins/superagent` 装入 `/opt/superagent`，修改插件后必须重跑 `bash deploy/opensandbox-harness/build.sh` 并重启主程序。仓库根已加白名单 `.dockerignore`（只放行 `plugins/superagent` 与 `deploy/opensandbox-harness`），构建上下文从 ~933MB 降到 ~140KB，避免在 `/mnt` 下卡数分钟打包上下文。
- **MCP 隧道 403 排查**：`mcpserver` 的 `StreamableHTTPOptions` 显式设置了 `DisableLocalhostProtection: true`。原因：沙箱经 SSH 反向隧道访问本机 MCP 时，服务端 `localAddr` 是回环 `127.0.0.1`，而请求 `Host` 头是 `172.17.0.1:<port>`，go-sdk 默认的 localhost DNS rebinding 保护会对 `server/discover`/`initialize` 直接返回 `403 Forbidden: invalid Host header`（表现为沙箱 tools 列表里只有本地工具、没有任何 `mcp__good-review__*` 工具，但 `bearerWrap` 的 token 校验已通过）。外层已有强制 Bearer 鉴权（主 token 或渠道绑定 `pst_`），放行非回环 Host 不降低鉴权强度。若沙箱内提示找不到 MCP 工具，按 `docker logs <容器>` 看 `dsh-mcp-client` 报错并检查隧道是否存活。
**管理台内嵌 DSH 聊天工作台（云 Harness 列表 → 一键进入聊天）**：

- **入口与操作**：浏览器打开 `http://127.0.0.1:17090/platform-console/` 登录后，左侧导航「云 Harness」即云 Harness 会话列表。对非终态且已有沙箱实例的会话点击「进入聊天」，即进入内嵌工作台：中间 iframe 直接加载沙箱内 DSH 原生 Web 聊天界面；右上角可「新窗口全屏打开 ↗」；右侧侧栏提供「Shell 终端」（预设 DSH 运行日志、会话记录文件、工作区文件、进程列表 + 自定义 bash 命令 + ↑/↓ 历史命令，最高 45s 超时、128KB 截断保护）与「Run 与事件」（状态与最近 Run/事件轮询、取消 Run）。管理台按平台运维视角设计（可看全部 Harness）；使用方若面向终端用户，应由自己的后端调 `POST /v1/sessions/{id}/dsh-ticket` 代签票据 URL 给终端浏览器打开（终端用户无需管理员 JWT）。
- **反代与鉴权链路**：
  1. 沙箱内 DSH 保持默认监听 `127.0.0.1:3080`（无需改镜像网络配置；注意不要改成只绑容器 eth0 IP，否则 OpenSandbox ingress 代理回连容器回环失败返回 502）。控制面通过 `OpenSandboxProvider.PortEndpoint`（`GetEndpoint(ctx, sandboxID, 3080)`）拿到 OpenSandbox 动态端口代理基址 `http://127.0.0.1:<port>/proxy/3080`（支持 HTTP 与 WebSocket 101，不走容器直连 IP）。
  2. 管理台调 `POST /api/platform/sessions/:id/dsh-ticket`（JWT 鉴权，要求沙箱 running）获得 5 分钟有效 HMAC 票据 URL `/harness-ui/<session_id>/?ticket=...`；浏览器访问后种下 `HttpOnly`、`Path=/harness-ui/<session_id>` 的反代 Cookie（24h），并 `303` 跳到干净 URL 去掉 query 中的 ticket。直接带 `Authorization: Bearer <JWT>` 访问也可通过校验。
  3. 反代（`web/server/platform_dsh_ui.go`）自动从沙箱 `/tmp/harness-dsh.log` 提取启动 token，通过 `GET /?token=...` 换得 DSH `dsh-auth-*` Cookie，**Cookie 统一保存在控制面服务端每 Session 的 Cookie Jar 里**（不向浏览器下发上游 `Set-Cookie`），从而避免多个沙箱共用一个平台域名导致 Cookie 互相覆盖串号。`401` 时自动重换一次 Cookie 重试一次。
  4. 发往 DSH 的请求固定 `Host: 127.0.0.1:3080`（`Origin` 非空时也重写为 `http://127.0.0.1:3080`、删除 `Sec-Fetch-Site`）以通过 DSH `browser-trust` 校验；HTML 响应把 `<base href="./">` 重写为 `<base href="/harness-ui/<session_id>/">`，前端相对静态资源、`/connect`（自动补 token 换 operator Cookie）、`/api/remote.mux` WebSocket 都走同一前缀反代。对上游去掉了 `X-Frame-Options` / `Content-Security-Policy` 以便管理台同源 iframe 嵌入。
  5. **插件合并地址 RawQuery 原样透传**：DSH 前端通过 `/plugins/??@scope/mod/client.js,...&rev=...`（注意是两个 `?`）批量加载插件，绝不能用 `req.URL.Query().Encode()` 重编码（会把 `?` 和逗号编码导致 404，SPA 报 `Failed to load plugins`）。Director 仅在带 `ticket=` 时按原始 `&` 段删除该参数，其余 RawQuery 原样转发。
  6. **长连接超时处理**：`web/server` 的 `http.Server` 配置了 15s `ReadTimeout/WriteTimeout`，反代 handler 入口通过 `http.NewResponseController(c.Writer).SetReadDeadline(time.Time{})` 与 `SetWriteDeadline(time.Time{})` 清除 deadline，并设 `FlushInterval: -1`，保证 WebSocket 与 SSE 不被掐断。
- **会话默认入口与模型环境变量**：OpenSandbox Go SDK 在 `entrypoint` 为空时默认填 `["tail","-f","/dev/null"]`（不会用镜像自带 `CMD`）。因此 `platform/sandbox/opensandbox.go` 对镜像名含 `harness-sandbox` 的会话在未显式传 `entrypoint` 时自动补 `["/usr/local/bin/harness-entrypoint.sh"]`；`Backend.EnvForSession`（`platform/backend`，原 `web/server/platform.go` 的 `envForSession`）默认注入 `HARNESS_HUB_LLM_API_BASE`（`llm.api_base` 若为 `127.0.0.1`/`localhost` 自动改写为 `public_base_url` 的网关主机，沙箱内才能回连本机模型）、`HARNESS_HUB_LLM_MODEL`、`HARNESS_HUB_LLM_API_KEY`（`llm.api_key`）、`HARNESS_HUB_LLM_CONTEXT_WINDOW`、`HARNESS_HUB_LLM_REASONING_EFFORT`。
- **Harness Backend 中间层（`platform/backend`）**：上层（`platform/session`、管理台反代、渠道任务桥接）统一通过 `Backend` 接口 + `Capabilities`（`Exec/WebUI/MultiSession/PullMode`）操作后端，不再判断 `runtime` 字符串。`local` 后端在 `Start` 前经注入的 `LocalHarnessEnsurer`（`harness.Manager.Ensure`）确保本地 DSH 在线；`opensandbox` 后端提供 `WebUI()`（`Port()`=3080、`FetchLaunchToken` 读日志 token），不支持 `WebUI` 的后端反代返回 501。新增后端只需实现 `SandboxProvider`/`Backend` 并 `backend.Register("名字", 静态能力, 构造函数)`，然后在 `platform.runtime` 填该名字（app 启动时校验已注册与能力匹配）。
- **默认工作区与本地模型前置**：沙箱镜像 `entrypoint.sh` 提供 `xdg-user-dir` shim（返回 `HARNESS_DOCUMENTS_DIR` 或 `HARNESS_HUB_SESSION_CWD`，默认 `/workspace`），使 DSH Web 首次打开自动初始化 `/workspace` 默认工作区（首次访问浏览器只需点一次 Preview Notice「Continue」）。**要在聊天界面里真正收到模型回复，必须保证 `llm.api_base` 对应的模型服务已启动**：若用本机 `127.0.0.1:9070` 的本地模型，请先在 Windows 启动该模型服务（NAT 直连方式需防火墙放行 `9070` 端口；用 SSH 隧道方式需保持 `-R 172.17.0.1:9070:127.0.0.1:9070` 存活），否则界面、Shell、日志都正常，但发消息会因模型网关连接失败报错。
- **测试**：单测 `go test ./web/server -run TestPlatformDSHUI -count=1`；真实 OpenSandbox 联调 `OPENSANDBOX_E2E=1 go test ./web/server -run Test真实OpenSandbox沙箱DSH网页代理全链路 -v -count=1`（测试结束自动 `StopSession` 清理沙箱）。
- **WSL2 联调隧道（备选，仅在未放行防火墙时使用）**：除 `web_port`（`public_base_url`）外，沙箱内 MCP 与本地回环 LLM 也需要对应的 SSH 反向隧道（Windows → WSL sshd `GatewayPorts clientspecified`）：
  ```bash
  # 以默认端口为例（web_port=17090、MCP=19100、本地 llama-server=9070）
  ssh -N -T -i C:/Users/xcxia/.ssh/wsl_workbuddy_ed25519 -p 2222 -o ExitOnForwardFailure=yes \
    -R 172.17.0.1:17090:127.0.0.1:17090 \
    -R 172.17.0.1:19100:127.0.0.1:19100 \
    -R 172.17.0.1:9070:127.0.0.1:9070 \
    xcxia@localhost
  ```
- **验证**：单测覆盖 `pst_` 群范围隔离、串行领取与 MCP scope 拦截；真实沙箱全链路测试（独立测试 schema + Mock LLM/Mock OneBot + SSH 隧道，跑通容器内 `download_group_file` 落盘校验 → `search_project_messages` MCP 调用 → 终稿回传 → TTL 内复用同一会话）：
  `OPENSANDBOX_E2E=1 OPENSANDBOX_API_KEY=<key> go test ./app -run TestQQ平台真实OpenSandbox群任务全链路 -v -count=1`

**一键联调验证脚本**：`scripts/verify_opensandbox_harness.py`（纯 Python 标准库）自动完成模板创建 → 会话创建 → LLM Run（写 `/workspace/hello.txt`）→ SSE 实时事件断言（`run.queued/run.started/tool.called/message.delta/run.completed`）→ 会话销毁：

```bash
HARNESS_BASE_URL=http://127.0.0.1:17091/v1 \
HARNESS_TOKEN=<面板JWT或带权限API Key> \
HARNESS_MODEL_BASE=http://172.17.0.1:19070/v1 \
HARNESS_MODEL_NAME=qwen3.5-4B \
HARNESS_MODEL_API_KEY=<模型网关API Key> \
python scripts/verify_opensandbox_harness.py
```

2026-12-25 本机实测记录：控制面跑在 Windows 独立 schema（`web_port=17091`）+ SSH 反向隧道（`172.17.0.1:17091` / `172.17.0.1:19070`）+ Windows 本地 llama-server（`Qwen3.5-4B`）+ WSL2 OpenSandbox 1.3.1。结果：沙箱会话 1.1–1.7s 进入 `ready`；第 1 轮 Run 在 7.8s 内 `completed`（模型真实调用 `bash` 写入 `/workspace/hello.txt`，容器内实测文件为精确 10 字节 `harness-ok`），事件序列 `session.started → run.queued → run.started → tool.called → message.delta → run.completed` 完整入库且 SSE 回放正常；第 2 轮续聊通过 `harness_session_id` 恢复原会话并正确回答原文件内容；`DELETE` 会话后 OpenSandbox 沙箱列表为 0、容器台账均为 `stopped`，无残留容器。

## 关的时候

收到 SIGINT / SIGTERM 后按固定顺序退：取消 ctx（在途 LLM 调用一起取消）→ 关 Web → 关指标 → 关 IM 入口 → 等工作空间里的 goroutine 退完（异步写队列要排空，否则最后几条消息丢）→ 关库 → 关 MCP 子进程 → 冲刷 trace。整体预算 10 秒。

把面板放在 LB / K8s 后面时，配 `runtime.shutdown_delay_sec`（例如 5）：先让 `/readyz` 返回 503，等上层把流量切走，再停监听。代价是每次退出多等这么久，必须小于那 10 秒。

## 备份与重建

备份：`pg_dump -U good_review -h 127.0.0.1 good_review > good_review.sql`（或按需做物理备份/快照）。

重建：停进程，在 PostgreSQL 里执行 `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`（库的 owner），重启后自动建表。建库只支持全新空库，结构版本不一致的库会直接报错并提示重建，不做原地升级（原因见 [ADR-0003](../adr/0003-no-migration-chain.md)）。

旧 SQLite `state.db` 的数据迁移：`go run ./cmd/migrate-sqlite-to-pg -source state.db -config config.yaml -secret secret.yaml`（详见 [domains/state](../domains/state.md)）。

## 排错顺序

| 现象 | 先看 |
| --- | --- |
| 群里 @ 了没反应 | `pipeline_node_backlog` 有没有涨；`im_events_total{result=...}` 是 accepted 还是 ignored |
| 面板打不开 | 日志有没有"Web 管理面板已启动"；`web_port` 是不是 0 |
| 面板能开但接口 401 | 登录用的是 `web_username` + secret 里的 `web_password`；JWT 过期就重新登录 |
| 指标抓不到 | 9100 是不是被占（启动日志会写"指标端点异常退出"）；`metrics_addr` 是不是 off |
| 一直没回复且日志报模型超时 | `llm.breaker_failures` 打开期间调用会被立刻拒绝；`llm_rejected_total` 分 reason 看 |
| 启动报"数据库 … 是旧版结构" | 按上面的"重建"清空目标 schema 后重启 |
| 启动日志报连接 PostgreSQL 失败 / 启动直接退出 | 检查 PostgreSQL 是否启动、`database` 段与 `secret.yaml` 的 `database_password`；连接失败会直接中止启动，不再降级为纯内存 |
| 退出要等十秒 | 有在途生成没结束，或 `drain_timeout_sec`、`shutdown_delay_sec` 配得大 |
