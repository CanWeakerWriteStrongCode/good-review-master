# Super Agent：基于 mindleap harness 子代理的项目群任务 计划 v1

> 状态：Draft
> 日期：2026-12
> 关联：[ADR-0005](../adr/0005-orchestration-layer.md)（编排层）、[domains/workspace](../domains/workspace.md)、[domains/state](../domains/state.md)、[domains/speech](../domains/speech.md)、[plan/brain-build-2026-12-v1](brain-build-2026-12-v1.md)
>
> 实施进度（2026-12-19，阶段 A 后端 + harness 对接 MVP）：
> - [x] A1 八张表（`schemaVersion = 20`）与 `state/` 六个新文件（含测试；修复 `UpsertTaskFromHarness` 默认值覆盖、`ListProjectFiles`/`SearchProjectFiles` 参数绑定两处缺陷）
> - [x] A2 去掉 config 机器人与群白名单/名单；未知账号与群全量接入；`policy` 只保留 `CanUseCommand` / `CanDispatch`
> - [x] A3 `group_settings` 成为唯一事实源：`#启动` / `#关闭` 写 `chat_enabled`；`agent`/`assets`/指令闸门改读 `chat_enabled` / `task_enabled` / `command_admins`
> - [x] A4 `policy.CanDispatch` + 单测；`MapGroup` 同平台同群唯一校验
> - [x] A5 多机器人守卫：peer 机器人发言跳过、`@昵称` 边界与同群禁昵称兜底、主动插话限主号群
> - [x] A6 后端：`/api/projects`（CRUD/归档/群映射）、`/api/group-settings`、`/api/workspace-settings`；前端页面：`pages/group-settings`（机器人与群）与 `pages/projects`（项目），已接入底部导航并内嵌构建
> - [x] A7 群文件：`sync` 解析 `file` 消息段落 `message_files`；`groupfiles` 后台下载 worker（类型/大小/路径穿越/重试/并发/租约恢复）；`config.files` 配置段
> - [x] A8 harness 对接 MVP：
>   - Go：`web/server/harness_internal.go`（`/internal/channel/{health,sessions,session,settings,send}`、`/internal/tasks/{sync,event,get,list}`，Bearer `harness_token`）、`app/harness_bridge.go`（群任务指令投递插件，派活/任务开关/项目映射门控）、`speech/task_bridge.go`（5 条任务指令注册）；启动 harness 时 Go 内嵌 MCP 固定在 `harness.mcp_listen_addr`（默认 `127.0.0.1:19100/mcp`）并提供 `knowledge` 项目文件工具。
>   - 插件：`plugins/superagent`（dsh bundle）；每个 `(workspace_id, group_id)` 一个长期根 Session（`qq-<uuid>`）并回写 `group_settings.harness_session_id`，标题「机器人名 @ 群名」；DSH 侧边栏按项目分组：每个项目对应 `<HARNESS_HUB_SESSION_CWD>/projects/<project_id>` 工作区，工作区标题取项目名（项目改名时自动同步），根会话与派出的子代理会话都挂到该项目 Workspace 下（未关联项目的群按「机器人 @ 群」单独兜底）；自动挂载 web profile 默认 agent preset（实测记录 `agentPreset=standard`）；工具 `send_group_message` / `dispatch_task` / `update_task` / `list_tasks` / `get_task` / `revise_task` / `approve_task` / `cancel_task`；任务工具强制校验所属群防跨群越权；`doc_name` 逐字符匹配；`dispatch_allowed` 派活守卫；HTTP 回环入口校验 `harness_token`。
>   - 启动：`start_harness.bat` → `scripts/start_harness.ps1`：同步 `secret.yaml` 的 `llm_api_key`（`XCX1_API_KEY` / `DEEPSEEK_API_KEY`）、`harness_token`、`mcp_builtin_token`，若 profile 未装插件则 `dsh plugin --profile web add <repo>/plugins/superagent` 后启动 web profile。
>   - 主程序自动拉起（`harness.enabled` + `harness.auto_start`，默认 true）：`harness` 包在 `App.Start` 后台执行——插件源码内嵌兜底（`plugins/embed.go`）→ 首次自动 `dsh plugin add` 进 profile → 生成 `data/harness/runtime.patch.yml`（`@deepseek-ai/dsh-llm-pi-ai/provider` 路由 `good-review` + 覆写 `agent-default-model`，同步项目 `llm.api_base/model_name/reasoning_effort` 与模型窗口（`llm.context_window` → 模型条目 `contextWindow`，`maxTokens` 自动取窗口的 1/4；不写时 DSH 按 1,000,000 窗口 / 128,000 输出处理，本地 32K 模型不会触发压缩且 `max_completion_tokens` 会超过窗口）；API key 只走环境变量 `HARNESS_HUB_LLM_API_KEY` 等）→ 注入 MCP URL/token、回调 token、会话目录、`HARNESS_HUB_AGENT_PRESET`（默认 `minimal`）→ 注入 `DSH_PERMISSION_MODE`（`harness.sandbox_mode` 按平台配置 `windows` / `linux`，Linux 默认 `workspace-write`，Windows 默认 `danger-full-access`——DSH 的 `workspace-write` 在 Windows 上要给工作区写 ACL 完整性标签，需要 `SeSecurityPrivilege`，未提权的主程序拉起 DSH 时 pwsh 等执行工具必报 `SANDBOX_PREPARATION_FAILED`；兼容旧单值写法，旧会话已持久化沙箱模式时插件在恢复/续聊时用 `permissionPresets.setPreset` 切到配置的模式）→ 拉起 `npx --yes @deepseek-ai/dsh@latest --profile web --patch ... --no-open`；已有插件在线则直接复用；主程序退出时不关闭 harness（Windows 用 `CREATE_NEW_PROCESS_GROUP | DETACHED_PROCESS`，Unix 用 `Setsid` 脱离父进程），下次启动继续复用同一实例。
>   - 启动时插件检测与手动更新（2026-12-20 调整）：`plugins.FingerprintDir` 对插件目录所有文件计算 SHA-256 前 16 位作为内容指纹，主程序拉起 harness 时通过 `HARNESS_HUB_PLUGIN_BUILD` 注入；插件 `/channel/health` 返回 `plugin`/`build`。主程序启动时检测到 DSH 在线即直接复用，不再比对插件指纹、不更新 profile、不自动重启（避免打断长期会话与项目工作区亲和性）；只有离线时才按需安装/更新 profile 插件并拉起。更新插件并重启 DSH 改由手动脚本 `restart_harness.bat`（等价 `scripts/start_harness.ps1 -Restart`）完成：先 `POST /channel/shutdown` 请求插件退出，失败则按 `plugin_url` 端口结束进程树（Windows `netstat -ano` + `taskkill /T /F`，Unix `lsof` + `SIGKILL`），再按内容指纹重装插件（新包名 `dsh-good-review-superagent`，同时卸载旧名）并拉起。`ProfilePluginCurrent` 仍校验 profile 依赖、bundles 与 `node_modules/dsh-good-review-superagent` 内容指纹；单测覆盖在线复用最新/旧版实例、profile 内容指纹变化检测、以及 pnpm link 生成的符号链接 / Windows junction 安装目录。
>   - MCP 项目知识校验（`mcpserver/knowledge.go` + `knowledge/service.go`）：调用 `list/search/read_project_file` 必须同时传 `workspace_id + group_id + project_id`，并二选一携带身份——子代理传 `task_id + subagent_id`（`dispatch_task` 预留 `childId` 后写入 `tasks.external_id` 并写进子代理提示词），根会话传 `root_session_id`（`group_settings.harness_session_id`）。Go 对照数据库校验：群到活跃项目映射一致、`project_id` 一致、任务存在且属于该群/项目、`subagent_id == tasks.external_id`（子代理）/ `root_session_id == group_settings.harness_session_id`（根会话），任一不符直接拒绝；`knowledge/service_test.go` 覆盖 11 种场景。
>   - 实测：dsh `0.3.0-rc.4` 能加载插件（`/channel/health` 200）；主程序启动后约 8s 自动拉起并恢复会话映射；真实 `/channel/inbound` 创建根会话，`runtime.patch.yml` 生效（会话记录 `provider=good-review, model=qwen3.8-27b, reasoningEffort=medium`），`minimal` preset 下工具 18 个且模型调用正常完成；主程序退出后插件保持在线、端口不关闭，再次启动直接复用（`Manager.Stop` 仅保留作显式停止入口）。
>   - `#项目查询` 与群回复（2026-12-20）：插件新增 `dispatch_query(question)` 启动一次性只读查询子代理（`tasks.kind=project_query`、`status=querying`，完成时由插件回写 `succeeded/failed` + `result_summary`），根会话收到完成通知后把报告 + 来源用 `send_group_message` 发群（带 `mention_user_id`/`reply_to`）；根会话每轮 `turn/end` 若没调过 `send_group_message`，插件自动把最后一段助手文本发回群兜底；super agent 提示词明确「不亲自跑执行工具，系统类问题派子代理」。
> - [x] 模型侧短 ID 改造（2026-12-20，见 5.8）：`state/shortref.go` 短号解析/反查（`t/a/f/m/u/g/p/w/r` 前缀，兼容纯数字与旧业务键，跨群引用拒绝）；MCP 项目知识参数收敛为单 `scope`（根会话 `r<group_settings.id>`、子代理 `t<tasks.id>`，不新增数据库列、`schemaVersion` 保持 20）、返回字段裁剪（`file_id`/`sender_name`/`msg_id` 等，不下发平台长 ID）；`/internal/tasks/sync` 支持不带 `task_id` 幂等建行返回 `id`、带短号更新；`/internal/channel/settings|sessions` 返回 `root_id/workspace_ref/group_ref/project_ref`；`/internal/channel/send` 支持 `reply_to=m<id>`、`mention=u<id>` 解析；`app/harness_bridge.go` 入站载荷带 `requester_ref/msg_ref` 等短号；插件提示词与工具全部改用短号/`scope`，`dispatch_task`/`dispatch_query` 改为先在 Go 建任务拿短号再起子代理，`send_group_message` 的 `reply_to`/`mention` 默认取本轮上下文，`list_tasks`/`get_task` 返回精简投影。测试：`state/shortref_test.go`、`knowledge/service_test.go`（scope 解析与裁剪/群过滤）、`web/server/harness_internal_test.go`（先建任务幂等、短号更新/404、m/u 短号发群与跨群拒绝、settings 短引用）。
> - [ ] 阶段 B/C/D 未开始（待补：产物上传与飞书 DocPublisher、任务事件对账/重启恢复、`#项目查询` 子代理工具可见性收紧（`dispatch_query` 已按计划实现并回写 `kind=project_query` 任务，只读目前为提示词约束）、`#帮助` 文案更新、super agent 专属 system prompt / 精简 preset）
>
> 存储切换（2026-12-19）：数据库从 SQLite（`state.db`）整体迁到本机 PostgreSQL。
> - `config.yaml` 新增 `database` 段（`host/port/dbname/user/sslmode/schema`），密码在 `secret.yaml` 的 `database_password`（可用 `GOOD_REVIEW_DATABASE_PASSWORD` 覆盖）；`state.Open(config.DatabaseConf)` 使用 `gorm.io/driver/postgres`（pgx），连接池 8 连接。
> - `state/schema.go` 改为 PostgreSQL 方言：`BIGSERIAL` 主键、`BIGINT` 时间戳、`send_ledger.sent/send_ok` 改 `BOOLEAN`，结构版本记在 `schema_meta.version`（20）；群统计触发器改成 plpgsql 函数（先 UPDATE、未命中 INSERT、并发撞唯一键捕获后 UPDATE）；`message_files` 搜索 LIKE 改 ILIKE。
> - `cmd/migrate-sqlite-to-pg`：一次性把旧 `state.db` 的 21 张表导入 PostgreSQL（保留 id、迁移期禁用/恢复触发器、`setval` 重置序列、逐表核对行数）；已执行迁移：21 张表 64 行一致。
> - 测试：`internal/testutil/pg.go` 在 `good_review_test` 库为每个用例建随机 schema 隔离（`search_path`），结束自动 `DROP SCHEMA ... CASCADE`；e2e `prep.mjs` 每轮重建 `e2e` schema。
> - 验证：`go test ./...`、`go vet ./...`、Playwright e2e 17/17 通过；真实启动主程序连接 PostgreSQL，恢复 2 个工作空间 / 5 个群 / 2 个项目，面板读写正常。
>
> 设计调整（2026-12-19）：
> - 群文件存储按「小型网盘」模型：所有群文件按内容寻址（大小 + sha256 同时一致即同一文件，跨群/跨机器人只存一份）落到 `files.root/objects/<sha256 前两位>/<sha256>`，不按项目/群/工作空间分目录；项目通过数据库映射（`project_groups` → `message_files.local_path`）找到文件地址；不再要求先映射项目才下载。
> - harness 读取项目知识改为走平台内嵌 MCP 服务（与 `view_image` 同一个 `/mcp` 端点）；需固定监听地址并解决按项目鉴权（scoped token 或 scope 参数），启动 harness 时同步本地 LLM API key 与 MCP 地址/token。

> 断线与补发（2026-12-19）：
> - DSH 不可达/子代理服务挂掉时，Go 投递任务指令失败统一回群「子 Agent 已经挂掉了，联系管理员处理。」（`speech.ErrSubAgentDown`）；门控/参数错误仍回原错误文案。
> - 项目关闭期间插件把要回调 Go 的写请求（`/internal/channel/send`、`/internal/tasks/sync`、`/internal/tasks/event`、`/internal/channel/session`）按顺序持久化到 `data/harness/superagent-outbox.json`；本地缓存任务快照，离线时 `get_task`/`list_tasks`/`update_task` 仍可使用。项目重启后插件探测 `/internal/channel/health` 恢复，自动按顺序补发队列并刷新会话映射；插件在根会话每轮 `turn/end` 检查本轮是否调用过 `send_group_message`，没调用就自动把最后一段助手文本发回群（模型漏调工具时结论也能回到 QQ）；Go 在线但业务返回 502（如 IM 出站地址未配）的发群消息不入队，补发时 5xx 连续失败 3 次会移到队尾，避免一条持续失败的请求堵住后面的会话映射与任务结果。

## 1. 一句话

一个机器人账号（workspace）在一个群里、且这个群映射到某个项目时，这个群在 mindleap harness 里有一个 **super agent 根会话**：群成员 @ 它并发送 `#新建任务 <自然语言>`，Go 侧把这句话投进该会话；super agent 派一个子代理**先出计划**（子代理可按项目读取该项目所有群的历史聊天与文档，不局限本群），计划里必须写明产物文档名（如 `文档a.md`）；计划发回群里评审、群里提意见时发送 **`#修改任务 <文档名> <意见>`**（文档名同样必须与评审中计划的产物文档名**全匹配**，由 super agent 判定改哪个任务）转给对应子代理反复修改；群里 @ 机器人发送 **`#开始任务 <文档名>`**（如 `#开始任务 文档a.md`）时，由 **super agent 自己判断**参数是否与本群评审中计划声明的产物文档名**全匹配**（逐字符完全一致，不做前缀/模糊/别名匹配），只有全匹配才退出计划模式、正式给同一个子代理下达执行该文档的命令，不匹配则拒绝并保持 `plan_review`；完成后由 harness 自动通知 super agent，super agent 生成汇报发回群里并 @ 当时下命令的人。super agent 与子代理都能读取本项目所有群的历史聊天、已下载到项目本地目录的群内文件，以及代码仓 docs / RAG；子代理执行完成后把文件名严格等于 `doc_name` 的产物发布为飞书云文档，super agent 在终报中只回传云文档链接（同一链接可在本项目多个群复用，查看权限交给飞书文档管理，不直接把产物文件发群）。另外群里 @ 机器人发送 **`#项目查询 <自然语言问题>`** 时，super agent 起一个**只读子代理**读取本项目聊天记录、本地群文件与项目文档/RAG，生成查询报告并连同来源发回群里并 @ 提问者；没有上述任务指令的 @ 仍然走 Go 侧原来的聊天 agent。

## 2. 背景与现状

- 多平台群消息已经按 workspace 归一到 `state.db` 的 `messages`，workspace = 一个机器人账号，数据按 `(workspace_id, group_id)` 分区；同一个群里两个机器人各记各的，不合并。
- 现有 `agent` 节点负责群聊回复：裁判 → 生成（含 MCP 工具循环）→ 排版 → 交付。它解决的是"怎么聊"，不解决"谁该干活、活派给谁、干完怎么回报"。
- 现有内部指令体系（前缀树 + `RunInternalCommand` 唯一副作用入口 + `policy.CanUseCommand` 权限）已经能承接 `#` 指令的匹配、鉴权与回执；`#启动` 这类门控指令也验证了"指令在 `command` 域闸门执行、执行完再交给下游"的路径。
- mindleap harness（DeepSeek Harness 基础上的公司版）原生支持多 agent 协作：
  - `ctx.subagents` + `tool-subagent`：每次调用启动一个受管理的子代理，返回子任务名（如 `agent-1`），**不等待结果**；本地 `spawn`/`fork` 后端给每个子代理一个独立子 Session（聊天窗口），支持独立 preset、模型路由、`maxDepth`（默认 1）。
  - **可继续的子代理**：运行中可用 `send_message` 追加消息，结束后可恢复（resume）继续对话——同一个子代理可以跨"出计划 → 改计划 → 执行"多轮。
  - **完成通知**：子任务结束时运行时自动把最终回答投递回父 agent（前提是父 agent 仍在线）；子代理结束前刚给父发过消息则不再重复通知。
  - **工具按条件开放**：`ctx.tools.register(definition, { when })` 每个模型步骤计算一次条件；插件可按任务阶段控制子代理能看到只读工具还是写/执行工具。
  - 插件可注入 `webServer` 注册 HTTP 路由、用 `ctx.agents.create / resume` 管理根会话、用 `tools/pre-execute` 做守卫、用 `agent/*` / `session/event` 监听生命周期；模型适配器与公司网关已就绪。
  - Agent Teams（持久化共享任务板）存在但 v1 不用。
- 项目资料现状：项目相关文件一般在代码仓的 docs 目录，或公司专门的 RAG 系统（按 `project_id` 查）。群与项目是多对一：一个项目绑多个群（可跨平台、跨机器人账号）。
- 之前讨论过的方向（把 dsh 当群聊控制台；把裁判/生成/排版搬进 harness；Go 侧自写 super agent）不再采用。本方案替代之前所有讨论稿。

## 3. 术语

| 术语 | 定义 |
| --- | --- |
| 项目 | 公司视角的一个业务项目，跨平台、跨机器人账号；有一个稳定 `project_id`；可配置知识来源（本地 docs / RAG）。 |
| 群映射 | `project_groups` 的一行：哪个机器人账号（`workspace_id`）的哪个群（`group_id`）属于哪个项目，以及谁可以派活。 |
| 群配置 | `group_settings` 的一行：一个「机器人 × 群」的 `chat_enabled` / `task_enabled`、`command_admins`，以及该群 super agent 根会话的 `harness_session_id`。 |
| super agent | `(workspace_id, group_id)` 在 `project_groups` 有映射、且 `task_enabled = 1` 时，在 mindleap harness 里的一个**根 Session**（长期存在，按群复用）；负责理解、派活、按文档名全匹配定位任务并转发评审意见、判断 `#开始任务 <文档名>` 是否全匹配并下达执行命令、汇报。 |
| 子机器人 / 子代理 | super agent 通过 harness `subagent` 能力拉起的子代理，一个任务对应一个子代理 = 一个子 Session（聊天窗口）。 |
| 计划模式 | 任务的第一阶段：子代理只有项目只读工具（历史聊天、本地群文件、文档/RAG、看图），产出/修改计划（含产物文档名），不产生副作用；此阶段 super agent 处于计划/评审态，只接受 `#修改任务 <文档名> <意见>` 与全匹配的 `#开始任务 <文档名>`。 |
| 工作模式 | 任务的第二阶段：群里 `#开始任务 <文档名>` 经 super agent 全匹配判定通过后，super agent 退出计划模式，正式给同一个子代理下达执行该文档的命令，子代理开放写/执行工具并写出该文档。 |
| 项目查询 | 群里 `#项目查询 <自然语言问题>` 触发的只读任务（`tasks.kind = project_query`）：super agent 起一个只读子代理读取本项目聊天记录、本地群文件、项目文档/RAG 后返回报告，super agent 把报告和来源发回群里；无计划评审、无产物、不发布云文档。 |
| 产物文档名 | 计划里声明的交付文档名（如 `文档a.md`，存 `tasks.doc_name`）；super agent 以它与 `#修改任务` / `#开始任务` 的文档名参数做全匹配判定，子代理写出的产物文件名也必须与它完全一致。 |
| 产物 / 云文档链接 | 子代理在工作区写出的交付文档（及 super agent 产出的文件）；交由 Go 的 `DocPublisher` 发布为云文档（v1 默认飞书文档），登记在 `task_artifacts`，群里只发 `cloud_url` 链接，不发文件本体。 |
| 群文件 | 群聊消息里平台下发的文件（`file` 消息段，含可选图片/视频）；元数据落 `message_files`，文件本体异步下载到项目本地目录并记录 `local_path`，供 AI 通过项目知识工具读取。 |
| 项目知识 | 按 `project_id` 访问的资料：该项目所有群的历史聊天记录、群内发过并已下载到本地的文件/图片、代码仓 docs、公司 RAG。 |
| 聊天 agent | Go 侧现有 `agent` 域（裁判 → 生成 → 排版），服务普通 @ 聊天，按人格说话，不进 harness。 |
| 任务 | 一条可追溯的记录（Go 侧 `tasks` 表，镜像 harness 的子代理 activation）：谁在哪个群、为什么事、对应哪个子代理会话、计划版本、是否已批准、结果如何、有没有汇报。 |

## 4. 范围

本计划做四件事，按 A → B → C → D 顺序：

- A. 全量接入与落库（去掉 config 里的机器人/群白名单）、管理端的机器人与群配置（`chat_enabled` / `task_enabled` 等）、项目表（含知识来源配置）、群映射表、群级派活权限、多机器人守卫。
- B. mindleap harness 侧插件（`superagent`）+ Go 侧桥接 + 项目知识接口：super agent 根会话、`#新建任务`/`#项目查询`/`#修改任务`/`#开始任务`/`#取消任务` 投递、subagent 计划模式→评审循环→工作模式、由 super agent 判定 `#修改任务 <文档名> <意见>` / `#开始任务 <文档名>` 的文档名全匹配（#修改任务 全匹配才转发修订，#开始任务 全匹配才退出计划模式并给子代理下达正式执行命令）、完成通知与群内汇报、任务台账镜像；`#项目查询` 由 super agent 起只读子代理读取项目知识后生成报告发群；super agent 与子代理均通过只读工具读取项目聊天记录、下载到本地目录的群文件和项目文档；群文件异步下载落盘；子代理产物登记、发布飞书云文档并回传链接。
- C. 硬化：RAG 适配、会话恢复与对账、权限守卫、超时/取消/预算、并发上限、产物发布重试与权限细化（腾讯文档适配可选）、面板任务视图。
- D. （可选）公司项目视图与多平台接入扩展。

明确不做：

- 不做"@机器人 自动判断是不是派活"的意图判定：**只有任务指令（`#新建任务` 等）才进入任务路径**，其他 @ 一律走聊天 agent。
- 不把群聊记录镜像进 harness 的 Session：群里每条消息仍只落 Go 的 `state.db`；子代理要读历史时通过项目知识工具按 `project_id` 查 Go。
- 不把裁判/生成/排版搬进 harness；聊天 agent 保持现状。
- 不合并同一群里多个机器人的聊天记录。
- 不在 Go 侧自写 super agent / 通用 agent 框架：super agent 与子代理都用 mindleap harness 的会话与 subagent 机制。

## 5. 总体方案

### 5.1 角色与落点

```
QQ/其他平台 ──► AstrBot 等接入 ──► good-review（Go）
                                   ├─ sync / command / assets / agent（聊天 agent，原链路）
                                   ├─ state.db（消息、项目、群配置、任务台账、群文件、产物台账、文档索引）
                                   ├─ 群文件下载 worker（file 消息段 → message_files → 项目本地目录）
                                   ├─ 项目知识接口（历史聊天 / 群文件 / 文档 / RAG，按 project 鉴权）
                                   ├─ 云文档发布 DocPublisher（v1：飞书文档；本地产物 → 云文档链接）
                                   └─ 桥接：投递任务指令给 harness；替 harness 发群消息（只发链接）
                                          │
                                          ▼
                          mindleap harness（公司版 dsh）
                          ├─ superagent 插件（新增）
                          │    ├─ HTTP 路由：收 Go 投递的任务指令
                          │    ├─ 根会话管理：(workspace, group) → sessionId
                          │    ├─ super agent 工具：send_group_message(artifact_ids?) / list_tasks / get_task
                          │    │        dispatch_task / dispatch_query / revise_task / approve_task(task_id, doc_name) / cancel_task
                          │    │        项目只读工具（按根会话 workspace×group 限定项目）
                          │    ├─ 守卫：写操作按发起人派活权限放行；项目查询按群映射/只读放行
                          │    ├─ 产物收集：从子代理工作区收集 doc_name 文件，校验文件名/大小/sha256 后交 Go 发布
                          │    └─ 事件监听：subagent 生命周期 → 同步 Go 任务台账
                          ├─ 子代理（每个任务一个，跨计划/工作两阶段复用）
                          │    ├─ 计划模式工具：search_project_messages / get_message_context /
                          │    │        list_project_files / search_project_files / read_project_file /
                          │    │        list_project_docs / search_project_docs / read_project_doc / view_image
                          │    └─ 工作模式工具：计划模式工具 + 文件/终端/浏览器/Office 等（when: phase=executing）
                          ├─ 项目查询子代理（每次 #项目查询 一个，一次性只读；只有计划模式同一套只读工具，无写/执行/发群/产物）
                          └─ 原生能力：agent-loop / subagent(spawn, send_message, resume) / 完成通知 / 模型网关
```

- **super agent 在 harness 里**：每个 `(workspace_id, group_id)` 一个长期根 Session，`group_settings.harness_session_id` 记它的 id；首次任务指令时由插件 `ctx.agents.create` 创建，之后复用，重启 `resume`。
- **子机器人就是子代理**：super agent 用 `dispatch_task` 启动子代理（内部走 `ctx.subagents.startActivation`），一个任务一个子代理；后续 `revise_task` / `approve_task` 通过 `send_message`（或恢复）把消息交给**同一个子代理**，不新建。
- **super agent 与子代理都能读项目知识**：两者都挂同一套只读项目知识工具，范围都由 Go 服务端强制限定——super agent 按根会话 `(workspace_id, group_id)` 查 `project_groups` 得 `project_id`，子代理按 `task_id` 得 `project_id`；模型不能自行传 `project_id`。读取范围包括本项目所有群的历史聊天、群内文件（本地已下载副本）、群内图片、代码仓 docs / RAG。
- **`#项目查询` 用一次性只读子代理**：super agent 调 `dispatch_query(question)` 创建一个 `kind = project_query` 的任务（`status = querying`）并启动只读子代理；子代理只有与计划模式相同的项目只读工具（聊天记录、本地群文件、项目文档/RAG、看图），没有写/终端/产物工具，也不注册 `send_group_message`。子代理返回报告后，由 super agent 汇总并附来源发群、@ 提问者；查询任务不写 `doc_name`、不进入 `plan_review`/`executing`、不发布云文档。
- **群文件落本地**：`sync` 解析消息里的 `file` 消息段写入 `message_files`；后台下载 worker 把文件异步下载到项目数据目录（按 `project/groups/workspace/group/message` 分层并保留原名），记录 `local_path` / `sha256` / 下载状态。聊天记录和文件检索结果直接带 `local_path` 与 `file_id`，AI 通过只读工具（或工作模式下受限于项目目录的读文件能力）读取本地副本。
- **产物发链接不发文件**：子代理执行完成时插件只从隔离工作区收集 `doc_name` 声明的产物，校验文件名与 `tasks.doc_name` 全等后上传登记到 `task_artifacts`；Go 的 `DocPublisher`（v1 默认飞书文档）把产物导入为云文档并设置项目权限，返回 `cloud_url`；终报只发云文档链接（引用原消息并 @ 下令者），同一项目多个群复用同一个链接，查看权限由飞书文档控制，不向群里直接发送产物文件。
- **两阶段由插件按任务阶段控制工具**：子代理在计划模式只能看到项目只读工具；`approve_task` 把任务阶段翻到 `executing`，同一个子代理的下一步开始能看到写/执行工具。
- **全匹配判定由 super agent 负责**：收到 `@机器人 #开始任务 <文档名>` 后，super agent 拿参数与当前评审中任务的 `doc_name` 做全匹配（逐字符完全相等）；只有唯一匹配的 `plan_review` 任务才调用 `approve_task(task_id, doc_name)`，由 super agent 退出计划模式并给同一个子代理下达正式执行该文档的命令；不匹配就拒绝并保持原状态。插件侧 `approve_task` 再校验一次 `doc_name` 与 `tasks.doc_name` 全等，作为防绕过守卫。
- **完成通知由 harness 负责**：子代理每次跑完（计划出来 / 修改完 / 执行完），运行时自动把最终回答投回根会话，唤醒 super agent。
- **Go 仍是接入与事实源**：消息落库、项目/群配置、派活权限、群消息交付、聊天 agent、项目知识接口都在 Go；任务台账是 harness 子代理的镜像。

### 5.2 流程图

```mermaid
flowchart TB
  subgraph 平台
    G1[QQ 群]
    G2[企业微信 / 飞书 / …]
  end

  subgraph 接入
    B[平台接入层<br/>AstrBot 桥接 · 消息归一]
  end

  subgraph Go[good-review（Go，独立服务）]
    SYNC[前置：补名入库<br/>sync]
    CMD[指令闸门 command<br/>#新建任务 / #项目查询 / #修改任务 / #开始任务 / #取消任务]
    ASSET[打标签 assets]
    AG[agent 域 · 聊天 agent<br/>裁判 → 生成 → 排版]
    BRIDGE[harness 桥接<br/>投递指令 · 提供发送/配置接口]
    KB[项目知识接口<br/>历史聊天 · 本地群文件 · 文档 · RAG<br/>按 project 鉴权]
    FILES[群文件存储<br/>file 段 → 本地目录]
    DOC[DocPublisher<br/>产物 → 飞书云文档]
    TASK[(tasks / task_events / task_artifacts<br/>message_files · 计划版本 · 台账镜像)]
    REPORT[交付<br/>引用 · @ · 分句 · 链接 · 发送台账]
  end

  subgraph H[mindleap harness]
    PLUG[superagent 插件<br/>路由 · 根会话 · 工具 · 守卫 · 事件]
    ROOT[super agent 根会话<br/>每 workspace×group 一个]
    SUB[子代理（每任务一个）<br/>计划模式 ⇄ 工作模式<br/>子会话 / 聊天窗口]
  end

  G1 & G2 <--> B
  B --> SYNC --> CMD
  CMD -->|command_pass：普通 @ / 任务指令且已开启| ASSET
  ASSET -->|tagged：普通 @| AG --> REPORT
  ASSET -->|task_tagged：CommandRan ∈ 任务指令| BRIDGE
  ASSET -->|群内 file 消息段| FILES
  FILES --> TASK
  BRIDGE -->|POST /channel/inbound| PLUG
  PLUG --> ROOT
  ROOT -->|dispatch_task / revise_task / approve_task| SUB
  SUB -->|完成通知：计划 / 修订 / 执行结果| ROOT
  SUB -->|产物登记（文件名=doc_name）| DOC
  DOC -->|cloud_url| TASK
  ROOT -->|send_group_message（+artifact_ids）| PLUG
  PLUG -->|POST /qq/send（Go 解析并附带 cloud_url）| BRIDGE
  PLUG <-->|权限 · 任务台账同步 · 产物登记| TASK
  ROOT -->|项目只读工具（根会话→project）| KB
  SUB -->|项目只读工具（task_id→project）| KB
  KB --> TASK
  KB -->|读本地文件| FILES
  BRIDGE --> REPORT
  REPORT --> B
```

### 5.3 一次任务的完整链路

1. **全量接入**：所有机器人账号、所有群推来的消息都照常经过 `sync`（补名、入库）到 `command` 域闸门；不再有群白名单/账号名单，未知账号自动登记 `workspace_profile`，未知群自动进 `groups`。`group_settings` 里没有记录的群按默认 `chat_enabled = 0`、`task_enabled = 0` 处理——只落库，不推给任何 Agent。
2. `command` 域按前缀树匹配内部指令，任务指令都只在**直接 @ 本机器人**时命中（不走昵称兜底）：
   - `#新建任务 <自然语言>`：新建任务（或查询任务）；
   - `#项目查询 <自然语言问题>`：对项目内容提问，由 super agent 起只读子代理读取本项目聊天/群文件/文档后生成报告发群；
   - `#修改任务 <文档名> <意见>`：对评审中的计划提修改意见（如 `#修改任务 文档a.md 把第二步拆细一点`），由 super agent 按文档名**全匹配**定位任务后转发给对应子代理修订；不匹配则拒绝；
   - `#开始任务 <文档名>`：参数是计划声明的产物文档名（如 `#开始任务 文档a.md`），由 super agent 判断必须**全匹配**后才退出计划模式、正式给子代理下达执行该文档的命令；不匹配则拒绝并保持评审状态；
   - `#取消任务 <文档名>`：按文档名全匹配取消对应任务与子代理；不匹配则拒绝。
   未命中任何内部指令的消息：`chat_enabled = 1` 才继续 `command_pass → assets → agent`；为 0 就只留档。
3. 命中任务指令：先校验 `group_settings.task_enabled = 1` 且本群有活跃项目映射；不满足回拒绝回执并 `command_done`。满足则按门控指令放行（`ContinueAfterRun: true`），打上 `CommandRan = <指令>` 并交 `command_pass`，**和普通消息一样先经过 `assets`**。
4. `assets` 对 `chat_enabled = 1` 或 `task_enabled = 1` 的群照常打图片标签，把 `ImageIDs` / `ImageNotes` / `Assets` 写进 `Synced`。同时 `sync`/`assets` 解析群消息里的 `file` 消息段写入 `message_files`（文件名、发送人、消息 ID、来源 URL、平台 file id 等），已映射到项目的群由下载 worker 异步下载到项目本地目录并回填 `local_path` / `sha256` / 状态（未映射群先只记元数据，映射后或首次访问时补拉）。打完后按 `CommandRan` 分流：普通消息交回 `EventTagged` → `agent`；任务指令交回 `EventTaskTagged` → 编排层投给 `harness-bridge` 域。
5. **投递**：桥接把指令组装成 `InboundCommandRequest`（workspace、group、project、发起人 id/昵称、`dispatch_allowed`、指令名、正文、原消息 id、被引用/引用的计划消息 id、群聊窗口、图片标签、当前任务摘要）POST 给插件 `/channel/inbound`；插件确保根会话存在，把请求投进根会话。
6. **super agent 受理**：按任务型 prompt 与工具决定行为。对 `#新建任务 <描述>`：先校验发起人派活权限（工具守卫），调 `dispatch_task(title, brief)` → 插件创建任务（`status = planning`、`plan_version = 0`）并启动子代理（计划模式），同步 Go `tasks` 台账；super agent 调 `send_group_message` 发接单回执（任务号，引用原 `#新建任务` 消息并 @ 发起人）。
7. **子代理做计划（super agent 也可查同样的项目知识）**：子代理在计划模式下只能看到项目只读工具，按 `brief` 去查；super agent 处理任务询问/汇报时也可调用同一套只读工具（范围为根会话映射的项目）：
   - `search_project_messages` / `get_message_context`：读该项目**所有群**的历史聊天（不局限当前群；跨机器人同群消息去重），命中消息若带附件同时返回 `file` 引用与 `local_path`；
   - `list_project_files` / `search_project_files` / `read_project_file`：列出/检索/读取群内文件（文件本体是已下载到项目本地目录的副本，按 `file_id`/`local_path` 读取，服务端校验路径在项目数据根内）；
   - `list_project_docs` / `search_project_docs` / `read_project_doc`：读项目文档（本地 docs 或 RAG，按 `project_id`）；
   - `view_image`：看群里的图片。
   子代理产出计划（目标、步骤、产物、风险、待确认项），作为本轮最终回答。
8. **计划送达**：子代理本轮结束 → harness 完成通知自动投回根会话，唤醒 super agent；super agent 调 `get_task` 确认并把计划（`plan`、`plan_version = 1`、`doc_name` 取计划里声明的产物文档名）通过 `send_group_message` 发到群里，附上"回复 `@机器人 #修改任务 <文档名> <意见>` 提修改，`@机器人 #开始任务 <文档名>` 确认执行"的提示（示例：`#修改任务 文档a.md 把第二步拆细一点`、`#开始任务 文档a.md`）；任务状态转 `plan_review`。**计划里没有写明产物文档名时不算可执行计划**，super agent 先让子代理补全或补发。
9. **评审与修改（文档名全匹配定位任务）**：群成员看计划后，@ 机器人发 `#修改任务 <文档名> <意见>`（如 `#修改任务 文档a.md 把第二步拆细一点`；文档名取 `#修改任务` 后第一个空白前的文本，其余为修改意见）→ Go 桥接只把原文投给 super agent，**不替它匹配** → super agent 在本群 `plan_review` 任务里拿文档名与 `tasks.doc_name` 做**全匹配**判定（与 `#开始任务` 同一套规则，见 7.1：逐字符全等，区分大小写，不做前缀/模糊/别名匹配；若带了任务号或引用计划消息则限定该任务内比较）：
    - **匹配不到、匹配到多条或意见为空**：回拒绝并列出当前评审中计划的精确文档名，**不调 `revise_task`**、不改变任务状态；同名多条时提示引用计划消息或带任务号消歧；`task_events` 记 `revision_rejected`。
    - **唯一全匹配**：校验发起人权限后调 `revise_task(task_id, doc_name, feedback)` → 插件再次校验 `doc_name` 与 `tasks.doc_name` 全等且状态为 `plan_review`，用 `send_message`/恢复把意见交给**同一个子代理** → 子代理仍在计划模式，修订计划后作为最终回答返回 → 完成通知 → super agent 把新版本（`plan_version++`）发群。循环直到群里满意；产物文档名有变化时同步更新 `tasks.doc_name` 并在计划里醒目标出，后续指令以新文档名为准。
10. **正式开工（全匹配判定 → 退出计划模式 → 下达执行命令）**：群成员 @ 机器人发 `#开始任务 <文档名>`（如 `#开始任务 文档a.md`）→ Go 桥接只把指令原文与发起人信息投给 super agent，**不替 super agent 做匹配** → super agent 在本群 `plan_review` 任务里拿参数与 `tasks.doc_name` 做**全匹配**判定（规则见 7.1：取 `#开始任务` 后的文档名参数，去首尾空白后逐字符全等，区分大小写，不做前缀/模糊/别名/路径归一匹配；若带了任务号或引用则限定该任务内匹配）：
    - **匹配不到或匹配到多条**：回拒绝并列出当前评审中计划的精确文档名，**不调 `approve_task`**、不改变任务状态、super agent 保持计划模式、子代理仍只有只读工具；`task_events` 记 `exec_rejected`。
    - **唯一全匹配**：校验发起人权限后调 `approve_task(task_id, doc_name)` → 插件再次校验 `doc_name` 与 `tasks.doc_name` 全等，把任务阶段翻到 `executing`（`tasks.status = executing`，记录 `approved_by` / `approved_at` / `started_at`）→ **super agent 此时退出该任务的计划模式**（停止计划/评审态，不再接受该任务的 `#修改任务`），并给同一个子代理下达**正式执行命令**："计划已批准，正式执行文档 `文档a.md`；写出的产物文件名必须严格等于 `文档a.md`，不得改名、加后缀或另起别名" → 子代理下一步开始看到工作工具（文件、终端、浏览器、Office 等，按项目 preset 配置），开始执行并写出该文档。
    - 执行结束后插件 / super agent 还需核对产物文件名与 `doc_name` 全等，不一致按失败汇报并要求纠正，不能当作成功。
11. **产物发布为飞书云文档**：子代理把 `doc_name` 文件写在自己的隔离工作区；本轮结束前/结束时的产物登记阶段，插件只允许收集工作区内的相对路径产物，校验文件名逐字符全等于 `tasks.doc_name`、大小与类型在限制内、计算 `sha256`，上传 Go `POST /internal/tasks/artifacts`。Go 把文件存入项目产物库、写 `task_artifacts`（`publish_status = pending`），调 `DocPublisher`（v1：飞书文档）把文件导入到项目配置的飞书共享文件夹、按项目策略设置查看权限（如组织内获得链接可查看）并回写 `cloud_doc_id` / `cloud_url` / `publish_status = published`；发布失败记 `failed` 与 `error`，可重试。`task_events` 记 `artifact_published` / `artifact_publish_failed`。
12. **执行完成**：子代理结束 → 完成通知自动投回根会话 → super agent 调 `get_task` / `list_agents` / 产物信息确认状态、摘要、产物与 usage → 生成终报，调 `send_group_message(text, reply_to=原 #新建任务消息, mention=下令者, artifact_ids=[...])` → Go 根据 `artifact_ids` 从 `task_artifacts` 取出已发布且属于本项目的 `cloud_url`，把"汇报文本 + 引用 + @ + 云文档链接"发出并回写 `report_message_id`（幂等）。若云文档发布失败，终报明确说明"文档已生成但飞书云文档发布失败"并保留重试，不把本地路径或文件本体发到群里；失败/取消同样由 super agent 汇报原因。
13. 只有 super agent 的 `send_group_message` 能发群消息；子代理不持有任何群凭证，也不直接发群消息。群内只发云文档链接，不直接发产物文件；同一项目多个群共用同一个 `cloud_url`，后续任意群问起文档位置时可重新发同一链接。
14. **项目查询路径**：群成员 @ 机器人发 `#项目查询 <自然语言问题>` → Go 桥接把问题原文与发起人信息投给 super agent（不预匹配、不自己调知识接口）→ super agent 调 `dispatch_query(question)` 创建 `kind = project_query` 的任务（`status = querying`），启动一个**只读子代理**（任务上下文带 `task_id`，只有项目知识只读工具，不开放工作工具/发群工具/产物上传）→ 子代理检索本项目所有群聊天、本地群文件、项目文档/RAG 后把带来源（群、时间、发送人、message_id/文件名/文档标题/本地路径）的报告作为最终回答返回 → 完成通知 → super agent 调 `send_group_message(text, reply_to=原 #项目查询消息, mention=提问者)` 把报告发群并回写 `report_message_id`，任务转 `succeeded`。查询失败的收尾同样由 super agent 汇报原因；查询任务没有 `doc_name`，不进入 `plan_review`/`executing`，也不发布云文档、不产生 `task_artifacts`。查询子代理与任务子代理隔离，不复用计划模式任务的那个子代理。

编排落点：按 [ADR-0005](../adr/0005-orchestration-layer.md) 新增 `harness-bridge` 域节点（Go 侧），`mount` 一次；`assets` 打完标签后按 `CommandRan` 交回 `EventTagged`（→ `agent`）或 `EventTaskTagged`（→ `harness-bridge`）。`harness-bridge` 只做投递与转发，不做模型调用、不落任务主数据。完成后的汇报不经过 Go 的 pipeline：harness 插件直接调 Go 的 `/qq/send`。

### 5.4 计划模式与工作模式

- **同一个子代理跨两阶段**：任务创建时只起一个子代理；计划、修订、执行都由它完成（`send_message` / 恢复），保证它记得自己写过的计划与群里的修改意见。
- **计划模式（`planning` / `plan_review`）**：只开放项目只读工具（`search_project_messages`、`get_message_context`、`list_project_files`、`search_project_files`、`read_project_file`、`list_project_docs`、`search_project_docs`、`read_project_doc`、`view_image`）；不开放写文件、终端、浏览器操作等会产生副作用的工具。计划模式下的产出只有计划文本。super agent 根会话也挂这套只读工具（范围按根会话映射项目），用于处理任务查询和汇总。
- **项目查询模式（`kind = project_query`，`status = querying`）**：只读子代理从启动到结束都只有上述项目只读工具，永远不会切到工作模式、没有产物与云文档发布；它的最终回答是报告正文（含引用来源），由 super agent 发回群里并 @ 提问者。查询任务不参与 `#修改任务` / `#开始任务` / `#取消任务` 的 `doc_name` 全匹配目标集合。
- **退出计划模式由全匹配触发**：收到 `@机器人 #开始任务 <文档名>` 时，由 super agent 自己把参数与本群 `plan_review` 任务的 `doc_name` 做全匹配；只有唯一全匹配且发起人有权限时，才调用 `approve_task(task_id, doc_name)` 退出该任务的计划模式，并立即给同一个子代理下达"正式执行文档 `<doc_name>`"的命令。不匹配（少字、多字、大小写不同、缺/多扩展名、前缀、别名、多个同名未消歧）一律拒绝，super agent 不退出计划模式、子代理不开放写/执行工具。
- **工作模式（`executing`）**：`approve_task` 之后，插件把任务阶段置为 `executing`，子代理作用域内的写/执行工具通过 `tools.register(def, { when })` 的条件开始可见；项目只读工具继续可用。子代理在工作区写出文件名严格等于 `doc_name` 的产物；执行完成后由插件收集产物、校验文件名与 `doc_name` 全等并交 Go 发布为飞书云文档，super agent 终报只发链接，不代表可以改名交付或直接把文件发群。
- **不直接用 harness 自带的 `/plan` 模式**：dsh 的 plan 模式审批绑定在它的宿主 UI / `exit_plan_mode` 上，而这里的评审与批准发生在 QQ 群里，由 super agent 转发；用插件自己的任务阶段状态机更直接。
- **评审期间普通聊天不受影响**：只有 `@机器人 #修改任务 <文档名> <意见>` / `#开始任务 <文档名>` 等任务指令进入 super agent；群里其他 @ 仍走聊天 agent（`chat_enabled = 1` 时）。

### 5.5 项目知识访问（按 `project_id`，super agent 与子代理共用）

super agent 与子代理都不直接读 Go 的数据库，而是通过插件注册的"项目知识工具"调 Go 的内部接口。**Go 服务端解析调用方范围并强制限定在单个项目内**，模型不能传 `project_id` 越权：

- 子代理（含 `#项目查询` 的只读查询子代理）：请求带 `task_id`，Go 反查 `tasks.project_id`；
- super agent：请求带根会话 `(workspace_id, group_id)`，Go 查 `project_groups` 得 `project_id`。

两类调用共用只读工具集与返回格式，只是鉴权入口不同。

- **历史聊天**：`search_project_messages(query, from?, to?, group?, limit)` 在该项目映射的所有 `(workspace_id, group_id)` 的 `messages` 里检索（关键词 / 后续可接 FTS5 或向量）；`get_message_context(message_id, before, after)` 取上下文。跨机器人同群消息按 `(platform, group_id, 平台消息 ID)` 去重。返回带来源（群、时间、发送人、message_id），供计划/汇报引用；若消息带附件，同时返回附件摘要（`file_id`、`file_name`、`mime`、`size`、`local_path`）。
- **群文件落本地**：`sync` 解析消息里的平台 `file` 消息段（以及图片/可变媒体附件）写入 `message_files`，记录 `workspace_id / group_id / message_id / sender_id / ts / file_name / mime / size / source_url / platform_file_id / sha256 / local_path / status / fetched_at`。已映射到项目的群由后台下载 worker 异步下载，保存到项目数据目录：
  ```text
  <files.root>/objects/<sha256 前两位>/<sha256>
  ```
  存储是平台级的小型网盘对象库：按内容寻址，大小与 sha256 都一致即同一个文件、跨群/跨机器人只存一份；不按项目/群/工作空间分目录，`message_files.local_path` 记录实际地址，项目通过 `project_groups` 关联查询到自己群下的文件。
  保留原文件名与消息映射，内容哈希 `sha256` 用于去重与校验。平台 URL 会过期，因此本地副本是后续 AI 读取和检索的事实源；下载失败按退避重试，`status = failed` 并记 `error`，首次访问时可懒触发补拉。下载大小/超时/并发有上限，只落盘不自动执行。
- **群文件读取**：`list_project_files` / `search_project_files` 列出或检索群文件元数据与 `local_path`；`read_project_file(file_id, mode?)` 读取本地副本（文本类提取正文/返回内容片段，二进制返回元信息与受控本地路径）。AI 也可通过受限只读文件能力直接读 `local_path`，但服务端校验路径必须落在该项目数据根目录内，不能读项目目录之外的任意文件；`view_image` 看群图片。
- **项目文档**：`ProjectKnowledge` 适配层（Go 侧接口 `Search(ctx, projectID, query)` / `Read(ctx, projectID, docID)` / `List(ctx, projectID)`），两个实现按项目配置选择：
  - `local_docs`：读取项目配置的代码仓 docs 目录（如 `docs/`），按文件名 + 正文关键词检索与读取；
  - `rag`：调公司 RAG 接口，按 `project_id` 查询（`base_url`、凭据引用来自项目配置）。
- 项目配置存在 `projects.knowledge`（JSON）：`{"type":"local_docs","path":"D:/repo/docs"}` 或 `{"type":"rag","base_url":"...","credential_ref":"..."}`；文件存储根目录（`files.root`）由全局配置指定；项目与文件的归属只记在数据库里。管理端项目页可编辑。
- v1 先接 `local_docs` + 历史聊天检索 + 群文件本地下载与读取；RAG 适配放在阶段 C（接口先留好）。

### 5.6 harness 侧插件 `superagent` 职责

1. **HTTP 入口** `POST /channel/inbound`：收 Go 投递的任务指令；按 `(workspace_id, group_id)` 查/建/恢复根会话；把请求连同本轮元数据（发起人、权限、任务号/引用消息）投进根会话。
2. **根会话装配**：`setup(agentCtx)` 注册任务型 system prompt（项目、群、规则、工具说明、当前任务摘要）与工具集；`complete: true` 系统提示段 + `includeRuntimeContext: false`；按群/项目隔离。
3. **super agent 工具**（下列 `task_id` / `artifact_ids` / `scope` 均为模型侧短引用，见 5.8；长 ID 只走插件 ↔ Go 内部契约）：
   - `send_group_message(text, reply_to?, mention?, artifact_ids?)`：调 Go `/qq/send`；只允许根会话调用、只能发本群；`reply_to` / `mention` 省略时默认取本轮原消息与发起人；`artifact_ids` 为 `task_artifacts.id` 短号，只允许引用本项目已登记且 `publish_status = published` 的 `task_artifacts`，Go 解析 `cloud_url` 后作为链接发送，不接受模型自造的任意外链。
   - `dispatch_task(title, brief)`：校验派活权限 → `ctx.subagents.startActivation()` 启动子代理（计划模式、项目只读工具、任务上下文 `task_id/project_id`）→ 写 Go `tasks`（`kind = task`、`planning`）。
   - `dispatch_query(question)`：校验问题非空、群已开启任务且映射项目（只读查询默认映射内群成员可发）→ 写 Go `tasks`（`kind = project_query`、`status = querying`、`brief = question`、`doc_name = ''`）→ `ctx.subagents.startActivation()` 启动一次性只读查询子代理（只有项目只读工具，无工作/发群/产物工具）→ 记 `task_events` 的 `query_created`。
   - `revise_task(task_id, doc_name, feedback)`：校验权限与状态（`plan_review`），并**再次校验 `doc_name` 与本任务 `tasks.doc_name` 逐字符全等**（防止绕过 super agent 的全匹配判定）→ `send_message`/恢复把意见交给同一子代理 → 记 `task_events`。
   - `approve_task(task_id, doc_name)`：校验权限与状态（`plan_review`），并**再次校验 `doc_name` 与本任务 `tasks.doc_name` 逐字符全等**（防止模型绕过 super agent 的全匹配判定）→ 阶段翻 `executing`、记 `approved_by/at/started_at` → 向同一子代理下达正式执行命令，明确要求产物文件名全等于 `doc_name`。
   - `cancel_task(task_id, doc_name?)`、`list_tasks`、`get_task`：取消也带 `doc_name` 时校验全等；`get_task` 返回任务摘要、产物列表（含 `cloud_url` / `publish_status`），便于在任意项目群重发已有文档链接。
   - 项目只读工具（与子代理共用同一套：`search_project_messages` / `get_message_context` / `list_project_files` / `search_project_files` / `read_project_file` / `list_project_docs` / `search_project_docs` / `read_project_doc` / `view_image`），范围按根会话 `(workspace_id, group_id)` 映射的项目限定。
   - super agent 的任务型 system prompt 固定写明：收到 `#修改任务 <文档名> <意见>` 或 `#开始任务 <文档名>` 必须自己先做文档名全匹配判断，参数与计划里声明的产物文档名不完全一致时只能拒绝并列出精确文档名，禁止猜测近似文件名、禁止默认改"最近一个任务"、禁止改任务状态、禁止调用 `revise_task` / `approve_task`；`#修改任务` 匹配通过后只转发意见，`#开始任务` 匹配通过后才退出计划模式并下达正式执行命令；收到 `#项目查询 <问题>` 必须调 `dispatch_query(question)` 让只读子代理去读项目，禁止不查资料直接凭上下文回答，报告必须标注信息来源（群/消息/文件/文档）并保留"资料中未找到"的说明；汇报产物时只能引用已登记的飞书云文档链接，禁止把本地文件路径或产物文件本体发群。
4. **子代理工具**：项目知识工具（见 5.5，`when` 条件只对任务子代理与项目查询子代理可见，技术范围按 `task_id` 解析 `project_id`）＋工作工具（`when: phase = executing`，仅普通任务子代理；查询子代理永不开放）。所有子代理都不注册 `send_group_message`，查询子代理也不注册 `revise_task` / `approve_task` 等派活工具与产物上传能力。
5. **产物收集与上传**：子代理工作模式结束前，插件从子代理隔离工作区收集计划声明的产物（只接受工作区相对路径，拒绝路径穿越与工作区外文件），校验文件名与 `tasks.doc_name` 逐字符全等、类型白名单与大小上限、计算 `sha256`；通过插件调 Go `POST /internal/tasks/artifacts` 上传登记并触发 `DocPublisher` 发布，把返回的 `artifact_id` / `publish_status` / `cloud_url` 写入任务同步；文件名不一致或收集失败按任务执行失败处理并上报，不得当作成功产物发群。
6. **权限守卫**：`tools/pre-execute` 对 `dispatch_task` / `revise_task` / `approve_task` / `cancel_task` 校验本轮发起人的 `DispatchAllowed`（来自 Go `/channel/inbound` 或实时查 Go），不满足直接拒绝；`dispatch_query` 校验群已开启任务且映射项目（默认映射内群成员可发只读查询），并按每群/每项目并发与超时限制拒绝超额请求；`send_group_message` 校验目标群绑定与 `artifact_ids` 是否属于本项目；项目知识工具校验调用方范围（根会话/`task_id`）对应的 `project_id`，不允许传参越权。
7. **台账同步**：监听 subagent 生命周期与工具调用，把 `task_id`、`kind`（`task` / `project_query`）、`external_id`（子 Session id）、`subagent_name`、状态、计划版本、`doc_name`、结果摘要、产物（`artifact_id` / `file_name` / `publish_status` / `cloud_url`）、usage 同步到 Go `/internal/tasks/sync`；查询任务结果摘要写报告正文并追加 `query_reported` / `query_failed` 事件；同步失败重试 + 启动对账。

### 5.7 产物发布与群内回传（飞书云文档）

目标：**AI 产出本地文件 → 发布成飞书在线文档 → 群里只发同一个链接**。一个项目多个群共用同一 `cloud_url`，查看权限由飞书文档/共享文件夹管理；v1 不向群里直接发送产物文件本体。

- **产物模型**：新增 `task_artifacts`（详见第 6 节），字段含 `artifact_id / task_id / project_id / doc_name / file_name / mime / size / sha256 / local_path / provider / cloud_doc_id / cloud_url / permission_scope / publish_status / error / created_at / published_at`。文件本体存 Go 管理的项目产物目录，按项目/任务隔离，插件不能把任意外部文件登记为产物。
- **发布时机**：子代理执行完成（`executing` → 结果返回）时由插件收集并上传产物到 Go；Go 收到后立即执行 `DocPublisher.Publish`，同一 `task_id` 同一 `doc_name` 幂等（重跑/重试复用或更新已发布文档，避免重复建文档）。
- **`DocPublisher` 适配层**：Go 侧接口 `Publish(ctx, project, taskID, artifact) -> { provider, docID, url }` 与 `SetPermission(ctx, project, docID, scope) error`；配置按项目选择 provider，**v1 默认并只接 `feishu_docs`**（`tencent_docs` 作为后续可选实现，不写死在任务链路里）。
- **飞书实现流程**（走开放平台服务端 API，应用凭证存 `config/secret.yaml`，文件夹与权限策略存 `projects.publish`）：
  1. 用企业自建应用的 `app_id` / `app_secret` 获取 `tenant_access_token`（服务端无人值守，不依赖个人登录）；
  2. 上传产物文件到云空间素材（如 `drive/v1/medias/upload_all`，指定项目共享文件夹 `folder_token`）；
  3. 调导入任务把 md/txt/docx/html/xlsx 等导入为飞书云文档（`drive/v1/import_tasks`，Markdown 导入为 `docx` 在线文档，文件名取 `doc_name`），轮询导入结果拿到 `document_id` / 文档链接；
  4. 按项目策略设置权限：默认"组织内获得链接的人可查看"（或项目成员可查看/指定协作者），不默认放开互联网公开；具体接口与参数以飞书开放平台文档为准；
  5. 返回稳定 `cloud_url` 与 `cloud_doc_id`，Go 回写 `task_artifacts`、`publish_status = published`，记 `task_events` 的 `artifact_published`；失败记 `artifact_publish_failed`、`publish_status = failed`、`error`。
- **群内回传**：终报由 super agent 调 `send_group_message(text, reply_to=原 #新建任务消息, mention=下令者, artifact_ids=[...])`；Go 交付层校验 `artifact_id` 属于本群映射的项目且已发布，从 `task_artifacts` 取 `cloud_url`，组装"文本 + 引用 + @ + 链接"发出（同一链接可发到本项目任意群）。发布失败时不发本地路径，终报明确说明"文档已生成但飞书云文档发布失败"并提供后续重试；重试成功后补发链接。
- **可追溯**：`tasks.artifacts` 保留摘要镜像（兼容现有同步契约），产物权威数据在 `task_artifacts`；任意群问"文档a.md 在哪"时，super agent 通过 `get_task` / 产物记录取回同一 `cloud_url` 重发。

### 5.8 模型侧短 ID（本地表自增 id）与边界转换（2026-12-20 定）

**原则**：凡是会出现在 super agent / 子代理上下文里、需要模型记住并回传的「记录引用」和「身份」，一律用**本地表自增主键 `id`**（字母前缀 + 数字，2–5 位）；平台 ID（`workspace_id` / `group_id` / 平台 `message_id` / `user_id`）、harness 会话 ID（`qq-<uuid>`、子代理 UUID）、业务键（`project_id` / `t_xxx` / `q_xxx` / `art_xxx`）只留在 Go / 插件内部，不下发给模型。模型返回短 ID 后，由 Go 内部接口与插件在边界处换回真实记录。

理由：长随机串（UUID 36 位、平台 openid / 群号 / 消息 ID 32–100 位、`t_`+16 位十六进制）在提示词与工具入参里反复出现，既稀释注意力，又容易抄错一位导致全等校验/查表失败；自增数字短、稳定、全局唯一，且转换是无状态查表（`WHERE id = ?`），不需要按会话维护内存映射，重启不丢。成员短号 `u<members.id>` 沿用聊天记录给大模型看的既有约定（`state/directory.go` `LookupMemberShortIDs`），不另起一套。

**模型可见的短引用（字母前缀 = 本地表，前缀后即自增 `id`）**

| 模型侧字段 | 形式 | 本地表 | 内部真实值（不下发模型） |
| --- | --- | --- | --- |
| `root_id`（根会话） | `r3` | `group_settings.id` | `group_settings.harness_session_id`（`qq-<uuid>`） |
| `workspace_id` | `w2` | `workspace_profile.id` | `qq_official_bot_1904466648` |
| `group_id` | `g12` | `groups.id` | `3CA27AB8BC74E249B612899C03C23DE7` |
| `project_id` | `p1` | `projects.id` | `proj_feaa5212` |
| 发起人 / `mention` / `requester` | `u45` | `members.id` | 平台 `user_id`（`79EBED44D996F294D8548AA8B0767D4C`） |
| `msg_id` / `reply_to`（消息引用） | `m1024` | `messages.id` | 平台 `message_id`（`ROBOT1.0_...`，数十位） |
| `task_id`（所有任务工具、`list_tasks` 结果） | `t12` | `tasks.id` | `tasks.task_id`（`t_xxx` / `q_xxx`）、`external_id`（子代理 UUID）、`parent_session_id` |
| `artifact_ids` / `get_task` 产物 `id` | `a3` | `task_artifacts.id` | `task_artifacts.artifact_id`（`art_xxx`）、`cloud_doc_id`、`local_path` |
| `file_id`（MCP 项目知识） | `7`（保持现状） | `message_files.id` | 现状已是自增 id，保持纯数字 |
| `scope`（MCP 项目知识的调用方身份） | 根会话 `r3` / 子代理 `t12` | `group_settings.id` / `tasks.id` | 按本地 id 查表得到 `workspace_id` + `group_id` + `project_id` + `harness_session_id` / `external_id` |

- Go 解析时兼容可选前缀与旧业务键（`t12`/`12`/`t_xxx`、`a3`/`art_xxx`、`g12`/平台 `group_id` 等），输出统一为带前缀短号（`file_id` 保持纯数字）。
- 转换 = 查表 + 归属校验：`m<id>` / `u<id>` / `g<id>` 必须在当前群（或本项目映射群）内解析，任务/产物必须属于本群映射的项目，`send_group_message` 的 `artifact_ids` 必须已发布；校验语义与现状一致，只是句柄变短。`members.id`、`messages.id`、`groups.id` 全局唯一，跨群引用也不会串号；@ 某成员时按「当前群 + members.id」反查 `user_id`，查不到（别群成员/不存在）直接拒绝。
- `scope` 也用本地自增短号：根会话传 `r<group_settings.id>`、子代理传任务号 `t<tasks.id>`（必须带前缀区分，裸数字拒绝）。Go 按 `scope` 查表解析出 `workspace_id` / `group_id` / `project_id` 并校验（任务/根会话存在、群仍映射到对应活跃项目、根会话已绑定 `harness_session_id`）；模型不能传 `project_id` / `group_id` / `workspace_id` 等范围参数，项目范围完全由 `scope` 对应的数据库记录决定。
- 内部存储与幂等不变：`tasks.task_id`、`task_artifacts.artifact_id`、`source_message_id` 与全部唯一约束原样保留（台账、对账、outbox、面板、内部 HTTP 契约继续用），短 ID 只是「模型侧句柄」。

**提示词前后对比（真实入站样例）**

改前：

```text
【会话身份】root_session_id=qq-fa717600-6707-4918-b1b2-8228adee420f; workspace_id=qq_official_bot_1904466648; group_id=3CA27AB8BC74E249B612899C03C23DE7; project_id=proj_feaa5212
【群任务指令】command=#项目查询
workspace_id=qq_official_bot_1904466648; group_id=3CA27AB8BC74E249B612899C03C23DE7; project_id=proj_feaa5212; task_enabled=true
发起人：薛定谔的价值（79EBED44D996F294D8548AA8B0767D4C） dispatch_allowed=false
原消息 message_id=ROBOT1.0_JJBgn8piH5BJJdgcYW1CS.2GUB64y326j0k8aMvrMHc0X3Tgi3qSRBD6HiGDQHPVlmSagTZhr10hOUfSUhjS673xU8XFiXgDIsJoL6scHGcNIqrVm3QhC6-bhktADRFg
```

改后：

```text
【会话身份】scope=r3; root_id=r3; workspace_id=w2; group_id=g12; project_id=p1
【群任务指令】command=#项目查询; task_enabled=true
发起人：薛定谔的价值（u45） dispatch_allowed=false
原消息 msg_id=m1024
```

**工具入参与返回值**

- 子代理 prompt：`任务身份：task_id=t12; scope=t12`；`subagent_id`、`workspace_id`、`group_id`、`project_id` 全部由 Go 按 `scope`（任务号）查表反查并校验（任务存在、属于活跃映射群），MCP 工具参数从 6 个长字段收敛为 1 个 `scope`。
- `send_group_message(text, reply_to?, mention?, artifact_ids?)`：`reply_to` 用 `m<id>`（省略时默认引用本轮原消息，插件按 mapping 填平台 `message_id`）；`mention` 用 `u<id>` 或 `"requester"` / `"none"`（省略时默认 `requester`，@ 本轮发起人）；`artifact_ids` 用 `a<id>`。模型不需要抄写任何平台 ID。
- MCP 项目知识：`list_project_files(group=g12)` 的 `group` 过滤参数用 `groups.id` 短号；返回字段裁剪为 `file_id`（纯数字）、`file_name`、`sender_name`、`ts`、`status`、`local_path`，可选 `msg_id`（`m<id>`）；不下发 `workspace_id` / `group_id` / 平台 `message_id` / `sender_id`。
- `list_tasks` / `get_task` 返回精简投影：`{ id: "t12", kind, status, title, doc_name, plan_version, result_summary?, error?, artifacts: [{ id: "a3", doc_name, publish_status, cloud_url }] }`，不含 `task_id` / `external_id` / `parent_session_id` / `source_message_id` / `workspace_id` / `group_id` / `requester_id` / `local_path` / `sha256` / `cloud_doc_id` 等内部或长字段。

**派发顺序调整（短 ID 由 Go 分配）**

短 ID 是 `tasks.id`，必须先在 Go 建行才能拿到，因此 `dispatch_task` / `dispatch_query` 改为「先建任务、再起子代理」：

1. 插件调 Go `POST /internal/tasks/sync`（不带 `task_id`，按 `(workspace_id, group_id, source_message_id)` 幂等建行或返回已有任务）→ 得到 `id`；重复派发/重试拿到同一个 `id`（不再需要 409 冲突分支）。
2. 插件用 `t<id>` 同时作为任务号与 MCP `scope` 组装子代理 prompt 并 `startActivation`（`childId` 仍用内部 UUID，只写入 `tasks.external_id`，不进 prompt）。
3. 插件再调 `/internal/tasks/sync` 回填 `external_id` / `subagent_name` / 状态；起子代理失败则把任务置 `failed`。
4. Go 不可达时拿不到 `id`，`dispatch_task` / `dispatch_query` 直接失败并回群说明（离线队列只保留已有任务的回写，不再离线排队新建任务）。

**改动落点**

- Go：`web/server/harness_internal.go`（任务/产物/发群接口的短 ID 解析与模型视图投影；`/channel/inbound` 附带 `root_id`/`workspace_ref`/`group_ref`/`project_ref`/`requester_ref`/`msg_ref` 短号给插件拼 prompt）、`state/shortref.go`（短号格式化/解析与各表短号反查）、`state/task.go`（`Task.ID` 出参）、`state/group_settings.go`（`GroupSettingsByID`）、`mcpserver/knowledge.go` + `knowledge/service.go`（`scope` 单参数与返回裁剪）。不新增数据库列、`schemaVersion` 保持 20。
- 插件 `plugins/superagent/index.js`：不再自己生成 `t_`/`q_` 任务号，`taskCache` / `activations` / outbox 以数字 id 为键；工具 schema 与提示词全部改用短 ID / `scope`；`send_group_message` 默认填 `reply_to` 与 `mention_user_id`。

## 6. 数据模型

`state/schema.go` 新增八张表（`projects` / `project_groups` / `group_settings` / `workspace_settings` / `tasks` / `task_events` / `message_files` / `task_artifacts`），`schemaVersion` 加一（当前 19 → 20；若 `brain-build` 计划先落地，以当时值为准再 +1，另一份顺延）。不做旧库迁移，按 ADR-0003 删库重建。

```sql
CREATE TABLE IF NOT EXISTS projects (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  project_id  TEXT NOT NULL UNIQUE,               -- 稳定业务键，如 proj_a
  name        TEXT NOT NULL,                      -- 项目名
  description TEXT NOT NULL DEFAULT '',
  status      TEXT NOT NULL DEFAULT 'active',     -- active / archived
  knowledge   TEXT NOT NULL DEFAULT '{}',         -- JSON：项目知识来源（local_docs / rag）
  publish     TEXT NOT NULL DEFAULT '{}',         -- JSON：产物云文档发布配置（provider=feishu_docs、folder_token、permission_scope）
  extra       TEXT NOT NULL DEFAULT '{}',
  created_at  INTEGER NOT NULL,
  updated_at  INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS project_groups (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  project_id      TEXT NOT NULL,                  -- → projects.project_id
  workspace_id    TEXT NOT NULL,                  -- 哪个机器人账号
  group_id        TEXT NOT NULL,                  -- 哪个群（会话 ID）
  dispatch_admins TEXT NOT NULL DEFAULT '[]',     -- JSON 数组：允许派活/修改/批准/取消的 user_id
  created_at      INTEGER NOT NULL,
  updated_at      INTEGER NOT NULL,
  UNIQUE (workspace_id, group_id)                 -- 一个机器人账号在一个群里只有一行
);
CREATE INDEX IF NOT EXISTS idx_project_groups_project ON project_groups (project_id);

-- 一个「机器人 × 群」的配置：两个推送开关 + 管理指令管理员 + super agent 根会话
CREATE TABLE IF NOT EXISTS group_settings (
  id                  INTEGER PRIMARY KEY AUTOINCREMENT,
  workspace_id        TEXT NOT NULL,
  group_id            TEXT NOT NULL,
  chat_enabled        INTEGER NOT NULL DEFAULT 0, -- 1 = 推送到普通聊天 Agent
  task_enabled        INTEGER NOT NULL DEFAULT 0, -- 1 = 推送到任务 Agent（允许任务指令）
  command_admins      TEXT NOT NULL DEFAULT '[]', -- JSON 数组：管理指令管理员（原 bot.command_admins）
  harness_session_id  TEXT NOT NULL DEFAULT '',   -- super agent 在 harness 的根会话 id（模型侧根会话号 = r<id>）
  created_at          INTEGER NOT NULL,
  updated_at          INTEGER NOT NULL,
  UNIQUE (workspace_id, group_id)
);

-- 一个机器人账号的配置（原 record_only_accounts 等）
CREATE TABLE IF NOT EXISTS workspace_settings (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  workspace_id TEXT NOT NULL UNIQUE,
  record_only  INTEGER NOT NULL DEFAULT 0,        -- 1 = 只记录不回复（原 record_only_accounts）
  created_at   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS tasks (
  id                 INTEGER PRIMARY KEY AUTOINCREMENT,
  task_id            TEXT NOT NULL UNIQUE,        -- 业务键，如 t_xxx
  kind               TEXT NOT NULL DEFAULT 'task', -- task（交付文档任务）/ project_query（#项目查询 只读查询）
  project_id         TEXT NOT NULL,
  workspace_id       TEXT NOT NULL,
  group_id           TEXT NOT NULL,
  source_message_id  TEXT NOT NULL,               -- 触发任务的平台消息 ID（#新建任务 / #项目查询 那条）
  requester_id       TEXT NOT NULL,
  requester_name     TEXT NOT NULL DEFAULT '',
  title              TEXT NOT NULL DEFAULT '',
  brief              TEXT NOT NULL,               -- 任务描述；project_query 时为查询问题
  status             TEXT NOT NULL DEFAULT 'planning', -- task: planning/plan_review/executing/succeeded/failed/cancelled；project_query: querying/succeeded/failed/cancelled
  plan               TEXT NOT NULL DEFAULT '',    -- 最新计划正文
  plan_version       INTEGER NOT NULL DEFAULT 0,  -- 计划版本：每修订一次 +1
  doc_name           TEXT NOT NULL DEFAULT '',    -- 计划声明的产物文档名（如 文档a.md），#开始任务 全匹配的唯一依据
  approved_by        TEXT NOT NULL DEFAULT '',    -- 批准 #开始任务 <文档名> 的人
  approved_at        INTEGER NOT NULL DEFAULT 0,
  parent_session_id  TEXT NOT NULL DEFAULT '',    -- super agent 根会话 id（harness）
  external_id        TEXT NOT NULL DEFAULT '',    -- 子代理子会话 id（harness，聊天窗口）
  subagent_name      TEXT NOT NULL DEFAULT '',    -- harness 子任务名，如 agent-1
  result_summary     TEXT NOT NULL DEFAULT '',
  artifacts          TEXT NOT NULL DEFAULT '[]',
  error              TEXT NOT NULL DEFAULT '',
  usage              TEXT NOT NULL DEFAULT '{}',
  receipt_message_id TEXT NOT NULL DEFAULT '',    -- 接单回执消息 ID（可选记录）
  report_message_id  TEXT NOT NULL DEFAULT '',    -- 终报发出的消息 ID；非空即已汇报
  created_at         INTEGER NOT NULL,
  started_at         INTEGER NOT NULL DEFAULT 0,  -- 批准开始执行的时间
  ended_at           INTEGER NOT NULL DEFAULT 0,
  updated_at         INTEGER NOT NULL,
  UNIQUE (workspace_id, group_id, source_message_id)
);
CREATE INDEX IF NOT EXISTS idx_tasks_project ON tasks (project_id, status);

CREATE TABLE IF NOT EXISTS task_events (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  task_id    TEXT NOT NULL,
  kind       TEXT NOT NULL,                       -- created/planning/plan_ready/plan_posted/revision_requested/
                                                  -- plan_revised/revision_rejected/exec_rejected/approved/executing/
                                                  -- query_created/query_reported/query_failed/
                                                  -- artifact_published/artifact_publish_failed/succeeded/failed/cancelled/reported
  detail     TEXT NOT NULL DEFAULT '{}',
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_task_events_task ON task_events (task_id, id);

-- 群内文件元数据：file 消息段入站即记录，后台下载到项目本地目录后回填 local_path/sha256/status
CREATE TABLE IF NOT EXISTS message_files (
  id               INTEGER PRIMARY KEY AUTOINCREMENT,
  workspace_id     TEXT NOT NULL,
  group_id         TEXT NOT NULL,
  message_id       TEXT NOT NULL,                 -- 来源平台消息 ID
  file_index       INTEGER NOT NULL DEFAULT 0,    -- 同一条消息内多个附件的序号
  sender_id        TEXT NOT NULL DEFAULT '',
  sender_name      TEXT NOT NULL DEFAULT '',
  ts               INTEGER NOT NULL DEFAULT 0,
  file_name        TEXT NOT NULL DEFAULT '',
  mime             TEXT NOT NULL DEFAULT '',
  size             INTEGER NOT NULL DEFAULT 0,
  source_url       TEXT NOT NULL DEFAULT '',      -- 平台下发 URL，可能过期，只用于首次下载
  platform_file_id TEXT NOT NULL DEFAULT '',
  sha256           TEXT NOT NULL DEFAULT '',
  local_path       TEXT NOT NULL DEFAULT '',      -- 项目数据目录下的本地副本路径
  status           TEXT NOT NULL DEFAULT 'pending', -- pending/downloading/downloaded/failed
  error            TEXT NOT NULL DEFAULT '',
  fetched_at       INTEGER NOT NULL DEFAULT 0,
  created_at       INTEGER NOT NULL,
  updated_at       INTEGER NOT NULL,
  UNIQUE (workspace_id, group_id, message_id, file_index)
);
CREATE INDEX IF NOT EXISTS idx_message_files_group ON message_files (workspace_id, group_id, ts);
CREATE INDEX IF NOT EXISTS idx_message_files_sha ON message_files (sha256);

-- 任务产物与云文档链接（权威记录；tasks.artifacts 仅保留摘要镜像）
CREATE TABLE IF NOT EXISTS task_artifacts (
  id               INTEGER PRIMARY KEY AUTOINCREMENT,
  artifact_id      TEXT NOT NULL UNIQUE,          -- 业务键，如 art_xxx
  task_id          TEXT NOT NULL,
  project_id       TEXT NOT NULL,
  doc_name         TEXT NOT NULL,                 -- 必须与 tasks.doc_name 逐字符全等
  file_name        TEXT NOT NULL,
  mime             TEXT NOT NULL DEFAULT '',
  size             INTEGER NOT NULL DEFAULT 0,
  sha256           TEXT NOT NULL DEFAULT '',
  local_path       TEXT NOT NULL,                 -- Go 产物库中的文件路径（不暴露给群）
  provider         TEXT NOT NULL DEFAULT 'feishu_docs', -- feishu_docs / tencent_docs（后续）
  cloud_doc_id     TEXT NOT NULL DEFAULT '',
  cloud_url        TEXT NOT NULL DEFAULT '',
  permission_scope TEXT NOT NULL DEFAULT '',      -- 如 tenant_readable / project_members
  publish_status   TEXT NOT NULL DEFAULT 'pending', -- pending/published/failed
  error            TEXT NOT NULL DEFAULT '',
  created_at       INTEGER NOT NULL,
  published_at     INTEGER NOT NULL DEFAULT 0,
  updated_at       INTEGER NOT NULL,
  UNIQUE (task_id, doc_name)
);
CREATE INDEX IF NOT EXISTS idx_task_artifacts_task ON task_artifacts (task_id);
CREATE INDEX IF NOT EXISTS idx_task_artifacts_project ON task_artifacts (project_id);
```

说明：

- `projects` 是公司级表，不带 `workspace_id`；`knowledge` 存知识来源配置（`local_docs` / `rag`），`publish` 存产物云文档发布配置（`provider: feishu_docs`、`folder_token`、`permission_scope`），管理端项目页可编辑。
- `project_groups` 一行 = 一个 super agent 实例的归属与权限：哪个机器人、在哪个群、服务哪个项目、谁能派活/修改/批准。`dispatch_admins` 与 `command_admins` 是两套名单，不合并。
- `group_settings` 一行 = 一个「机器人 × 群」的开关、管理员与根会话映射：默认 `0 / 0 / [] / ''`——新群只留档，管理端显式打开才会被 Agent 处理；模型侧根会话号 `r<group_settings.id>` 也直接来自这张表（见 5.8）。
- `tasks` 是 harness 子代理的**台账镜像**（事实源在 harness 的会话/子代理目录）：`kind` 区分交付文档任务（`task`）与只读项目查询（`project_query`）；`status` 增加计划阶段与查询阶段 `querying`；`plan` / `plan_version` 记录最新计划；`doc_name` 记录计划声明的产物文档名，供 super agent 做 `#开始任务 <文档名>` 的全匹配判定（为空时任务不可执行；`project_query` 恒为空且不参与文档名匹配）；`approved_by/at` 记录谁在什么时候以哪个文档名批准执行；`parent_session_id` 指向根会话，`external_id` 指向子代理子会话；`result_summary` 记录终报或查询报告摘要；`report_message_id` 非空表示终报/查询报告已发；`id` 是模型侧任务号（所有任务工具与提示词里的 `task_id` 都是它，子代理调 MCP 的 `scope` 也用它），`task_id` 业务键与 `external_id` 不下发模型；`artifacts` 只保留 `artifact_id/file_name/cloud_url/publish_status` 摘要镜像，权威数据在 `task_artifacts`。
- `message_files` 记录群内文件附件元数据与本地副本状态：入站先写 `pending`，下载 worker 写 `local_path` / `sha256` 并置 `downloaded`；`Unique(workspace_id, group_id, message_id, file_index)` 幂等。下载路径在 `files.root` 下按 `objects / sha256 前两位 / sha256` 内容寻址（不按项目/群/工作空间分目录），同内容（大小+sha256）只存一份；读取时服务端校验路径必须落在存储根目录内。
- `task_artifacts` 记录任务产物与云文档发布结果：`artifact_id` 业务键、`doc_name` 必须与 `tasks.doc_name` 全等、`publish_status` 为 `pending/published/failed`、`cloud_url` 是群里唯一对外可见的产物地址；`provider` 默认 `feishu_docs`，云端创建失败可重试并保留 `error`。
- `task_events` 覆盖计划/修订（含拒绝）/执行拒绝/批准/执行/项目查询/汇报全过程（`revision_rejected` / `exec_rejected` 记录 `#修改任务` / `#开始任务` 文档名不匹配或无法唯一消歧的拒绝；`query_created` / `query_reported` / `query_failed` 记录 `#项目查询` 的生命周期），供面板与审计回放。
- `workspace_settings` 一行 = 一个机器人账号的配置：`record_only`（原 `bot.record_only_accounts`）。
- 原 `config.yaml` 的 `bot.allow_groups` / `bot.allow_workspace_accounts` 删除：所有账号、所有群都接收落库，是否推给 Agent 由 `group_settings` 决定。
- 新增 `state/project.go`（`EnsureProject` / `ArchiveProject` / `MapGroup` / `UnmapGroup` / `ProjectOfGroup` / `ListProjectGroups`）、`state/group_settings.go`（`EnsureGroupSettings` / `GroupSettingsOf` / `SetGroupAgentSwitch` / `SetGroupCommandAdmins` / `SetHarnessSession` / `ListGroupSettings`）、`state/workspace_settings.go`（`RecordOnly` / `SetRecordOnly`）、`state/task.go`（`UpsertTaskFromHarness` / `SetPlan` / `ApproveTask` / `FinishTask` / `MarkReported` / `ListRunningTasks` / `ListTasks`）、`state/message_files.go`（`UpsertMessageFile` / `MarkFileDownloaded` / `MarkFileFailed` / `ListProjectFiles` / `SearchProjectFiles` / `FileByID`）与 `state/task_artifacts.go`（`UpsertArtifact` / `MarkArtifactPublished` / `MarkArtifactPublishFailed` / `ListTaskArtifacts` / `ArtifactsByIDs`），写入沿用"先 UPDATE 再 INSERT"。
- 短 ID 转换（见 5.8）：模型侧任务号 = `tasks.id`、产物号 = `task_artifacts.id`、文件号 = `message_files.id`、消息号 = `messages.id`、根会话号 = `group_settings.id`；不新增列，`schemaVersion` 保持 20。

## 7. 指令与权限

### 7.1 任务指令

| 指令 | 作用 | 谁可以用 |
| --- | --- | --- |
| `#新建任务 <自然语言>` | 新建任务（进入计划阶段）；不带正文/查询类请求走 `list_tasks` 回答 | 映射内群成员可发；新建任务需 `dispatch_admins`（工具守卫校验） |
| `#项目查询 <自然语言问题>` | 对项目内容提问：super agent 调 `dispatch_query(question)` 起只读子代理读取项目聊天/本地群文件/项目文档/RAG，生成带来源的报告发群并 @ 提问者；无 `doc_name`、无产物 | 映射内群成员可发（只读查询，受 `task_enabled=1`、映射、并发/超时限制） |
| `#修改任务 <文档名> <意见>` | 对评审中的计划提修改意见：**必须带文档名**，由 super agent 用文档名与 `plan_review` 任务的 `doc_name` **全匹配**定位任务，再转给同一个子代理修订；不匹配/多条未消歧则拒绝 | `dispatch_admins` |
| `#开始任务 <文档名>` | 批准当前计划并正式开工：**必须带文档名**，由 super agent 判断与评审中任务的 `doc_name` **全匹配**后退出计划模式、给同一子代理下达执行该文档的命令；不匹配则拒绝并保持评审 | `dispatch_admins` |
| `#取消任务 <文档名>` | 按文档名全匹配定位并取消对应任务与子代理 | `dispatch_admins` |

- 指令名固定：路由到 super agent 的 5 条指令名**写死**为 `#新建任务` / `#项目查询` / `#修改任务` / `#开始任务` / `#取消任务`，不设别名、简称或兼容旧名（不使用 `#任务` / `#修改` / `#执行` / `#取消`）。
- 注册位置：`speech/internal_cmd.go` 的 `registerInternalCommands`，`Category: "internal"`、`ContinueAfterRun: true`（门控型：执行完继续到 `assets`，由 `assets` 按 `CommandRan` 分流到 `harness-bridge` 域，而不是 `agent`）。
- 匹配：沿用 `matchInternal`——必须直接 @ 本机器人（`MentionsBot` / `AdapterAtMe`，同群多机器人时禁用昵称兜底）；`extra` 是指令后的正文。
- 目标任务绑定：**不再用"本群最近一个 `plan_review` 任务"兜底**（多任务并存时容易改错/执行错任务）。`#修改任务` / `#开始任务` / `#取消任务` 一律由 super agent 用文档名全匹配定位任务；如果指令里显式带了任务号（`t_xxx`）或引用了某条计划消息，则把候选限定在该任务内再比较。没有匹配或无法唯一确定时 super agent 拒绝并反问，不猜。`#项目查询` 创建的是 `kind = project_query`、`doc_name = ''` 的只读查询任务，不参与上述三条指令的文档名匹配，也不会被 `#修改任务` / `#开始任务` / `#取消任务` 选中。
- **文档名全匹配规则（由 super agent 判定，适用于 `#修改任务` / `#开始任务` / `#取消任务`）**：
  - 文档名参数：`#开始任务` / `#取消任务` 取指令之后的整段正文并去首尾空白，不能夹带其他文字（如 `#开始任务 文档a.md 尽快` 视为不匹配）；`#修改任务` 取指令后第一个空白前的文本作为文档名，剩余正文去首尾空白作为修改意见（如 `#修改任务 文档a.md 把第二步拆细一点`），意见为空视为不匹配。
  - 与本群目标任务的 `tasks.doc_name` **逐字符全等**才算全匹配：长度、大小写、扩展名、路径分隔符都必须一致；不做前缀/子串匹配（`#开始任务 文档a` / `#修改任务 文档a ...` ≠ `文档a.md`），不做大小写归一（`文档A.md` ≠ `文档a.md`），不做别名/通配/模糊匹配，不自动补 `.md`，不做路径归一。
  - 候选范围限定在本群状态为 `plan_review` 且 `doc_name != ''` 的任务；如果指令带了任务号（`t_xxx`）或引用了某条计划消息，则限定在该任务内比较。**唯一全匹配**才可操作；0 条匹配拒绝；多条同名匹配拒绝并提示引用计划消息或带任务号消歧。
  - Go 桥接只把指令原文和发起人信息投给 super agent，不替它匹配；super agent 判定通过后调用 `revise_task(task_id, doc_name, feedback)` 或 `approve_task(task_id, doc_name)`，插件侧再校验一次 `doc_name` 与 `tasks.doc_name` 全等。拒绝时回消息列出本群当前 `plan_review` 任务的精确 `doc_name`，记录 `revision_rejected` / `exec_rejected`，不改变任务状态。
  - **不提供省略文档名的快捷命令**，任何开工都必须经过 `#开始任务 <文档名>` 的全匹配判定。
- 前置校验在 `command` 域完成：`group_settings.task_enabled != 1` → 回"本群未开启任务功能"；无活跃项目映射 → 回"本群还没有关联项目，无法处理任务"；任一不满足 `command_done` 结束，不进 `assets`、不投 harness。
- 前置打标签与附件入库：`assets` 在 `chat_enabled = 1` 或 `task_enabled = 1` 时照常打图片标签，同时把消息里的 `file` 消息段写入 `message_files` 并触发项目群文件异步下载，结果随 `Synced` 交给 `harness-bridge`。

### 7.2 权限：两层

**第一层：能不能进任务路径**——`command` 域判定：`group_settings.task_enabled = 1` 且本群有活跃项目映射。映射内群成员都可以发 `#新建任务` 查询（`list_tasks` / `get_task` 只读），这样客户可以问"现在有几个任务在执行""计划到哪版了"；自己也可以发 `#项目查询 <问题>`，由只读子代理查阅项目后回复（不需要 `dispatch_admins`，但受每群/每项目并发、超时与预算限制）。

**第二层：能不能派活/修改/批准/取消**——写操作在**工具执行时**校验，不靠模型自觉：

- 插件侧 `tools/pre-execute` 守卫：对 `dispatch_task` / `revise_task` / `approve_task` / `cancel_task` 检查本轮请求发起人的 `DispatchAllowed`（来自 Go `/channel/inbound` 的 `dispatch_admins` 判定或实时查 Go），不满足直接拒绝；模型不能伪造身份。`revise_task` / `approve_task` / `cancel_task` 同时校验传入的 `doc_name` 与任务 `tasks.doc_name` 全等。
- `list_tasks` / `get_task`：只读，映射内群成员均可用；默认只返回本群/本项目的任务摘要（不暴露其他项目）。
- `send_group_message`：只允许根会话调用、只能发到本根会话绑定的群；Go `/qq/send` 再次校验 token 与 `(workspace_id, group_id)` 归属，并走发送台账；带 `artifact_ids` 时只允许本项目 `task_artifacts` 中 `publish_status = published` 的云文档链接，由 Go 解析 `cloud_url`，拒绝模型自带任意外链或本地路径。
- 项目知识读取权限：子代理按 `task_id` 反查 `project_id`，super agent 按根会话 `(workspace_id, group_id)` 查 `project_groups` 得 `project_id`，两者都只能读本项目映射群的消息与群文件、以及项目文档源；模型不能传 `project_id`；`read_project_file` 及本地路径读取校验路径必须位于该项目数据根目录内，阻止路径穿越与读取项目外文件。
- 子代理看不到 `send_group_message` 与派活工具；项目查询子代理同样只读、看不到工作工具/发群工具/产物上传，报告由 super agent 发群；子代理产物只能由插件收集并校验文件名/大小/`sha256` 后登记，不能上传工作区外的任意文件，也不能自行指定 `cloud_url`。
- 云文档发布使用 Go 侧服务端飞书应用凭证（存 `config/secret.yaml`），不下发给 harness 或模型；产物发布到项目配置的共享文件夹，权限范围由项目配置决定（默认组织内获得链接可查看）。
- `policy.CanDispatch(admins []string, userID string) bool`：Go 侧纯函数，精确匹配，支持 `"*"`，**fail-closed**；私聊不放行。

管理指令（`#启动`、`#切换人格` 等）的管理员判定同步迁移：`policy.CanUseCommand` 不再读 `cfg.CommandAdmins`，改为读 `group_settings.command_admins`（由 workspace 注入查询函数）；`#帮助` 与私聊仍不受限。

### 7.3 一个群里的第二个机器人

各 workspace 照旧各记各的聊天记录，不合并；要守的是"别互相触发、别重复派活"：

- **同一物理群只允许一个 super agent**：`MapGroup` 时按 `workspace_profile.platform` + `group_id` 查重，若同平台同群已有别的 `workspace_id` 映射，拒绝并报错。另一个机器人留在群里照常聊天，但不做 super agent。
- **机器人发言不作触发源**：`workspace.Manager` 启动时预加载各 workspace 的 `self_user_id`（`workspace_profile.self_user_id`），组成同平台 peer 集合；`IsAddressed` 与 `proactiveEligible` 遇到 sender ∈ peer 集合直接跳过。消息仍照常入库、进聊天记录。
- **昵称兜底要求边界**：`IsAddressed` 的 `@昵称` 匹配改为要求昵称后是空白、括号、标点或结尾，避免"@好评大师2"命中"好评大师"；同一个群存在第二个机器人时直接禁用昵称兜底，只认标准 mention。
- **主动插话只在主号开**：`proactive_enabled` 是全局配置，实际只在 `chat_enabled = 1` 且是 super agent 所在 workspace 的群生效。

### 7.4 配置迁移：从 config.yaml 到管理端

`config.yaml` 里与「哪些机器人、哪些群、谁说了算」有关的配置全部删掉，改由 `state.db` + 管理端维护：

| 原 config.yaml | 新位置 | 行为变化 |
| --- | --- | --- |
| `bot.allow_groups` | 删除，由 `group_settings.chat_enabled` / `task_enabled` 取代 | 所有群消息一律接收落库；新群两个开关默认 0（只留档），管理端开启后才推给 Agent |
| `bot.allow_workspace_accounts` | 删除 | 任何推送事件的机器人账号自动登记 `workspace_profile`，不再预先开白名单 |
| `bot.record_only_accounts` | `workspace_settings.record_only` | 管理端按机器人开关；只记录不回复的语义不变（被 @ 仍回固定话术） |
| `bot.command_admins` | `group_settings.command_admins` | 管理端按「机器人 × 群」维护；`#帮助` 与私聊仍不受限 |
| `bot.agent_default_enabled` + 群内 `#启动` / `#关闭` | `group_settings.chat_enabled` | 唯一事实源是 `group_settings`；`#启动` / `#关闭` 保留则改写同一字段（仍受 `command_admins` 限制），管理端也可直接开关 |

仍留在 `config.yaml` 的：`im.api_base` / `im.accounts`（连接与出站地址）、`bot.proactive_*`（全局主动插话参数）、`runtime` / `llm` / `mcp` / `assets` / `pipeline` / `web` 等运行参数；密钥仍在 `secret.yaml`。

管理端页面「机器人与群」的数据来源：第一层列出 `workspace_profile` 的所有机器人账号；第二层列出该账号在 `groups` 里的所有群；每一行后面挂：`chat_enabled` 开关、`task_enabled` 开关、`command_admins` 维护、所属项目（来自 `project_groups`，可加入/移出项目并维护 `dispatch_admins`），以及该群 super agent 根会话 id 与状态（只读）。「项目」页维护项目 CRUD、归档、`knowledge` 配置（本地 docs 路径 / RAG 地址）。

## 8. 任务生命周期与汇报

```text
#新建任务 ──► planning（子代理计划模式：读项目历史/本地群文件/文档，出计划）
             │  完成通知 → super agent 发计划到群
             ▼
         plan_review ◄── #修改任务 <文档名> <意见>（super agent 按 doc_name 全匹配定位任务）
             │              └── 不匹配/多条未消歧 → 拒绝，保持 plan_review（revision_rejected）
             │              └── 唯一全匹配 → 同一子代理修订 ──► plan_version++（doc_name 变化则同步更新）
             │  完成通知 → super agent 发新版本计划到群
             │
             │ #开始任务 <文档名>（有权限的人 @机器人；super agent 判定与 doc_name 全匹配）
             │   ├── 不匹配 → 拒绝 + 列出精确 doc_name，保持 plan_review（exec_rejected）
             │   └── 唯一全匹配 → super agent 退出计划模式，正式下达执行命令
             ▼
         executing（同一子代理进入工作模式，开放写/执行工具，产物文件名必须全等于 doc_name）
             ├── 产物登记（校验文件名全等/doc_name、大小、sha256）
             │     └── DocPublisher 发布飞书云文档 → task_artifacts.cloud_url（published / failed 可重试）
             ├── 完成通知 → super agent 核对产物名与发布状态 → 终报（附云文档链接）→ reported（report_message_id 非空）
             ├── 失败 / 超时 / 产物名不一致 → failed → super agent 汇报原因
             └── #取消任务 <文档名>（全匹配）/ 管理员取消 → cancelled → super agent 汇报

#项目查询 <问题> ──► querying（一次性只读子代理读项目聊天/本地群文件/文档）
                       ├── 报告返回 → super agent 发报告+来源并 @ 提问者 → succeeded/reported
                       ├── 失败 / 超时 → failed → super agent 汇报原因
                       └── 管理员取消 → cancelled → super agent 汇报
```

- **创建**：`dispatch_task(title, brief)` → 守卫校验权限 → `ctx.subagents.startActivation` 启动子代理（计划模式）→ 同步 Go `tasks`（`status = planning`，`plan_version = 0`，`parent_session_id` / `external_id` / `subagent_name`）；super agent 发接单回执（引用原 `#新建任务` 消息并 @ 发起人）。
- **计划产出**：子代理以计划文本结束本轮 → harness 完成通知 → super agent 发计划到群（`plan`、`plan_version = 1`、`doc_name` 取计划里声明的产物文档名），状态转 `plan_review`；计划未声明 `doc_name` 时先让子代理补全，`plan_review` 且 `doc_name` 非空才可被 `#修改任务` / `#开始任务` 匹配；`task_events` 记 `plan_ready` / `plan_posted`。
- **修改（全匹配才转发）**：收到 `#修改任务 <文档名> <意见>` → super agent 按 7.1 规则用文档名全匹配定位本群 `plan_review` 任务 → 校验权限 → `revise_task(task_id, doc_name, feedback)`（插件再校验 `doc_name` 全等与状态）→ `send_message`/恢复子代理 → 子代理修订 → 完成通知 → super agent 发新版本（`plan_version++`，若 `doc_name` 变更同步更新并在群里标出）；`task_events` 记 `revision_requested` / `plan_revised`。不匹配或多条未消歧则 `revision_rejected` 并拒绝，不调用 `revise_task`。`executing` 之后不再接受 `#修改任务`。
- **批准（全匹配才执行）**：收到 `#开始任务 <文档名>` → super agent 按 7.1 规则做全匹配判定 → 参数与 `tasks.doc_name` 全等且唯一命中本群 `plan_review` 任务 → 校验权限 → `approve_task(task_id, doc_name)`（插件再校验 `doc_name` 全等）→ 阶段翻 `executing`、`approved_by/at`、`started_at` → super agent 退出计划模式并给同一子代理下达正式执行该文档的命令；`task_events` 记 `approved` / `executing`。不匹配则 `exec_rejected` 并拒绝，不调用 `approve_task`。
- **执行完成与产物发布**：子代理结束前插件收集工作区产物（文件名必须逐字符全等于 `doc_name`）→ 校验大小/类型/`sha256` → 上传 `POST /internal/tasks/artifacts` → Go 写 `task_artifacts` 并调 `DocPublisher` 发布飞书云文档、设置权限、回写 `cloud_url` / `publish_status` → 完成通知 → super agent 调 `get_task` / `list_agents` / 产物接口确认结果与发布状态 → 终报 `send_group_message(text, reply_to=原 #新建任务消息, mention=下令者, artifact_ids=[...])` → Go 解析并附带云文档链接发出、回写 `report_message_id`（`UPDATE ... WHERE report_message_id = ''` 幂等）；`task_events` 记 `artifact_published` / `artifact_publish_failed` / `succeeded` / `failed` / `reported`。发布失败时终报明确说明"文档已生成但飞书云文档发布失败"并留重试记录，不发本地路径/文件本体。
- **项目查询**：收到 `#项目查询 <问题>` → super agent 校验问题非空并调 `dispatch_query(question)` → 写 `tasks`（`kind = project_query`、`status = querying`、`brief = question`、`doc_name = ''`）并启动一次性只读子代理 → 子代理只用项目知识只读工具检索聊天/本地群文件/项目文档/RAG，最终回答作为报告（尽量逐条附来源：群、时间、发送人、message_id 或 file_id/文件名/文档标题）→ 完成通知 → super agent `send_group_message(text, reply_to=原 #项目查询消息, mention=提问者)` 发群并回写 `report_message_id`，`result_summary` 记报告摘要，任务 `succeeded`；`task_events` 记 `query_created` / `query_reported`；失败/超时由 super agent 汇报并记 `query_failed`。查询任务的 `doc_name` 始终为空，不进入 `plan_review`/`executing`，不发布云文档、不产生 `task_artifacts`。
- **超时与取消**：计划阶段、执行阶段与项目查询都可设超时（`config` 任务级配置）；超时或 `cancel_task` 调 `ctx.subagents` 取消对应 activation，Go 记 `failed` / `cancelled`，super agent 汇报。
- **重启恢复**：Go 启动时对账 `planning` / `plan_review` / `executing` / `querying` 任务 ↔ harness 子代理目录/子 Session：子代理已结束且有结果（计划/终报/查询报告）的补发或补汇报；不存在且无结果的记 `failed` 并汇报；`task_artifacts` 中 `publish_status = pending/failed` 的产物继续/重试发布，已发布但未汇报的补发链接。根会话由插件在首条指令或启动恢复时 `ctx.agents.resume(harness_session_id)`；根会话丢失时新建并在 prompt 里带未结任务摘要（计划、版本、状态）。对账轮询作为事件同步的兜底。群文件 `message_files` 中 `pending/failed` 的按退避重试下载。

## 9. 两侧接口契约

Go → harness 插件（`superagent` 注册在 `ctx.webServer` 上，仅监听回环，Bearer token 鉴权）：

- `POST /channel/inbound`：`{ workspace_id, group_id, project_id, command, text, requester_id, requester_name, dispatch_allowed, source_message_id, reply_to_message_id?, task_id?, chat_window, image_notes, task_summary }` → `{ accepted, session_id }`。插件把指令投进根会话；返回时消息已入队即可，不等待 super agent 跑完。`command=#修改任务` / `#开始任务` / `#取消任务` 时 `text` 保留 `<文档名>`（及修改意见）原文，由 super agent 自己按 `tasks.doc_name` 做全匹配判定，Go 与插件都不预匹配；`command=#项目查询` 时 `text` 保留问题原文，由 super agent 调 `dispatch_query(question)` 启动只读子代理，Go 与插件都不预先检索项目知识。
- `POST /channel/cancel`：`{ task_id | external_id, reason }` → 取消对应子代理 activation。
- `GET /channel/health`：插件与根会话状态（供 Go 面板显示）。

harness 插件 → Go（Go 在 `web/server` 下新增内部接口，Bearer token + 回环）：

- `POST /internal/channel/send`：`{ workspace_id, group_id, text, reply_to?, mention_user_id?, kind: receipt|plan|query_report|report, task_id?, plan_version?, doc_name?, artifact_ids?: []string }` → Go 走交付层发出，返回 `{ message_id, artifacts?: [{ artifact_id, cloud_url }] }`；`kind=report` / `kind=query_report` 且带 `task_id` 时回写 `report_message_id`（幂等）；`kind=plan` 时更新 `tasks.plan` / `plan_version` / `doc_name` 与状态；带 `artifact_ids` 时 Go 校验每个产物属于本群映射项目且 `publish_status = published`，解析 `cloud_url` 后以"汇报文本 + 引用 + @ + 链接"发出（不接收模型自造的任意外链，也不发送本地路径/文件本体）；`kind=query_report` 不带 `artifact_ids`，正文为查询报告（含来源）。
- `GET /internal/channel/settings?workspace_id=&group_id=`：返回项目、`dispatch_admins`、`task_enabled`、`chat_enabled`、根会话 id、`publish` 配置摘要（不返回密钥）。
- `POST /internal/tasks/sync`：`{ task_id, kind?: task|project_query, workspace_id, group_id, project_id, source_message_id, requester_id, parent_session_id, external_id, subagent_name, status, plan?, plan_version?, doc_name?, approved_by?, result_summary?, artifacts?: [{ id, file_name, doc_name, publish_status, cloud_url }], error?, usage? }` → upsert `tasks`（`artifacts` 写摘要镜像；`project_query` 的 `result_summary` 写查询报告摘要）并追加 `task_events`；`task_id` 可为模型侧短号（`tasks.id`）或业务键；不带 `task_id` 时按来源幂等建行并返回 `{ id, task }`（见 5.8 派发顺序）。Go 以 `task_id`/`external_id` 幂等。
- `POST /internal/tasks/event`：进度/阶段事件追加 `task_events`（可选，如 `query_created` / `query_reported` / `query_failed` / `artifact_published` / `artifact_publish_failed`）。
- **产物接口**（插件登记工作区产物、Go 负责存储与云文档发布）：
  - `POST /internal/tasks/artifacts`（`multipart/form-data`）：字段 `task_id`（短号或业务键）、`doc_name`、`file`（文件字节）、可选 `sha256`/`mime`；Go 校验 `task_id` 存在且状态为执行中/已结束、`doc_name` 与 `tasks.doc_name` 全等、上传文件名逐字符全等、类型白名单与大小上限，计算/核对 `sha256`，存入 Go 产物库并写 `task_artifacts`（`pending`），调用 `DocPublisher.Publish`（同步等待或异步轮询），返回 `{ id, artifact_id, publish_status, cloud_url?, cloud_doc_id?, error? }`（`id` 为模型侧短号，`artifact_id` 业务键仅内部用）；同 `(task_id, doc_name)` 幂等。
  - `POST /internal/tasks/artifacts/{id}/publish`：对 `failed` 或需重建的产物重试发布（`id` 为短号或 `art_xxx`，可带 `force?: bool`），返回最新 `publish_status` / `cloud_url` / `error`。
  - `GET /internal/tasks/artifacts?task_id=`：列出任务产物、`publish_status`、`cloud_url`、`error`（供 super agent 重发链接与面板展示）；模型侧只给短号 `id`。
- **项目知识接口**：所有请求带 `scope`（模型侧本地短号，见 5.8）——根会话传 `r<group_settings.id>`、子代理传 `t<tasks.id>`；Go 服务端按 `scope` 查表反查任务/根会话得到唯一 `project_id` 并强制限定范围（任务必须存在且属于活跃映射群、根会话必须是当前绑定的 `harness_session_id` 对应窗口），请求体不接受 `project_id` / `workspace_id` / `group_id`。返回字段裁剪为短引用：`file_id`（`message_files.id` 纯数字）、`msg_id`（`m<messages.id>`，可选）、文件名、发送人昵称、时间、状态、`local_path`，不下发平台消息 ID / 用户 ID / `workspace_id` / `group_id`；`list_project_files` 的 `group` 过滤参数用 `g<groups.id>` 短号（Go 按项目映射群校验）。
  - `POST /internal/project/messages/search`：`{ scope, query, from?, to?, group?, limit }` → `{ hits: [{ message_id, workspace_id, group_id, sender_id, sender_name, ts, snippet, files?: [{ file_id, file_name, mime, size, local_path, status }] }] }`；
  - `POST /internal/project/messages/context`：`{ scope, message_id, before, after }` → 前后消息（带附件引用与 `local_path`）；
  - `POST /internal/project/files/list`：`{ scope, group?, limit, cursor? }` → `{ files: [{ file_id, message_id, workspace_id, group_id, sender_id, sender_name, ts, file_name, mime, size, sha256, local_path, status }] }`；
  - `POST /internal/project/files/search`：`{ scope, query, limit }` → 按文件名/来源消息/文本摘要检索的文件列表（带 `file_id` / `local_path`）；
  - `POST /internal/project/files/read`：`{ scope, file_id, mode?: "text"|"meta", max_chars? }` → `{ file_id, file_name, mime, local_path, content?, truncated, status }`；`local_path` 必须位于该项目数据根目录内，否则拒绝；
  - `POST /internal/project/docs/list`：`{ scope }` → `{ docs: [{ doc_id, title, path?, updated_at }] }`；
  - `POST /internal/project/docs/search`：`{ scope, query, limit }` → `{ hits: [...] }`；
  - `POST /internal/project/docs/read`：`{ scope, doc_id }` → `{ content, truncated }`。

## 10. 分阶段实施

### 阶段 A：全量接入、管理端群配置、项目与映射（改动面：大）

1. `state/schema.go` 加八张表，`schemaVersion` +1；新增 `state/project.go`、`state/group_settings.go`、`state/workspace_settings.go`、`state/task.go`、`state/message_files.go`、`state/task_artifacts.go`。
2. **去掉 config 里的机器人与群配置**：删 `bot.allow_groups` / `bot.allow_workspace_accounts` / `bot.record_only_accounts` / `bot.command_admins` / `bot.agent_default_enabled` 及对应解码与校验；`policy.AllowsStream` / `AllowsAccount` 退役，`IsRecordOnly` / `CanUseCommand` 改读 `state.db` 的设置；`im` 与 `bot` 不再按白名单丢消息，未知账号自动登记 `workspace_profile`、未知群自动写入 `groups`，全部消息落库。
3. **群配置读写**：`group_settings` 懒建；`#启动` / `#关闭` 改为改写 `chat_enabled`（受 `command_admins` 限制）；`agent` 域入口与 `handleAssets` 改读 `chat_enabled` / `task_enabled`。
4. `policy.CanDispatch` + 单测；`state.MapGroup` 做同平台同群唯一校验。
5. 多机器人守卫：peer 机器人集合、`IsAddressed` 昵称边界、同群禁用昵称兜底、主动插话只在主号开。
6. **管理端页面/API**：「机器人与群」按机器人 → 群列出，每行挂 `chat_enabled` / `task_enabled` / `command_admins` / 所属项目与 `dispatch_admins` / 根会话 id；「项目」做 CRUD、归档、`knowledge` 配置与 `publish` 云文档配置（provider、飞书共享文件夹、权限范围）。
7. **群文件入站与下载**：`sync`/`assets` 解析 `file` 消息段写入 `message_files`；后台下载 worker 把全部群文件下载到 `files.root` 并回填 `local_path` / `sha256` / `status`（不要求先映射项目）。

验收：`config.yaml` 不再需要配置群和账号，任意新账号/新群的推送消息都能落库并在管理端出现；新群默认两个开关都关、机器人不回复；打开 `chat_enabled` 后该群 @ 正常聊天，关闭后恢复只留档；`#启动` / `#关闭` 与面板开关写同一个字段；管理指令管理员面板配置后生效；能建项目、配知识来源与产物发布配置（飞书共享文件夹/权限范围）、把群映射到指定机器人，同一物理群的第二个机器人映射被拒；另一个机器人的发言不会触发本号回复或主动插话；群内 `file` 消息段能写入 `message_files`，映射项目的群文件异步下载到项目本地目录并回填 `local_path` / `sha256`。

### 阶段 B：计划模式 → 评审 → 工作模式闭环（改动面：大）

1. Go 侧：`#新建任务` / `#项目查询 <自然语言问题>` / `#修改任务 <文档名> <意见>` / `#开始任务 <文档名>` / `#取消任务 <文档名>` 门控型内部指令 + `harness-bridge` 域节点（`assets` 按 `CommandRan` 交回 `EventTaskTagged` → `harness-bridge`）；内部接口 `/internal/channel/send`（支持 `artifact_ids` 解析云文档链接）、`/internal/channel/settings`、`/internal/tasks/sync`、`/internal/tasks/event`、`/internal/tasks/artifacts`、项目知识接口（历史聊天检索 + 群文件列表/检索/读取 + `local_docs` 适配，super agent、任务子代理与项目查询子代理均按项目鉴权）；群文件下载 worker（`file` 消息段 → `message_files` → 项目本地目录）；`DocPublisher` 接口与 v1 `feishu_docs` 实现（上传素材 → 导入云文档 → 设置权限 → 回写 `cloud_url`）；`tasks`（含 `kind` / `status = querying` / `doc_name`）/ `task_events` / `message_files` / `task_artifacts` 读写。
2. harness 侧 `superagent` 插件：`/channel/inbound`（`#修改任务`/`#开始任务`/`#取消任务` 原文不预匹配；`#项目查询` 原文投递、不预先检索）、根会话查/建/恢复与 `setup` 装配；super agent 工具 `dispatch_task` / `dispatch_query(question)` / `revise_task(task_id, doc_name, feedback)` / `approve_task(task_id, doc_name)` / `cancel_task(task_id, doc_name)` / `list_tasks` / `get_task` / `send_group_message(artifact_ids?)` + 项目只读工具；super agent 负责 `#修改任务 <文档名> <意见>` / `#开始任务 <文档名>` / `#取消任务 <文档名>` 的文档名全匹配判定，`revise_task` / `approve_task` / `cancel_task` 二次校验 `doc_name` 全等；`tools/pre-execute` 权限守卫（含 `dispatch_query` 的只读放行与并发/超时限制）；任务子代理工具（项目知识工具只读，包含群文件读取，工作工具 `when: phase=executing`）；项目查询子代理（一次性只读、只有项目知识工具，无工作/发群/产物工具）；执行结束收集工作区产物（校验文件名全等于 `doc_name`、大小/类型、`sha256`）上传 Go 发布；subagent 生命周期事件同步任务台账。
3. 计划/修订/修订拒绝/执行拒绝/批准/只读项目查询的状态机与台账更新；计划版本 `plan_version`、产物文档名 `doc_name`、查询任务 `kind = project_query` / `status = querying`；产物发布状态 `publish_status` / `cloud_url`；完成通知 → super agent 发计划/终报/查询报告（引用原 `#新建任务` 或 `#项目查询` 消息、@ 发起人、终报附飞书云文档链接）；面板任务视图（只读：任务类型、阶段、计划版本、`doc_name`、子代理会话 id、产物发布状态与链接、查询报告摘要、事件）。

验收：授权用户在项目群 `@机器人 #新建任务 把上周群里定下的方案整理成实施计划` → super agent 派子代理出计划（子代理与 super agent 都能检索到本项目其他群的历史聊天、群内已下载到本地的文件与 docs，读取本地副本受项目目录范围约束），计划里声明产物文档名 `文档a.md` → 计划发到群里；群成员 `@机器人 #修改任务 文档a.md 把第二步拆细一点` → super agent 判定文档名与 `doc_name` 全匹配 → 转给同一子代理修订 → 新版本发群；群成员 `@机器人 #开始任务 文档a.md` → super agent 判定与 `doc_name` 全匹配 → 退出计划模式，正式给同一子代理下达执行 `文档a.md` 的命令 → 子代理进入工作模式执行并写出文件名严格等于 `文档a.md` 的产物 → 插件校验文件名/大小/`sha256` 后上传登记 → Go 调 `feishu_docs` 发布为飞书在线文档并设置项目权限 → 终报以 `artifact_ids` 发出云文档链接（不发文件本体），且群里收到引用原 `#新建任务` 消息并 @ 下令者的汇报；同项目另一个群问起该文档时能重发同一个 `cloud_url`；云文档发布失败时终报明确说明发布失败且不发本地路径；群内文件消息段能落 `message_files` 并下载到项目本地目录，AI 能按聊天记录中的 `local_path` 读取该项目文件且不能读取项目目录外文件；不匹配场景一律被 super agent 拒绝并保持 `plan_review`、不转发修订、子代理不获得工作工具：`@机器人 #修改任务 文档b.md 把第二步拆细一点`、`@机器人 #修改任务 把第二步拆细一点`（缺文档名）、`@机器人 #修改任务 文档a 把第二步拆细一点`（前缀/缺扩展名）、`@机器人 #开始任务 文档b.md`、`@机器人 #开始任务 文档a`（缺扩展名/前缀）、`@机器人 #开始任务 文档A.md`（大小写不同）、`@机器人 #开始任务 文档a.md 备注`（夹带文字）、`@机器人 #开始任务`（空参数）；同群同时存在 `文档a.md` 与 `文档b.md` 两个 `plan_review` 任务时，`#修改任务 文档a.md ...` / `#开始任务 文档a.md` 只命中 `文档a.md` 对应子代理，另一个任务不受影响；同名多条未带引用/任务号的指令被拒绝并要求消歧；`@机器人 #新建任务 现在有几个任务在执行` → `list_tasks` 回答；普通群成员 @机器人发送 `#项目查询 上周群里确认了哪些接口变更` → super agent 调 `dispatch_query(question)` 启动一次性只读查询子代理 → 子代理检索本项目所有群聊天、本地群文件与项目文档/RAG → 返回带来源（群/时间/发送人/message_id 或文件名/文档标题）的报告 → super agent 把报告连同来源发群并 @ 提问者、回写 `report_message_id` → 任务记 `succeeded`；查询子代理不开放工作/发群/产物工具、不产生 `task_artifacts`、不发布云文档，也不进入 `plan_review`/`executing`；查无资料时明确回复"资料中未找到"；无权限的人派活/修改/执行被工具守卫拒绝；未映射或 `task_enabled=0` 的群指令被 Go 拒绝；普通 @ 聊天不受影响；重复通知不重复汇报。

### 阶段 C：硬化与 RAG（改动面：中）

1. RAG 适配：`ProjectKnowledge` 的 `rag` 实现（按 `project_id` 调公司 RAG）；管理端项目页切换知识来源。
2. 根会话与子代理恢复：`ctx.agents.resume`、子代理目录 ↔ Go 台账对账、丢失会话记 `failed` 并汇报。
3. 超时/预算/并发：计划与执行阶段超时、tokens/轮数预算、每群/每项目并发子代理上限；超时取消走 `/channel/cancel`。
4. 产物发布增强（云文档发布失败重试/对账、重发链接、飞书权限细化、可选 `tencent_docs` 适配）、更多格式文本提取与 FTS 检索、观测指标（任务数、计划轮次、子代理时长、失败率、产物发布失败率、token 用量）。

验收：RAG 项目能按 `project_id` 查到文档并用于出计划；harness 重启后根会话恢复、未结任务可对账；超时任务被取消并汇报；并发超限有新派活被拒的说明；云文档发布失败可重试并补发链接；面板能看到每个任务的计划版本、子代理会话、产物发布状态与事件。

### 阶段 D：公司项目视图（可选）

按项目聚合多个群的消息、任务与报告（去重键用 `platform + group_id + 平台消息 ID`，不跨 workspace 按 message_id 去重）；新增平台接入（企业微信/飞书）只动接入层与 `workspace_profile.platform`。

## 11. 测试与验证

- Go 单测：`CanDispatch`（空、精确、`*`、私聊、未映射）；`MapGroup` 同物理群唯一；昵称边界；peer 机器人过滤；任务指令在 `task_enabled=0`、未映射群分别被拒，已开启且映射群转投 `harness-bridge`；`#修改任务 <文档名> <意见>` / `#开始任务 <文档名>` / `#取消任务 <文档名>` 转发原文且不被 Go 预匹配/改写/解析任务归属，`#项目查询 <问题>` 转发问题原文且 Go 不预检索；`group_settings` 默认值与懒建；`CanUseCommand` / `IsRecordOnly` 改读设置后的行为；全量接入不丢消息；`UpsertTaskFromHarness`（含 `kind = task/project_query`、`querying`）/ `SetPlan`（含 `doc_name`）/ `ApproveTask` / `MarkReported` 幂等；项目知识接口按 `task_id`（含查询子代理）与根会话 `(workspace_id, group_id)` 分别解析并限定 `project_id`（不能越权查别的项目）；群文件下载 worker 的入队/重试/失败状态与 `local_path` 读取路径校验（拒绝路径穿越与项目目录外路径）；产物登记校验（文件名全等于 `doc_name`、大小/类型、`sha256`、工作区外路径拒绝、幂等）；`DocPublisher` 用 Fake 飞书测试导入流程、权限设置、失败回写与重试；`/internal/channel/send` 带 `artifact_ids` 时解析 `cloud_url`、拒绝未发布/跨项目/外部链接、`report_message_id` 幂等，`kind=query_report` 回写 `report_message_id` 且不带 `artifact_ids`。
- 短 ID 与转换测试（5.8）：各短号（`r`/`w`/`g`/`p`/`u`/`m`/`t`/`a`）解析与反查正确、跨群引用拒绝（如拿别群的 `u<id>` 当 `mention`、别群的 `m<id>` 当 `reply_to`、别群的 `g<id>` 当 `list_project_files(group=)`）；`/internal/tasks/*` 接受数字 `tasks.id` / 带前缀 / 旧业务键并解析到同一行；`get_task` / `list_tasks` / 产物列表 / MCP 文件结果的模型视图不含 `task_id`、`external_id`、`parent_session_id`、`source_message_id`、`workspace_id`、`group_id`、平台 `message_id` 等内部长字段（`local_path` 保留，供模型读本地副本）；`scope` 用本地短号（`r<id>` / `t<id>`）查表反查任务/根会话并按项目限定（不存在的任务号/根会话号、裸数字、未绑定根会话、群映射失效一律拒绝）；`send_group_message` 省略 `reply_to`/`mention` 时默认取本轮原消息与发起人、`artifact_ids` 传短号解析 `cloud_url` 且拒绝跨项目/未发布；`dispatch_task` 重复/重试按来源幂等返回同一 `id`。
- 状态层测试：八张表建表、唯一约束、按项目/状态/任务类型查询、`tasks.kind` / `tasks.doc_name` 读写、`task_events` 追加（含 `revision_rejected` / `exec_rejected` / `query_created` / `query_reported` / `query_failed` / `artifact_published` / `artifact_publish_failed`）、`harness_session_id` 读写、`message_files` 唯一约束与 `local_path`/`sha256` 回填、`task_artifacts` 唯一约束与 `publish_status` / `cloud_url` 回写。
- harness 插件测试：`/channel/inbound` 建/恢复根会话并投递指令（含 `#项目查询`）；`dispatch_task` 启动子代理（计划模式只读工具可见、工作工具不可见）；`dispatch_query` 启动一次性只读查询子代理（项目知识只读工具可见，工作/发群/产物上传工具不可见，不会切到工作模式，不产生 `task_artifacts`、不调用云文档发布）；查询子代理报告返回后 super agent 调用 `send_group_message(kind=query_report, mention=提问者)` 回群；`#项目查询` 不进入 `plan_review`/`executing`、不参与 `doc_name` 全匹配目标集合；查询超时/失败有 `query_failed` 与如实汇报；**super agent 全匹配判定（#修改任务 与 #开始任务）**：多任务并存时 `#修改任务 文档a.md 意见` / `#开始任务 文档a.md` 只命中 `doc_name = 文档a.md` 的任务；前缀/缺扩展名/大小写不同/夹带文字/别名/空参数/缺文档名/意见为空/同名多条未消歧全部拒绝、不调 `revise_task` / `approve_task`、任务保持 `plan_review`、记 `revision_rejected` / `exec_rejected`；`revise_task(task_id, doc_name, feedback)` / `approve_task(task_id, doc_name)` 传入与 `tasks.doc_name` 不一致的 `doc_name` 被插件拒绝；`revise_task` 走 `send_message` 到**同一个**子代理且 `executing` 后拒绝 `#修改任务`；`approve_task` 通过后 super agent 退出计划模式并给同一子代理下达"正式执行文档 `文档a.md`"的命令，工作工具此时才可见；产物文件名与 `doc_name` 不一致按失败且不登记发布；工作区外文件/路径穿越登记被拒；完成通知回到根会话；`tools/pre-execute` 对无权限发起人拒绝写工具；`send_group_message` 只能发本群且 `artifact_ids` 必须属于本项目已发布产物；子代理看不到 `send_group_message`；super agent、任务子代理与查询子代理的项目知识工具都只读本项目（含群文件本地路径读取与越界路径拒绝）。
- 管理端测试：`chat_enabled` / `task_enabled` 开关与 `#启动` / `#关闭` 写同一字段；未知账号/群首次消息后自动出现在列表；`record_only` 机器人只记录不回复；项目 `knowledge` 与 `publish` 配置读写。
- e2e（FakeLLM + 真实 harness 插件 + Fake Go/Fake 飞书接口）：`#新建任务` → 子代理读项目历史、群内本地文件与 docs → 出计划（声明 `doc_name = 文档a.md`）→ 发群 → 错误文档名 `#修改任务 文档b.md ...` 被拒且保持评审 → `#修改任务 文档a.md 把第二步拆细一点` 全匹配 → 同一子代理修订 → 新版本 → 错误文档名 `#开始任务 文档b.md` / `#开始任务 文档a` 被拒且保持评审 → `#开始任务 文档a.md` 全匹配 → super agent 退出计划模式并下达执行命令 → 工作模式执行写出 `文档a.md` → 上传登记 → Fake 飞书导入成云文档并设置权限 → 终报带云文档链接并 @ 下令者（群里无文件附件）；同项目另一群可重发同一链接；云文档发布失败时终报说明失败且不发本地路径，重试后补发链接；群文件消息入站后下载到项目目录，super agent/子代理读本地文件；`#项目查询 上周确认了哪些接口变更` → super agent 启动只读查询子代理 → 读聊天/本地群文件/文档 → 返回带来源报告 → super agent 发群并 @ 提问者 → 任务 `succeeded`、无产物/无云文档；查无结果与查询失败分别如实回复；双任务并存时按文档名分别修改/执行不串任务；同名任务未消歧被拒；无权限/未开启/未映射被拒；失败/超时任务同样汇报；重复通知不重复汇报；同群第二个机器人不抢触发。
- 集成测试：真实 mindleap harness 起 `superagent`，跑通一条完整"计划—修改—批准—执行—发布飞书文档—发链接汇报"；harness 重启、子代理会话丢失、Go 接口短暂不可用、飞书接口失败时的恢复、重试与对账。

## 12. 风险与取舍

| 编号 | 风险 | 处置 |
| --- | --- | --- |
| R1 | mindleap harness 处于开发者预览，接口可能破坏兼容 | 插件与 Go 之间只走第 9 节的窄 HTTP 契约；固定 harness 版本；契约变更只改插件/桥接 |
| R2 | 多机器人群里误触发或重复派活 | 同物理群只允许一个 super agent；任务路径只认直接 @ 的任务指令；peer 过滤；`tasks` 来源唯一约束 + 台账幂等 |
| R3 | 子代理在计划阶段产生副作用，或工作阶段跑飞 | 计划阶段只开放只读工具；`approve_task` 才翻 `executing` 并开放写/执行工具；任务级超时与预算；`maxDepth` 限制；工作区隔离；子代理无群凭证；产物只从工作区内收集并校验文件名/类型/大小/`sha256` |
| R4 | 汇报刷屏或重复 | 回执/计划/终报分开计数；`report_message_id` 幂等；同批多子任务合并汇报；进度默认关 |
| R5 | 任务台账与 harness 子代理状态不一致 | 插件事件同步为主、Go 启动/周期对账兜底；会话丢失记失败并汇报；以 harness 会话/子代理目录为事实源 |
| R6 | 与 `brain-build` 计划同时改 `schemaVersion` | 谁先落地谁 +1，另一份顺延；建表语句互不依赖 |
| R7 | super agent 被群消息带偏，越权派活/修改/批准 | 写操作在插件 `tools/pre-execute` 与 Go `/qq/send` 端点双重校验（服务端注入身份）；计划/批准必须显式指令；子代理看不到群发工具 |
| R8 | 根会话长期存在，上下文膨胀或与群聊不同步 | 群聊不镜像；每次 `/channel/inbound` 只带本次所需窗口与标签；根会话靠 harness compaction；历史事实以 Go `state.db` 与任务台账为准 |
| R9 | 去掉白名单后所有群都入库，默认配置不对可能导致误回复或成本失控 | 新群 `chat_enabled` / `task_enabled` 默认 0，只留档；管理端显式开启；`record_only` 可按机器人兜底；指标按群可见 |
| R10 | 全量落库带来存储增长与隐私面扩大 | 数据库文件保持 0600；管理端按机器人/群可见；本计划不做自动删除，保留期/归档另行立项 |
| R11 | super agent 与子代理都在 harness，harness 不可用时任务功能整体不可用 | 明确降级边界：聊天 agent 与消息落库不受影响；投递失败时 Go 回执"任务服务暂不可用"并重试/告警 |
| R12 | super agent / 子代理按项目读历史聊天、本地群文件与文档造成越权或跨项目泄露 | 项目知识工具由 Go 侧按 `scope` 解析 `project_id`（子代理 `task_id`，super agent 根会话 `(workspace_id, group_id)`），只查该项目映射的群、项目目录与知识源；模型传不了别的项目 id；本地文件读取校验路径必须在项目数据根目录内，拒绝路径穿越；返回带来源便于审计 |
| R13 | 计划评审循环过长 / 多任务并存导致指令绑错任务（改错计划、执行错子代理） | 每条任务有 `task_id` 与 `plan_version`；`#修改任务 <文档名> <意见>` / `#开始任务 <文档名>` / `#取消任务 <文档名>` 一律由 super agent 按 `doc_name` 全匹配定位任务，取消"最近一个 `plan_review` 任务"兜底；可再带任务号/引用限定，同名多条必须消歧否则拒绝；无法确定时 super agent 反问并列出当前精确文档名 |
| R14 | `#修改任务` / `#开始任务` 文档名近似/别名/改名绕过计划约定，或子代理写出不同文件名 | 修改与开工都必须带文档名，不设省略文档名的快捷命令；由 super agent 按逐字符全匹配判定（区分大小写、扩展名、整段文档名参数，`#修改任务` 首个空白分隔文档名与意见），Go 只转发原文，插件 `revise_task` / `approve_task` / `cancel_task` 二次校验 `doc_name` 全等；不匹配拒绝并保持 `plan_review`、记 `revision_rejected` / `exec_rejected`；执行命令、产物登记与终报前核对产物文件名必须全等于 `doc_name`，不一致不登记、不发布、按失败处理 |
| R15 | 群文件 URL 过期、体积失控、恶意文件或路径穿越 | 入站即记录元数据并异步下载本地副本，URL 只用于首次拉取；下载有大小/超时/并发/类型限制与重试，只落盘不执行；本地路径由 Go 管理、读取时校验落在项目数据根目录内；压缩包不自动解压到目录外；本地下载目录定期清理策略阶段 C 再定 |
| R16 | 飞书云文档发布失败、凭证/权限配置错误或链接泄露 | 飞书应用凭证只在 Go 服务端 `config/secret.yaml`，不下发模型/harness；按项目配置共享文件夹与权限范围，默认组织内获得链接可查看而非公开；`task_artifacts` 记录 `provider` / `publish_status` / `error`，失败可重试且终报如实告知、不发本地路径；`send_group_message` 只接受本项目已发布产物的 `cloud_url`，拒绝模型自造链接；`DocPublisher` 抽象保留后续切换/增加腾讯文档的余地 |
| R17 | `#项目查询` 被频繁触发或问题过大导致成本/延迟失控，或查询报告引用错误/无来源信息 | 只读查询受 `task_enabled = 1`、项目映射、每群/每项目并发上限、单次超时与预算限制，超限直接礼貌拒绝并记 `query_failed`；查询子代理固定只有项目只读工具、无写/发群/产物权限，范围按 `task_id` 限定本项目；system prompt 要求逐条附来源并对未找到的内容如实说明；`result_summary` 与 `query_reported` 事件留档便于审计 |

被否的方案：

- **Go 侧自写 super agent（复用 llm.Client + 工具循环），Go 自己派活**：要自己维护任务型 agent loop、工具、权限、多轮计划修订与汇报；super agent 与子代理都放 harness 后，派活/继续对话/完成通知都是原生能力，Go 只保留接入与事实源。
- **用 LLM 意图判定自动区分聊天/任务**：误判会把普通聊天带进任务路径；改为显式任务指令。
- **计划评审期间把所有 @ 消息都转给 super agent**：会干扰正常聊天；改为 `#修改任务 <文档名> <意见>` / `#开始任务 <文档名>` 等显式指令。
- **直接用 harness 自带的 `/plan` 模式做评审**：它的审批绑定在宿主 UI / `exit_plan_mode`，与 QQ 群里的评审、修改、批准流程不匹配；用插件自己的任务阶段状态机。
- **把 dsh 当群聊控制台、把群聊记录镜像进 Session**：Session 是 agent 上下文，和"看群聊 + 以机器人身份发言"语义冲突，放弃。
- **把裁判/生成/排版搬进 harness**：前台聊天与任务执行是两件事，执行层不碰群聊链路。
- **合并同群多个机器人的聊天记录**：各 workspace 各记各的，汇总层按平台消息去重即可。
- **直接把产物文件发回群**：一个项目有多个群，文件会散落在各群且平台文件消息有大小/格式限制，权限也难统一；改为统一发布飞书云文档、群里只发同一链接，由云文档管理查看权限。
- **等 AI 要读时再从群消息 URL 拉群文件**：QQ 等平台的文件 URL 会过期，且每次拉取慢/不稳定；改为入站即记录并异步下载到项目本地目录，AI 读本地副本。
- **v1 就开 Agent Teams 共享任务板**：一个任务一个子代理已经够用；多子代理协作同一大任务时再评估。

## 13. 待决项（编号 + 推荐默认）

1. 评审/开工/查询指令的命名：路由到 super agent 的 5 条指令名写死为 `#新建任务 <自然语言>`、`#项目查询 <自然语言问题>`、`#修改任务 <文档名> <意见>`、`#开始任务 <文档名>`、`#取消任务 <文档名>`，不设别名或简称；`#项目查询` 是对项目内容的只读查询，由 super agent 起一次性只读子代理读取项目知识后生成带来源报告发群，不带 `doc_name`、无产物；`#修改任务` / `#开始任务` / `#取消任务` 都必须带文档名并由 super agent 判断与计划声明的 `doc_name` 全匹配：`#修改任务` 全匹配才转发修订，`#开始任务` 全匹配才退出计划模式并给子代理下达执行命令，`#取消任务` 全匹配才取消对应任务；不设省略文档名的快捷命令，也不默认改"最近一个任务"。
2. 新发现群的两个开关默认值：推荐 `chat_enabled = 0`、`task_enabled = 0`（只留档），管理端显式开启。
3. `#启动` / `#关闭` 去留：推荐保留，作为群内快捷开关写同一个 `chat_enabled` 字段（仍受 `command_admins` 限制）。
4. `record_only` 与 `command_admins` 维度：推荐 `record_only` 按 workspace，`command_admins` 按 `(workspace_id, group_id)`。
5. 同物理群多个机器人：推荐只允许一个映射为 super agent，其余只聊天。
6. super agent 根会话粒度：推荐 `(workspace_id, group_id)` 一个长期根会话，重启 `resume`。
7. 计划阶段是否允许并行多个 `plan_review` 任务：推荐允许；`#修改任务 <文档名> <意见>` / `#开始任务 <文档名>` / `#取消任务 <文档名>` 都以 `doc_name` 全匹配定位，必要时用任务号/引用消歧，同名多条未消歧则拒绝；无法确定时 super agent 反问。
8. 子代理工作模式的工具范围：推荐按项目 preset 配置（文件、终端、浏览器、Office 等），计划模式固定只读工具集；是否需要按项目细分工具，阶段 C 再定。
9. 项目知识来源：推荐 v1 先 `local_docs` + 历史聊天检索 + 群文件本地下载与读取，RAG 适配阶段 C 接；`knowledge` 配置放 `projects.knowledge`，管理端项目页编辑。
10. 任务台账的事实源：推荐 harness 子代理目录/会话为事实源，Go `tasks` 为镜像；对账以 harness 为准。
11. Agent Teams：v1 不开，普通 subagent 足够。
12. super agent 是否复用 MCP 工具：推荐复用 `view_image` 等只读工具，但清单单独配置，不默认全开。
13. `#帮助` 是否列出任务指令：推荐列出 `#新建任务` / `#项目查询` / `#修改任务` / `#开始任务` / `#取消任务` 并注明"需本群已关联项目，写操作需派活权限，`#项目查询` 为只读查询"。
14. `schemaVersion` 与 `brain-build` 的先后：推荐按实际合入顺序，后合入者顺延。
15. 云文档平台选择：已确定 **v1 用飞书文档**（`DocPublisher` 默认 `feishu_docs`），腾讯文档作为后续可选实现；需准备飞书企业自建应用凭证与项目共享文件夹 `folder_token`。
16. 飞书文档查看权限默认值：推荐按项目配置，默认"组织内获得链接的人可查看"（`tenant_readable`），不默认放开互联网公开；如项目有外部群成员需另行配置组织外访问策略或改用腾讯文档。
17. 群文件本地保存目录与限制：全局配置 `files.root`，按内容寻址 `objects/<sha256 前两位>/<sha256>`（小型网盘，大小+sha256 相同即同一文件只存一份，不按项目/群/工作空间分目录，项目通过数据库映射查地址）；单文件大小上限、允许下载的类型白名单、超时/重试/并发数在配置中可调；所有群文件都下载。
18. 群文件内容提取范围：v1 文本类（md/txt/json/csv 等）直接读；docx/pdf/xlsx 等解析提取可在阶段 B 后段或阶段 C 补；二进制/压缩包至少返回元信息与本地路径，不自动执行、不越界解压。
19. 云文档发布失败策略：推荐任务状态仍按执行结果记 `succeeded`，但 `task_artifacts.publish_status = failed`，终报明确告知"文档已生成但飞书云文档发布失败"并提供重试/补发链接；是否阻塞任务成功口径可按运营需要再调整。
20. `#项目查询` 的权限与限额默认值：推荐映射内群成员均可发（只读、不改任务/不发文件、不发布云文档，无需 `dispatch_admins`），受 `task_enabled = 1`、项目映射、每群/每项目并发上限、单次超时与预算限制，超限回复原因并记 `query_failed`；如需收紧可配置只允许 `dispatch_admins` 或单独 `query_admins`。

## 14. 变更记录

- 2026-12：初稿。替代此前关于 dsh 控制台 / 把 Agent 搬进 harness 的所有讨论稿；确定 super agent = `(workspace, group)` 映射角色，任务台账落 `state.db`，执行层通过 `Executor` 对接 mindleap harness。
- 2026-12：派活入口收敛为显式内部指令（需直接 @ + 群级 `dispatch_admins`），去掉 LLM 意图判定与新增 pipeline 节点的设计。
- 2026-12：指令定名 `#新建任务 <自然语言>`，路由到第二条 agent 路径（super agent）。
- 2026-12：`#新建任务` 改为门控型指令，先经过 `assets` 打标签再按 `CommandRan` 分流。
- 2026-12：终报改为"任务完成通知 → 触发 super agent → 查看任务状态、生成话语 → 发群并 @ 当时下命令的人"。
- 2026-12：配置迁到管理端——删 config 白名单/名单，全量接收落库；新增 `group_settings` 与 `workspace_settings`。
- 2026-12：super agent 也放进 mindleap harness：每个 `(workspace, group)` 一个根会话，派活 = 调 harness 原生 `subagent`（一个任务一个子代理/子会话），完成通知自动回根会话，super agent 再调 `send_group_message` 发群并 @ 下令者。
- 2026-12：加入计划模式与工作模式：`#新建任务` 先让子代理在只读项目知识下出计划 → 发群评审 → `#修改任务` 反复修订 → 开工后同一子代理进入工作模式执行；子代理通过项目知识接口按 `project_id` 读取项目所有群的历史聊天与文档（本地 docs / RAG）；`projects.knowledge`、`tasks.plan/plan_version/approved_by/approved_at` 与任务状态机同步更新。
- 2026-12：开工指令收敛为 `@机器人 #开始任务 <文档名>`（如 `#开始任务 文档a.md`）：由 super agent 判断参数必须与计划声明的产物文档名 `tasks.doc_name` **全匹配**（逐字符全等，区分大小写与扩展名，不做前缀/模糊/别名匹配），唯一全匹配才退出计划模式、正式给同一子代理下达执行该文档的命令；不匹配拒绝并保持 `plan_review`、记 `exec_rejected`；取消省略文档名的快捷命令；`tasks.doc_name` 入表，插件 `approve_task(task_id, doc_name)` 二次校验。
- 2026-12：多任务并存时为 `#修改任务` / `#取消任务` 也加上文档名，统一为 `#修改任务 <文档名> <意见>`、`#取消任务 <文档名>`，与 `#开始任务 <文档名>` 共用由 super agent 判定的文档名全匹配规则；去掉"本群最近一个 `plan_review` 任务"兜底；同名多条需引用计划消息或任务号消歧，否则拒绝；`revise_task(task_id, doc_name, feedback)` / `cancel_task(task_id, doc_name)` 二次校验 `doc_name` 全等；新增 `revision_rejected` 事件。
- 2026-12：补齐项目知识与产物链路：super agent 与子代理均通过只读工具按 `project_id` 读取项目所有群聊天、群内文件与项目文档；群内 `file` 消息段入 `message_files` 并异步下载到项目本地目录（聊天记录/文件结果带 `local_path`，读取受项目目录边界约束）；新增 `task_artifacts` 与 `DocPublisher`，子代理产物文件名须与 `tasks.doc_name` 全等，执行完成后发布为飞书云文档（默认组织内链接可查看，凭证仅存 Go 侧），群里只由 super agent 发同一 `cloud_url` 链接、不发文件本体，支持多群复用与发布失败重试/如实汇报。
- 2026-12：路由到 super agent 的 4 条指令名写死为 `#新建任务`、`#修改任务`、`#开始任务`、`#取消任务`，不设别名/简称（不再使用 `#任务` / `#修改` / `#执行` / `#取消` 等旧名与兼容别名）。
- 2026-12：新增第 5 条固定指令 `#项目查询 <自然语言问题>`：super agent 调 `dispatch_query(question)` 创建 `kind = project_query`、`status = querying` 的一次性只读子代理，只开放项目知识只读工具（聊天记录、本地群文件、项目文档/RAG、看图），检索后返回带来源报告，由 super agent 以 `kind = query_report` 发群并 @ 提问者；查询任务无 `doc_name`、无计划评审、不产生产物/不发布云文档，不参与 `#修改任务`/`#开始任务`/`#取消任务` 的文档名全匹配；`tasks` 增 `kind`、`task_events` 增 `query_created/query_reported/query_failed`，补充并发/超时/预算限制、风险 R17 与待决项 20。
- 2026-12-20：模型侧 ID 全面短化（新增 5.8）：提示词与工具里的记录引用和身份一律改用本地表自增 `id` 加单字母前缀——根会话 `r<group_settings.id>`、工作空间 `w<workspace_profile.id>`、群 `g<groups.id>`、项目 `p<projects.id>`、成员 `u<members.id>`（沿用聊天记录既有短号）、消息 `m<messages.id>`、任务 `t<tasks.id>`、产物 `a<task_artifacts.id>`、文件 `file_id`（`message_files.id` 纯数字保持）；平台 ID / harness 会话 UUID / `t_`·`q_`·`art_` 业务键只留在 Go 与插件内部，模型返回短号后由 Go 在内部接口边界换回真实记录；MCP 项目知识的 6 个身份字段（`workspace_id`/`group_id`/`project_id`/`task_id`/`subagent_id`/`root_session_id`）收敛为单个 `scope`（根会话 `r<group_settings.id>`、子代理 `t<tasks.id>`，Go 查表校验，不新增数据库列、`schemaVersion` 保持 20）；`send_group_message` 的 `reply_to` / `mention` 默认取本轮上下文；`list_tasks` / `get_task` 改精简投影；`dispatch_task` / `dispatch_query` 改为先在 Go 幂等建任务拿 `id` 再起子代理。
- 2026-12-20：DSH harness 模型配置补上下文窗口：`config.yaml` 的 `llm` 段新增 `context_window`（默认 32000，模型真实窗口、输入+输出；与发送护栏 `max_context_tokens` 区分）；`harness.BuildRuntimePatch` 把 `llm.context_window` 写进 `runtime.patch.yml` 模型条目的 `contextWindow`，并自动写 `maxTokens = contextWindow / 4`（下限 1024），避免 DSH 对自定义路由模型套用默认 1,000,000 窗口 / 128,000 输出导致本地 32K 模型不压缩或 `max_completion_tokens` 超窗。
- 2026-12-20：修复 DSH 小窗口不自动压缩：`dsh-compaction-basic` 默认 `headroomTokens=65536`，在 `contextWindow=32000`、`maxTokens=8000` 下 `W - O - B <= 0`，`resolveCompactSpec` 抛 `TargetPressureConfigError` 后只警告一次并继续，压力压缩永不触发（且界面报的「已达到输出 token 上限」是单次输出达到 `maxTokens`，不是上下文压缩提示）；`harness.BuildRuntimePatch` 追加 `compaction-basic` 覆写，按 `contextWindow/8`（上限 65536，32K→4000）为 `good-review/<model>` 写入 `modelPolicies` 的 `headroomTokens`/`maxTokens`，阈值变为 `min(0.8W, W-O-B)`（32K→20000），保留最近 16% 原文。
- 2026-12-20：5.8 短 ID 改造落地（见进度行与 5.8 节）：Go 侧 `state/shortref.go`、内部接口短号解析/投影、MCP 单 `scope`（根会话 `r<id>` / 子代理 `t<id>`，本地表自增号，不新增列、不升 `schemaVersion`）；插件 `plugins/superagent/index.js` 提示词与工具改短号、先建任务再派发、`send_group_message` 默认 `reply_to`/`mention`。

## 2026-12-20 32K 上下文复测收尾
- `/internal/channel/send` 按 `workspace_id` 用 `obClient.For()` 绑定账号/全局出站地址（修复根 Client base 为空恒报 502「该账号没有配置出站地址」）。
- 任务来源唯一键：`UpsertTaskFromHarness` 前置检查同来源已有其它 task（含孤儿回调空来源行后再补来源的 Update 路径），返回 `ErrTaskSourceConflict` → HTTP 409 + `existing_task`；插件 `dispatch_query` 本地按 source_message_id 去重并处理 409（dispose 新子代理），避免 500 入离线队列无限重试。
- `dispatch_query` 提示词明确本机状态用 pwsh 只读工具、不用 cua_run_code 的 child_process，最终只输出中文结论。
- 真实冒烟（32K，6CC 群短会话）：#项目查询 → dispatch_query → 子代理 succeeded（中文摘要）→ 根会话 send_group_message → Go 发 AstrBot 全通；QQ 平台最后一步因伪造 message_id 属主动消息被拒（`retcode=1400`，需群主打开机器人主动发言开关，或由真实群消息触发被动回复）。旧 3CA27 群根会话历史已超 32K，需重置/压缩。
