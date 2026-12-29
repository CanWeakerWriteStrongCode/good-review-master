# Super Agent：项目知识工作区与聊天查询 MCP 计划 v1

> 状态：Draft
> 日期：2026-12-20
> 关联：[super-agent-2026-12-v1](super-agent-2026-12-v1.md)、[ADR-0005](../adr/0005-orchestration-layer.md)

## 1. 一句话

把项目知识拆成两类通道：**历史聊天走 MCP 按需检索**；**群文件、文档、图片、代码由 Go 同步到 DSH 项目工作区的 `knowledge/` 目录，harness 直接用文件工具读**。项目配置的 `knowledge` 增加「代码仓库地址（`repo_url`）」，由 Go 用 `git` 拉取到工作区；RAG 本期不做。

## 2. 背景与现状

- 当前内嵌 MCP（`mcpserver/knowledge.go`）只注册了 `list_project_files` / `search_project_files` / `read_project_file` / `view_image`，数据来源是 `message_files` 和 `files.root` 内容寻址文件库。
- 历史聊天在 `messages` 表里，但**没有 MCP 查询工具**，模型看不到。
- 图片消息段只在 `messages.images` / `image_ids` 里记了 URL/标识，没有统一落盘，也没有 MCP 列表/查看入口。
- 项目配置 `projects.knowledge` 存 `type`（空 / `object_storage` / `rag`）与 `storage`（云对象存储配置）/ `base_url` / `credential_ref` / `repo_url` 等；早期 `local_docs` 本地目录已弃用（云 harness 无法访问 Go 所在机器本地磁盘）。
- DSH 插件按「机器人 × 项目 × 群」为每个群窗口建立独立工作区目录（同一项目的不同群、不同机器人互不串资料和代码）：
  `<HARNESS_HUB_SESSION_CWD>/projects/<workspace_id>/<project_id>/<group_ref>/`
  根会话与子代理会话都以该目录为 cwd，目录内包含 `code/`、`output/`、`knowledge/`。
- `harness.sandbox_mode` 已支持 `read-only` / `workspace-write` / `danger-full-access`，按平台配置（`windows` 默认 `danger-full-access`，`linux` 默认 `workspace-write`，兼容旧单值），通过 `DSH_PERMISSION_MODE` 注入 DSH，由 DSH 自带的 `permissionPresets` 生效。

## 3. 设计原则

1. **动态、需要检索的数据走 MCP**：聊天记录量大、持续增长，必须留在库里按关键词/时间/群检索。
2. **静态、体量大的资料放工作区**：群文件/文档/图片/代码由 Go 投影到项目 `knowledge/`，模型本地直接读，避免反复调 MCP。
3. **由 Go 准备本地副本，不让 harness 下载平台 URL**：平台 URL 会过期、需鉴权、难以去重；Go 已有 `files.root` 内容寻址库和权限逻辑。
4. **沿用 `scope` 鉴权，且按 scope 所属群隔离**：MCP 与内部接口都按会话 `scope` 反查 `(workspace_id, group_id, project_id)`，查询聊天、附件、文件、图片只覆盖当前群窗口；模型不能自行传项目/群/机器人范围。
5. **不做 RAG / 向量检索**：v1 关键词 + 本地文件足够；接口保留扩展余地。
6. **工作区路径与沙箱兼容**：每个群窗口的 `knowledge/` 放在该窗口 cwd 内，启用 `workspace-write` 后仍在允许范围内，按约定只读并由 worker 按数据库/哈希修复。

## 4. 总体架构

```
群消息 ──► sync ──► messages（聊天）──────────────► MCP search_project_messages / get_message_context
              └──► message_files（群文件）─┐
              └──► message_images（图片）──┤
                                           ├─► groupfiles / imagefiles 下载到 files.root 内容寻址库
projects.knowledge.repo_url ──► git sync ──┤
projects.knowledge.storage (object_storage) ─► S3 List/Get 增量同步（也可经 MCP 云文档工具实时读取）─┤
                                           ▼
                         projectworkspace worker（Go）
                                           │
                                           ▼
        <session_cwd>/projects/<workspace_id>/<project_id>/<group_ref>/
            code/    ...（git clone 的工作副本）
            output/  ...（任务产物）
            knowledge/
              manifest.json
              files/   f123_接口设计.md
              images/  i88_截图.png
              docs/    ...（object_storage 同步副本；云 harness 可直接走 MCP list/search/read_project_doc）
                                            │
                                            ▼
                         DSH harness 本地文件工具直接读当前窗口 cwd
```

## 5. 详细设计

### 5.1 项目配置：knowledge 增加代码仓库地址

`state.ProjectKnowledgeConfig` 增加字段，并扩展 `normalizeKnowledge` 校验与前端表单：

```json
{
  "type": "object_storage",
  "storage": {
    "provider": "aliyun_oss",
    "endpoint": "https://s3.oss-cn-hangzhou.aliyuncs.com",
    "region": "cn-hangzhou",
    "bucket": "my-docs",
    "prefix": "team-a/",
    "access_key_id": "...",
    "secret_access_key": "落库前加密为 enc:v1:..."
  },
  "repo_url": "https://github.com/org/repo.git"
}
```

云文档 MCP 工具（内嵌 MCP，按 `scope` 解析项目并隔离权限）：
- `list_project_docs`：列出文档根目录（`prefix`）下的相对路径、大小、修改时间；
- `search_project_docs`：按关键词匹配文件名与正文片段（返回相对 `path` 和 `snippet`）；
- `read_project_doc`：按相对 `path` 读取文本内容（支持 `max_chars` 截断，拒绝路径穿越与二进制文件）。

- `repo_url` 是**独立于 `type` 的可选字段**，允许一个项目同时配置文档来源和代码仓库；
- 可选后续字段（v1 可先只落库/不暴露 UI，或一并加输入框）：
  - `repo_ref`：分支/标签/提交，空 = 仓库默认分支；
  - `repo_path`：只同步仓库内某个子目录（如 `docs`），空 = 整个仓库；同步时用 git sparse-checkout 只保留该子树，并保留仓库内相对路径（`docs` 落到 `code/docs`）；
  - `repo_credential`：私有仓库的项目级凭据（已实现）：`{type: "token", username?, token}` 或 `{type: "ssh_key", private_key}`，随项目配置保存，管理端接口只返回脱敏状态（`has_token` / `has_private_key`），编辑时密钥留空表示保持不变；与对象存储 SK/STS Token 一样，落库前均做 AES-256-GCM 加密（`enc:v1:`）。
- v1 校验规则：
  - 只接受 git clone 能识别的写法：`https://`、`http://`、`ssh://`、`git://`、`file://`、SCP 风格 `git@host:path`、本机绝对路径（内部仓库）；
  - 拒绝空白、换行、控制字符、明显命令注入；长度上限 512；
  - 不把真实 token/密码写进 `repo_url`；HTTPS 凭据用 `GIT_CONFIG_COUNT` 注入临时 `credential.helper`，SSH 私钥写临时 0600 文件并用 `GIT_SSH_COMMAND` 指定，同步结束即清理，错误输出脱敏；
  - 留空表示不配置代码仓库。
- 前端项目弹窗「知识来源（knowledge）」区域新增输入框「代码仓库地址」（placeholder 如 `https://git.example.com/team/repo.git`），保存到 `knowledge.repo_url`；项目卡片展示 repo_url。
- 涉及文件：`state/project.go`、`web/server/super_agent.go`、`web/frontend/src/api/types.ts`、`web/frontend/src/pages/projects/index.vue`、`web/frontend/src/locale/zh-CN.ts`（及 en 语言包）、单测/e2e。

**关于“适配各个仓库写法”**：

- 标准 Git 仓库**不需要按平台写适配器**：GitHub / GitLab / Gitee / Azure DevOps / 自建 Git 都走同一个 `git clone/fetch`；
- 前提是运行机器已安装 `git`；私有仓库可在项目配置里填写自己的凭据（HTTPS Token / SSH 私钥），未配置时沿用系统 credential helper / SSH agent；
- 暂不支持的：SVN / Mercurial / 仅能网页下载 zip 的网盘链接、需要平台 OpenAPI 的归档下载——这些属于后续连接器，不在 v1；
- 用户贴的是网页地址时，只要能 `git clone` 就接受；拉取失败把 stderr 摘要记日志并在项目同步状态中体现，不阻塞聊天/任务。

### 5.2 项目知识工作区投影（新增 `projectworkspace` 包）

**目录约定**（统一挂在一个 harness 根目录下，详见 5.6）：

```
<harness_workspace_root>/
  projects/<workspace_id>/<project_id>/<group_ref>/   # DSH 会话 workspace（cwd，workspace-write 可写）
    code/                                            # repo_url 的 git 工作副本（可写）
    output/                                          # 任务产物
    knowledge/                                       # Go 同步的资料区（cwd 内，按只读约定使用）
      .sync.json                                     # 同步状态：各来源 last_sync_at / 错误 / 版本
      manifest.json                                  # 给模型看的资料索引（含来源、发送人、时间、路径）
      files/<file_id>_<safe_name>
      images/<image_id>_<safe_name>
      docs/...
```

- **窗口隔离边界**：路径必须带 `(workspace_id, project_id, group_id)` 三维。同一项目映射多个群、或不同机器人的群共用项目时，各自拥有独立 cwd、`code/`、`output/`、`knowledge/`；同一个物理群仍只允许一个机器人映射。
- **路径来源**：新增/统一 `harness.workspace_root`（默认 `data/superagent-sessions`，对应 `HARNESS_HUB_SESSION_CWD`）；Go worker 与插件必须使用同一根目录约定；`workspace_id`、`project_id`、`group_id` 各路径段做与插件 `safePathSegment` 对齐的校验/清洗，非法值跳过并记录日志，不允许 `..`、`/`、`\` 等。
- **同步 worker**（Go 后台协程，类似 `groupfiles.Worker`）：
  - 启动时全量扫描一次；之后定时（如 1–5 分钟）触发增量同步；按活跃项目的 `project_groups` 映射逐窗口同步，而不是只按项目同步；
  - 按 `(workspace_id, project_id, group_id)` 加互斥锁，避免并发写同一窗口资料区；
  - **files/**：查询**当前窗口群** `status=downloaded` 的 `message_files`，按内容寻址 `local_path` 硬链接到目标（跨盘/失败回退复制）；目标名 `<file_id>_<sanitized_file_name>`，保留扩展名；已有相同 sha256 的路径跳过；数据库里删除/移除映射的旧文件做清理（可配置保留期）；
  - **docs/ 与 code/（按需拉取 + Git 代理）**：后台 worker 不再预同步或定期更新云文档与代码仓库，只在 `manifest.json` 索引 `files/`、`images/`；云文档经 MCP `list_project_docs`/`search_project_docs` 查清单后由插件本地工具 `download_project_doc` 下载到 `knowledge/docs/`；代码仓库改为 Go 内置 **Git Smart HTTP 凭证代理**（`/gitproxy/repo`）：插件用 `/internal/knowledge/repo/proxy-url` 取的短期代理令牌配置本地 `origin`，沙箱内直接原生 `git clone/fetch/pull/checkout/merge/push`；代理校验 scope 令牌后流式转发到上游（https/http 注入 Token，ssh/本机路径用子进程桥接），receive-pack 层做仅分支/禁删分支/受保护分支策略（`repo_protected_branches`，项目弹窗可填 main,master）与审计日志（管理端 /api/gitproxy/audits + 项目卡片审计弹窗）；git:// 不支持，保存与代理提示改用 https/ssh；真实 git 凭据不出 Go。
  - **code/**：当 `repo_url` 非空时，用 `git` CLI 在窗口 cwd 的 `code/` 初始化/更新独立工作副本：
    - 首次：`git clone --depth 1 [--branch <ref>] <repo_url> <dest>`（`ref` 为提交哈希时回退到 `git init` + `git fetch --depth 1 origin <ref>` + detach checkout），禁用 hooks（`-c core.hooksPath=`/临时空目录），`GIT_TERMINAL_PROMPT=0`，不经过 shell，`exec.Command` 传参数；配置 `repo_path` 时校验子目录存在并用 sparse-checkout 只保留该子树；
    - 后续：`git -C dest remote set-url origin <repo_url>` + `git fetch --depth 1 origin <ref|HEAD>` + `git reset --hard FETCH_HEAD`（或 `checkout --force`）+ 应用 `repo_path` sparse-checkout；`repo_url` 变化则清空重克隆；已有本地修改时不强制覆盖，记录冲突状态交给任务处理；
    - 超时（如 5 分钟）与大小上限（总工作区可配，如默认 2GB）；失败保留上一次副本，不删除已有资料；
    - 不做平台适配器，错误原样截取 stderr 写入 `.sync.json` / 日志；
  - **images/**：见 5.3 的图片入库；下载完成后投影到当前窗口的 `knowledge/images/`；
  - **manifest.json**：每条资料给模型可读的索引：`path`（相对当前窗口 cwd，如 `knowledge/files/f123_接口设计.md`，由 Go 计算）、`kind`、`name`、`source`（msg/file/image/repo/doc）、`msg_id`、`group`、`sender`、`ts`、`sha256`、`size`；模型先读 manifest 再决定读哪个文件。
- **安全与清理**：
  - 所有目标路径必须落在对应窗口目录/资料区根内，清洗文件名（去掉 `/ \ : * ? " < > |` 等）、截断长度；
  - 使用临时目录 + rename 原子替换，避免模型读到半截文件；
  - 受管窗口记录在 `.projectworkspace-managed.json`（按 workspace/project/group），映射移除或项目删除时删除对应窗口目录；归档项目保留目录不更新；
  - `knowledge/` 位于窗口 cwd 内，使用 `workspace-write` 时模型技术上可写，靠提示词声明只读 + worker 按数据库/哈希重同步修复；需要强隔离时再改为外置只读区/ACL。
- **项目配置里的「沙箱/工作区」关系**：开启 `workspace-write` 后，模型只能写自己窗口的 `projects/<workspace_id>/<project_id>/<group_ref>/` 和私有临时目录；群文件/文档/图片资料放在该窗口的 `knowledge/`，不需要放开 `files.root`、整个代码仓目录或系统其它路径。

### 5.3 图片入库与查看

当前缺口：sync 只把 `file` 消息段落 `message_files`；`messages.images` 只有 URL 与 `image_ids`，没有本地副本，也没有项目图片列表/查看入口。

- **入站**：sync 解析消息的 `image` 段，写入新表 `message_images`（或扩展 `message_files` 增加 `kind`），字段：`workspace_id / group_id / message_id / asset_index / url / image_id(sha256+size) / mime / size / local_path / status / width / height / sender / ts`；唯一键 `(workspace_id, group_id, message_id, asset_index)`。
- **下载 worker**：复用 `files.root` 内容寻址存储（`file://`/http URL/白名单本地临时路径，8MB 上限、超时、重试）；下载成功回填 `local_path/sha256/status`；`image_notes` 已有的文字描述保留，可在 manifest 里附带。
- **投影**：当前群窗口的 `knowledge/images/<image_id>_<safe_name>`，manifest 记录所属消息 `msg_id`、发送人、时间。
- **模型查看**：
  - 先确认 DSH 原生 read/文件工具能否把图片文件作为图像内容送给模型；能则直接读 `knowledge/images/...`；
  - 若不能，保留 MCP `view_image`，但改为支持 `scope + image_id`（服务端校验图片属于当前 scope 的群/项目并从本地副本返回 `ImageContent`），不再依赖平台 URL 或全局 `image_local_dirs`；
  - MCP 图片工具只做“看图”，不再承担列表/检索职责（搜索由 `search_project_messages` 结果或 manifest 提供）。

### 5.4 MCP 聊天查询

在 `mcpserver/knowledge.go` 注册两个工具，`knowledge.Service` 增加对应方法，接口保持不变（`project_id / workspace_id / group_id` 由 `scope` 反查并校验，模型不能传范围参数）。

#### `search_project_messages`

入参：

```json
{
  "scope": "r3",
  "query": "鉴权",              // 可选；留空表示按时间倒序列出
  "group": "g8",                // 可选；为兼容保留，只能传当前 scope 所属群短号，其他群拒绝
  "from": 1765000000,           // 可选，秒级时间戳
  "to": 1767000000,             // 可选
  "limit": 30,                  // 默认 30，上限 100
  "cursor": ""                  // 可选，分页游标（基于 (ts,id)）
}
```

出参：

```json
{
  "messages": [
    {
      "msg_id": "m456",
      "group": "g8",
      "group_name": "研发群",
      "sender": "张三",
      "ts": 1766000000,
      "snippet": "……鉴权改成 token 校验……",
      "reply_to": "m450",
      "attachments": [
        { "file_id": "f123", "file_name": "接口设计.md", "path": "knowledge/files/f123_接口设计.md" },
        { "image_id": "i88", "file_name": "截图.png", "path": "knowledge/images/i88_截图.png" }
      ]
    }
  ],
  "count": 1,
  "next_cursor": ""
}
```

实现要点：

- `state` 的 `SearchProjectMessages` 以 `(project_id, workspace_id, group_id)` 精确校验映射并查询：只查当前 scope 所属群的 `messages`，不再跨项目映射群聚合；`content ILIKE '%query%'`（v1），`query` 为空时只按时间倒序；时间范围用 `ts BETWEEN`；排序 `ts DESC, id DESC`；游标按 `(ts,id)`；
- 发送人名字从 `members` 表按 `(workspace_id, group_id, user_id)` 取 `name/display_name`，缺省回退脱敏称呼；
- `group` 参数若提供，用群短号解析后必须等于当前 scope 的 `(workspace_id, group_id)`，否则拒绝；
- 附件查询：按命中的消息和当前群查 `message_files` / `message_images`，只返回短 ID、文件名与窗口相对路径 `knowledge/...`；
- 性能：已有 `(workspace_id, group_id, ts)` 索引；数据量大时再启用 `pg_trgm` GIN 索引或 FTS，不在本版强制；
- 跨机器人同群按现有映射（同一物理群只允许一个 super agent）天然不重复；如未来放开再按平台 message_id 去重。

#### `get_message_context`

入参：`{ "scope": "r3", "message_id": "m456", "before": 10, "after": 10 }`

- `message_id` 必须是短号 `m<id>`；服务端校验该消息属于当前 scope 对应的群窗口；
- `before`/`after` 各自默认 10、上限 20；
- 返回目标消息及同群时间相邻消息（含发送人、ts、reply_to、附件摘要）；目标消息不存在、跨群或跨项目一律拒绝。

#### 权限与提示词

- 根会话 `scope = r<group_settings.id>`，子代理 `scope = t<tasks.id>`，复用现有 `Resolve`；聊天工具与文件工具共用同一套解析，所有文件/图片/附件/搜索都限定到 `(workspace_id, project_id, group_id)`；
- 插件提示词（`plugins/superagent/index.js` 根会话、任务子代理、查询子代理）更新：
  - 历史聊天/谁说过什么/找某轮讨论：调用 `search_project_messages`（只覆盖当前群），需要上下文再调用 `get_message_context`；
  - 群文件、文档、图片、代码：先读当前 cwd 下的 `knowledge/manifest.json` 找路径，直接用本地文件工具读，**不要**再通过 MCP 反复读文件；
  - 保留 `list/search/read_project_file` 工具作为兼容/降级入口（或逐步标记 deprecated），`view_image` 按 5.3 保留或改造；
  - 根会话的静态角色与规则通过 DSH `systemPrompt.section`（`superagent:root-rules`，仅对群窗口根会话生效）注入，不再随每轮用户消息重复发送；每轮用户消息只包含进行中任务、会话身份、群任务指令、发起人和群友正文等动态上下文。

### 5.5 Harness 沙箱

- 沙箱是 **DSH 自带能力**（`permissionPresets` / `DSH_PERMISSION_MODE`，模式 `read-only` / `workspace-write` / `danger-full-access`），不是 good-review 自己实现的机制。
- good-review 已有配置入口：`config.yaml` 的 `harness.sandbox_mode`（按平台配置 `windows` / `linux`，也兼容单值写法；Linux 默认 `workspace-write`，Windows 默认 `danger-full-access`），经 `harness/manager.go`、`harness/env.go` 注入；插件 `ensureSessionPreset` 对新会话和恢复的旧会话调用 `permissionPresets.setPreset`。
- 落地方案：
  - 非 Windows 平台（Linux/macOS）：默认 `workspace-write`（取 `sandbox_mode.linux`）；
  - Windows：默认 `danger-full-access`（取 `sandbox_mode.windows`）；`workspace-write` 给工作区写 ACL 完整性标签需要 `SeSecurityPrivilege`，未提权进程拉起 DSH 会导致 pwsh 等工具 `SANDBOX_PREPARATION_FAILED`，需先实测当前部署账号是否具备权限（提权/授予策略），否则保留 `danger-full-access` 并依赖 `knowledge/` 只读约定与提示词约束；
  - 修改 `sandbox_mode` 后需**重启 harness 进程**（环境变量在拉起时注入，在线实例复用不会热更新）；
  - 主程序启动时不再按插件指纹自动重启在线 DSH（在线直接复用）；更新插件并重启用手动脚本 `restart_harness.bat`（等价 `scripts/start_harness.ps1 -Restart`）：先请求 `/channel/shutdown`（失败按端口结束进程树），再更新 profile 插件并拉起；重启后会话按持久化 `harness_session_id` 恢复、cwd 仍是原项目目录，保持工作区亲和性；
  - 后续可将计划/查询子代理设为 `read-only`，执行子代理 `workspace-write`（插件已有 `permissionPresets.setPreset` 能力）；
  - 上沙箱前验证：MCP 回环调用、本地文件读写、pwsh 执行、任务产物写入项目 workspace 均正常。

### 5.6 根目录与长期亲和性

- **沙箱没有常驻容器实例**：DSH 的 `workspace-write` 是每次 bash/pwsh/文件工具调用时按会话 workspace 约束写权限。所谓长期亲和性 = **会话持久化 + 会话 cwd 固定**：
  - 根会话按 `(workspace_id, group_id)` 持久化 `harness_session_id`，重启后 `resume` 同一个会话，cwd 仍是该群窗口目录；
  - 子代理由 `subagent` spawn 从父会话派生，默认继承父会话 cwd；子代理自己的目录值随 continuation/restart 保留；
  - Windows ACL 的 workspace 写授权 SID 由 workspace 路径确定性生成，standing ACE 跨会话/进程重启复用；
  - 因此只要窗口目录路径不变，下载/检出到 `projects/<workspace_id>/<project_id>/<group_ref>/` 的文件在 3–4 小时内（包括 harness 重启后）都还在，模型继续在同一目录改代码。
- **根目录布局**：`harness.workspace_root` 唯一，下面按「机器人 × 项目 × 群」分窗口，每个窗口内装齐三类目录：
  - `projects/<workspace_id>/<project_id>/<group_ref>/`：会话 cwd，内含 `code/`（可写代码工作副本）、`output/`（任务产物）、`knowledge/`（Go 同步资料区，按只读约定使用）；
  - 未关联项目的群沿用 `groups/<workspace_id>_<group_ref>/` 兜底。
- **并发改代码**：默认群窗口级共享目录，适合该群串行任务；若同一窗口同时有多个任务改代码，给任务子代理显式传 `cwd = <窗口目录>/tasks/<task_id>/`（`startActivation` 支持可选 `cwd`），目录内放独立 clone/copy。不要用 linked git worktree 作为任务目录（`.git` 在 workspace 外，Windows 下子进程不认 `additionalWritableRoots`），除非把 `.git` 放进任务目录或额外授权。
- **目录稳定性与迁移**：已有会话的 cwd 在创建时写进会话头/日志，改 `workspace_root` 或移动项目/窗口目录不会让旧会话自动跟随；从旧 `projects/<project_id>/` 布局切到三维窗口布局后，开发阶段直接丢弃旧会话：数据库升级到 v22 时一次性清空旧 `harness_session_id`，插件下次收到群消息时按新窗口重建根会话；worker 同步时同时清理旧二维 `projects/<project_id>/` 与根 `knowledge/` 目录。v23 把群目录段改为群短号 `g<groups.id>`（如 `g12`）时同样清空旧会话映射，并由 worker 把旧平台 `group_id` 目录整体改名迁移到群短号目录。
- **清理**：`tasks/<task_id>/` 按保留期清理（如成功/取消后保留 24–72 小时，期间可继续改）；群映射移除或项目删除时清理对应窗口受管目录，归档项目保留目录不更新。

## 6. 实施阶段

### Phase 1（核心）

- [x] `state.ProjectKnowledgeConfig` 增加 `repo_url`（及预留 `repo_ref`/`repo_path`），`normalizeKnowledge` 校验、前端项目弹窗与卡片、类型与语言包、单测/e2e；
- [x] 新增 `projectworkspace` 包：`files/` 投影（群文件硬链接/复制 + manifest）、`docs/` 投影（已升级为 `object_storage` 云对象存储同步）、`code/` git 同步（`repo_url`）、增量与清理、状态文件；
- [x] 配置/约定统一 `harness.workspace_root`（经 `config` → `app/build.go` → `harness.Options.SessionDir` → 插件 `HARNESS_HUB_SESSION_CWD`）与群窗口路径；实现 `projects/<workspace_id>/<project_id>/<group_ref>/{code,output,knowledge}` 布局；
- [x] 窗口隔离：`projectworkspace` worker 按活跃 `project_groups` 映射逐 `(workspace_id, project_id, group_id)` 同步；state 投影/消息查询、MCP 搜索/附件/文件/图片查看均按当前 `(workspace_id, group_id)` 收口；
- [x] MCP 聊天查询：`state` 搜索/上下文方法 + `knowledge.Service` + `mcpserver/knowledge.go` 工具注册 + 单测；
- [x] 插件提示词更新（聊天走 MCP、资料读 `knowledge/`），保留文件 MCP 工具兼容；
- [x] 沙箱：在目标部署环境实测 `workspace-write`；Linux 默认已启用 `workspace-write`，Windows 默认 `danger-full-access` 并记录所需权限前提；
- [x] 重启策略：主程序启动只复用/拉起不自动更新插件重启；提供手动重启脚本 `restart_harness.bat`（`scripts/start_harness.ps1 -Restart`）完成停旧 DSH → 更新 profile 插件 → 重新拉起。

### Phase 2（图片）

- [x] `image` 消息段入站表与图片下载 worker（内容寻址、去重、重试）；
- [x] `knowledge/images/` 投影 + manifest 关联消息与描述；
- [x] 验证 DSH 原生读图；如不支持，改造 `view_image` 支持 `scope + image_id`。

### Phase 3（可选优化）

- [x] `repo_ref` / `repo_path` UI 暴露与同步；
- [x] 项目级仓库凭据 `repo_credential`（HTTPS Token / SSH 私钥）：项目弹窗配置、管理端脱敏返回、worker 按项目注入 git 鉴权；
- [x] 文档来源去本地目录化：弃用 `local_docs`，改为 `object_storage`（阿里云 OSS / MinIO / S3），SigV4 鉴权、AK/SK 测试连接、SK/STS 与 git Token/私钥 AES-256-GCM 加密落库（密钥 `credential_encryption_key` / 环境变量 `GOOD_REVIEW_CREDENTIAL_ENCRYPTION_KEY`，回退 `jwt_secret`），并提供 MCP `list_project_docs` / `search_project_docs` / `read_project_doc` 供云 harness 实时读取；
- [ ] 聊天检索 `pg_trgm`/FTS/embedding（RAG 仍独立评估，不在本计划内）；
- [ ] 按任务阶段分配沙箱权限（计划/查询只读、执行可写）。

## 7. 验收标准

1. 项目配置能保存/展示/回显 `knowledge.repo_url`，非法 URL 被拒绝；
2. 配置 repo_url 后，`projects/<workspace_id>/<project_id>/<group_ref>/code/` 出现仓库工作副本，更新仓库后能增量同步；失败不破坏已有副本并可在日志/状态看到原因；
3. 群文件/本地 docs 同步到当前窗口的 `knowledge/files|docs/`，manifest 含来源消息、发送人、时间与相对当前 cwd 的路径（`knowledge/...`）；模型提示词指引读本地文件而不是反复调 MCP；
4. 根会话与子代理通过 `search_project_messages` 只能检索当前 scope 所属群的聊天（支持时间/关键词/分页），通过 `get_message_context` 取同群上下文；跨项目/跨群 `scope`、`m<id>`、`g<id>` 越权被拒绝；
5. 同一项目映射多个群时，各自 `projects/<workspace_id>/<project_id>/<group_ref>/` 的 `code/`、`output/`、`knowledge/` 与 MCP 查询/附件/图片完全隔离；聊天结果附件路径为 `knowledge/...`，模型可直接本地读取；
6. 在支持的环境用 `workspace-write` 启动 harness，pwsh/文件工具/MCP/产物写入当前窗口目录正常；Windows 记录所需权限前提；
7. RAG 相关配置/代码不新增（保持现有 `rag` 校验不变，不做实现）。

## 8. 风险与待确认

- **私有仓库鉴权**：已支持在项目配置中按项目保存 `repo_credential`（HTTPS Token / 无口令 SSH 私钥），管理端只回显是否已配置；未配置时仍沿用系统 git credential helper / SSH agent。`repo_url` 中不应出现明文密码/token。Token/私钥与对象存储 SK/STS Token 均以 `enc:v1:` AES-256-GCM 密文保存在数据库 `projects.knowledge` JSON 中，加密密钥来自 `secret.yaml` 的 `credential_encryption_key`（或环境变量 `GOOD_REVIEW_CREDENTIAL_ENCRYPTION_KEY`，留空回退 `jwt_secret`）。注意：加密密钥一旦更换，旧密文将无法解密，需在项目配置中重新填写各密钥；仍需保护密钥配置与数据库备份的访问权限。
- **仓库体积**：大仓库全量 clone 会占空间；v1 用浅克隆 + 总大小上限，必要时只拉取 `repo_path`/摘要。
- **图片查看能力**：需实测 DSH 原生 read 工具是否返回图像内容，决定是否保留 `view_image`。
- **Windows 沙箱**：`workspace-write` 的 ACL 权限前提需在真实部署账号下验证；暂不能开启时维持 `danger-full-access`，并明确风险。
- **工作区被模型修改**：`knowledge/` 位于窗口 cwd 内，靠提示词约定只读 + worker 按数据库/哈希重同步修复；必要时后续把资料区做外置只读挂载/权限隔离。
- **工作区路径一致性**：Go worker 与插件必须使用同一 `session_dir` 与 `projects/<workspace_id>/<project_id>/<group_ref>/` 命名规则，集中常量化并加测试覆盖。
- **旧会话迁移**：从旧 `projects/<project_id>/` 切换后不保留旧会话；schema v22 升级时清空所有旧 `harness_session_id`，旧二维工作区目录在 worker 同步时清理，新会话按三维窗口目录重建。

## 9. 明确不做

- 不做 RAG / 向量库 / embedding 检索；
- 不做聊天记录全量落工作区（聊天只走 MCP 检索）；
- 不做 GitHub/GitLab/Gitee 等平台专有 API 适配器（统一走 git CLI）；
- 不把本计划与飞书云文档发布（产物发布）混在一起，产物上传仍走现有/后续 DocPublisher 计划。
