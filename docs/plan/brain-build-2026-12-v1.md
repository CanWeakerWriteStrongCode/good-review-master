# Brain Build：思维脑时间线与「前任记忆」计划 v1

> 状态：Draft
> 日期：2026-12
> 关联：[ADR-0003](../adr/0003-no-migration-chain.md)（建库只建最新版）、[domains/llm](../domains/llm.md)、[domains/speech](../domains/speech.md)、[domains/state](../domains/state.md)

## 1. 一句话

让机器人记住「哪个时间段、用哪颗脑、回过什么」，换脑之后能以自己的口吻吐槽前任，而记忆本身不随模型变化而丢失。

## 2. 背景与现状

核心想法：**记忆唯一，思维脑可变**。记忆层和模型层解耦，是当前记忆系统的主流方向（Letta 的 memory blocks、mem0 的抽取/检索分层、Zep 的时间知识图都属于这个思路）。本项目已经在「记忆原料」上有基础：消息台账、成员/群档案、群人格。缺的是**模型版本的归属**和**按时间的自述**。

现状里与这个计划直接相关的几点：

- 全局只有一个模型：`config.LLMConf` 的 `ModelName`。模型名在启动时被写进 `llm.OpenAIAdapter`，之后不再变化（`app/build.go` 的 `buildLLMClient`）。
- 配置支持热重载（`app/providers.go` 的 `provideConfigInformer`），但 `llm.model_name` 不在生效范围内，`warnRestartOnlyChanges` 也没有提示——改完模型名不生效，且没有告警。
- 提示词支持热重载（`providePromptObserver` → `workspace.Manager.ReloadPrompts`）。提示词属于「脑」的一部分，但目前不留任何版本痕迹。
- 回复链路：`speech.Generate` → `runReviewLLM` → `Reply` → `sendReply` → `recordSelfReply`。出站回复会写回 `messages` 表，但表里没有任何模型信息。
- 所有工作空间共用同一个 LLM 客户端（`workspace.Open` 里传给 `speech.NewRouter` 的 `m.llmClient`），所以「脑」是全局的，不是每群一个。

## 3. 术语

| 术语 | 定义 |
| --- | --- |
| 脑构建（brain build） | 一次可辨识的「思维脑版本」。身份 = 供应商 + 接口地址 + 模型名 + 温度 + top_p + 思考档位 + 全局提示词指纹。 |
| 脑任期（brain epoch） | 某个脑构建连续在职的时间段。构建不变、进程重启，仍算同一任期。 |
| 回复归属（attribution） | 每条出站回复记录它来自哪个任期/构建，并带上当时的模型名 `aimodel`。固定话术（如「我是备用号」）不属于任何脑，归属为空。 |
| 前任日记（predecessor notes） | 任期结束时，对该任期在某个群里说过的话做一次摘要，形成一段可注入的「自述」。 |

约定：**群人格不算脑构建身份**（它是群级配置，不是一个模型），但它是回复的附属信息，后续需要时可以再加归属字段。API Key、限速/熔断/超时、MCP 工具清单也不进身份——前两者是凭证与保护参数，后者是能力而不是脑。

## 4. 范围

本计划做三件事，按 A → B → C 顺序落地：

- A. 回复归属与时间线：每条 AI 回复能查到「哪颗脑、哪段任期」。
- B. 热切换：改 `config.yaml` 的模型字段即时生效，并自动结束旧任期、开启新任期。
- C. 前任日记与吐槽：任期结束时生成自述，注入 system prompt，让新脑知道「前任是谁、说过什么」。

明确不做（避免范围膨胀）：

- 跨实例/跨机器的脑时间线同步。
- 同一个进程内多颗脑并行（按群分配不同模型）。
- 向量库、图数据库级别的长期事实记忆——阶段 D 只做选型对比，具体引擎与落地另定。
- Web 面板直接编辑模型配置（仍以改 `config.yaml` 为准）。

## 5. 总体方案

```mermaid
flowchart LR
  cfg[config.yaml 热重载] -->|模型字段变化| switcher[llm.Switcher<br/>原子替换适配器]
  cfg --> registry[brain.Registry]
  pr[prompt_*.yaml 热重载] --> registry
  registry -->|build_key 变化| db[(brain_builds / brain_epochs)]
  gen[speech.Generate] -->|取当前任期| registry
  gen --> reply[Reply 携带归属]
  reply --> msg[(messages 出站行<br/>brain_epoch_id)]
  db --> block[前任档案块]
  block -->|追加 system prompt 尾部| gen
```

要点：

1. 「脑」是全局的，注册表 `brain.Registry` 只维护一份当前构建/任期。
2. 归属在**生成开始时**取一次并随 `Reply` 走到发送与落库。换脑瞬间的在途请求仍归旧脑，语义正确。
3. 记忆表与模型无关：换脑只改变注入的提示词块，不改写历史记忆。
4. 长期记忆将来接在 `brain_epochs` / 群维度笔记之上，不推翻当前结构。

## 6. 数据模型

`state/schema.go` 新增两张表，`messages` 增加一列；`schemaVersion` 从 19 升到 20。

```sql
CREATE TABLE brain_builds (
  id               INTEGER PRIMARY KEY AUTOINCREMENT,
  build_key        TEXT NOT NULL UNIQUE, -- 规范化后的身份哈希
  provider         TEXT NOT NULL DEFAULT '',
  model            TEXT NOT NULL DEFAULT '',
  reasoning_effort TEXT NOT NULL DEFAULT '',
  temperature      REAL NOT NULL DEFAULT 0,
  top_p            REAL NOT NULL DEFAULT 0,
  prompt_digest    TEXT NOT NULL DEFAULT '',
  first_seen_at    INTEGER NOT NULL,
  last_seen_at     INTEGER NOT NULL
);

CREATE TABLE brain_epochs (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  build_id     INTEGER NOT NULL,
  alias        TEXT NOT NULL DEFAULT '', -- 上位时的展示代号快照
  started_at   INTEGER NOT NULL,
  ended_at     INTEGER NOT NULL DEFAULT 0, -- 0 表示当前在职
  end_reason   TEXT NOT NULL DEFAULT '',   -- startup / config_reload / prompt_reload
  summary      TEXT NOT NULL DEFAULT '',   -- 全局自述（不引用具体群聊内容）
  summary_at   INTEGER NOT NULL DEFAULT 0
);

-- messages 增加：
-- brain_epoch_id INTEGER NOT NULL DEFAULT 0（仅出站 AI 回复非 0）
-- aimodel        TEXT NOT NULL DEFAULT ''（仅出站 AI 回复非空，存当时的模型名/代号）
```

设计说明：

- `build_key` = sha256(provider | api_base | model | temperature | top_p | reasoning_effort | prompt_digest)。**不含** API Key、限速/熔断、群人格。
- `prompt_digest` 对合并后的 `PromptConfig` 做规范化序列化（键排序）后哈希，不直接哈希 YAML 文本——注释和键顺序变化不应该产生伪新脑。
- 任期按「当前构建连续在职」划分。同一构建跨重启延续同一任期；构建变化时结束旧任期、开启新任期。进程离线的时间算给上一个构建，不单独建「离线」区间。
- 崩溃可能在库里留下多个 `ended_at = 0` 的行；启动时只保留与当前构建一致的那一行，其余补上结束时间。
- 前任日记按群隔离：阶段 C 增加 `brain_epoch_notes(epoch_id, workspace_id, group_id, summary, created_at)`，避免把 A 群的聊天内容带进 B 群的提示词。全局 `summary` 只写「这一任整体什么风格」这类不含正文的概括。
- `aimodel` 与 `brain_epoch_id` 并存，而不是二选一：`aimodel` 让每条消息自带「谁说的」，面板/排查/导出不用连表；`brain_epoch_id` 表达「连续在位的时间段」，静默期和 A→B→A 的来回切换只有任期表能表达。二者都只写在出站 AI 回复上。
- **不依赖 OneBot 12 协议承载归属。** 协议只在「本进程 ↔ AstrBot 桥接插件」之间生效：入站事件由插件按标准字段重建，用户消息本来就没有模型概念；出站 `send_message` 里插件只读 `message/detail_type/group_id/user_id/self_id`，多带的字段会被静默忽略，QQ 侧也不会回传。插件默认还不回传机器人自己的消息（`forward_self_messages=false`）。所以 `aimodel` 以本地消息模型/落库为准；将来若要给面板或第三方消费者看，再按项目现有的扩展字段风格（如 `qq.aimodel`）加在出站动作上，并同步改插件，不作为本期前置。

**破坏性变更**：项目处于早期开发阶段，`state.db` 里的老数据允许直接删除。按 ADR-0003 只建最新版表结构，`schemaVersion` 升到 20 后删掉旧库重启即可，不做迁移链、不保留备份，也不需要在发布说明里提示升级。

## 7. 分阶段实施

### 阶段 A：回复归属与时间线（改动面：中）

目标：不依赖热切换也能成立——每次启动就是一个新的观察点。重启换模型后，时间线自动断开。

1. `conversation.Message` 增加 `BrainEpochID` 与 `AIModel`；`state/messages.go` 的 `SaveMessage` 读写这两列；只在 `recordSelfReply` 写入出站回复时赋值，固定话术留空。
2. 新增 `state/brain.go`：
   - `EnsureBrainBuild`（按 `build_key` 查或建）
   - `OpenBrainEpoch` / `CloseBrainEpoch` / `RecoverOpenEpochs`
   - `CurrentBrainEpoch`、`ListBrainTimeline`
   - 全部挂在 `state.Store` 上（全局表，不带 workspace 分区）。
3. 新增包 `brain/registry.go`：
   - 输入：`config.Snapshot`、`*config.PromptConfig`。
   - `EnsureCurrent(reason)`：算指纹 → 确保构建 → 对比当前任期 → 同构建续期、不同构建关旧开新。
   - `Current()`：返回 `Attribution{EpochID, BuildID, Alias, Model}`，内部缓存，不加锁读快路径。
   - 阶段 A 只在两处调用：进程启动、提示词热重载后。模型名修改仍需要重启，并把 `llm.model_name` 补进 `warnRestartOnlyChanges` 的告警列表（先消除「改了没生效还没提示」的坑）。
4. `speech/generate.go` 的 `Generate` 在调模型前取一次归属，写入 `Reply`；`speech/deliver.go` 的 `recordSelfReply` 落库时带上。兜底话术与 `SayFixed` 归属为 0。
5. `workspace.Open` 给 Router 注入注册表（沿用 `SetStore` / `SetSendLedger` 的 setter 风格，不引 wire 环）。
6. 日志：启动时打一行「当前思维脑 #epoch（构建 #build，model=…，提示词指纹=前 8 位）」，换任期时打一行切换日志。

验收：触发一次回复后，`messages` 出站行的 `brain_epoch_id` 与当前任期一致；重启同配置后任期不变，重启改配置后产生新任期。

### 阶段 B：热切换（改动面：中）

目标：改 `config.yaml` 的模型字段，几秒内换脑，不重启。

1. 新增 `llm/switcher.go`：实现 `llm.Client`，内部 `atomic.Pointer` 持有真正的客户端，`Swap` 原子替换。在途调用继续用旧适配器跑完。
2. `app/build.go` 把 `buildLLMClient` 拆成可复用的构造函数；`app/providers.go` 提供 `*llm.Switcher`，启动时包住初始客户端。
3. `provideConfigInformer` 增加第二个事件处理：比较新旧配置里影响客户端的字段（provider、api_key、api_base、model_name、temperature、top_p、reasoning_effort），有变化就构造新客户端并 `Swap`，然后调用 `registry.EnsureCurrent("config_reload")`。
4. 提示词监听回调从裸的 `manager.ReloadPrompts` 改为闭包：先 `ReloadPrompts`，再 `registry.EnsureCurrent("prompt_reload")`。
5. 维持现状的部分：限速、熔断、超时仍然只在启动时生效（有状态，已有告警）；换客户端后限速器计数重置，在日志里说明。
6. 测试模式（FakeLLM）不参与切换：注册表照常记录，`Swap` 不启用。

验收：在本地 llama.cpp 两套模型间来回改 `config.yaml`，日志出现换脑；新回复归入新任期，旧任期 `ended_at` 被补上。

### 阶段 C：前任日记与吐槽（改动面：中大）

目标：新脑知道自己有前任，能自嘲/吐槽；记忆按群隔离。

1. 任期关闭时触发后台摘要（不阻塞回复链路）：
   - 取该任期在某个群的出站回复（`messages` 按 `brain_epoch_id` + `group_id` 过滤），只处理回复数 ≥ 10 的群，单任期最多 20 个群。
   - 用 `SingleChat`（无工具、不带思考档位）生成不超过 300 字的「前任自述」，写入 `brain_epoch_notes`；全局 `summary` 只写风格概括。
   - 摘要失败只记日志；启动时扫描「已结束、有回复、无摘要」的任期补做，每任期每进程最多重试一次。
   - 摘要由**接手的新脑**执行一次，而不是持续由活跃脑写记忆；如后续发现质量随构建波动，再考虑独立 `brain.archive` 配置。
2. 提示词注入：`speech/prompt.go` 增加「档案块」拼装，追加在 system prompt **尾部**（人格 → 正文 → 档案），把前缀缓存失效范围压到最小。调用点在 `dispatch.go`、`batch.go`、`proactive.go`；离线评测 `tests/eval` 传空块，保证线上/评测提示词可对照。
3. 档案块内容（示例）：

   ```
   【我的版本档案】
   你当前是第 5 任思维脑（构建 #7，代号：毒舌一号），2026-12-11 14:00 上线。
   上一任（代号：老好人，12-01～12-11）在本群留下的自述：……
   更早的两任：……
   你可以用「上一版的我」「以前的我」自称并吐槽，但不主动报出底层模型、供应商或接口地址；被直接问到时点到为止。
   ```

4. 配置只加一项，其它参数先用常量，避免一开始就铺开：

   ```yaml
   brain:
     alias: "毒舌一号"   # 当前脑的展示代号；空则自动用「model 简称#构建号」
   ```

   操作流程：改 `llm.model_name` 和 `brain.alias` 一起改，热重载后自动换任期。
5. 管理端（可选，不阻塞验收）：`GET /api/brain/timeline` 返回当前任期与历史（构建、任期起止、回复数、自述）；面板加一个「思维脑」只读页。

验收：连续切换两套模型后，问机器人「你以前说话是不是更毒」能引用前任自述；问「你是什么模型」不泄露供应商/接口；档案块计入 system prompt 后前缀缓存只在换任期时失效一次。

### 阶段 D：长期记忆（两条路线，选型待定）

本计划只建立时间轴与自述。真正的「记住人和事」有两条路线，**具体选型放到 A/B/C 落地后再定**；两条路线都通过一个薄适配层接入，业务代码不直接依赖具体引擎。

#### D1 自建路线（默认兜底）

1. 先在 SQLite 上做结构化档案 + FTS5 检索（无新服务）。
2. 需要语义召回时，再用本地 embedding（llama.cpp 已具备条件）。
3. 优点：无新中间件、完全可控；缺点：抽取、合并、召回评测都要自己写。

#### D2 外置打包记忆服务（中间件可自由加）

如果模板要复用给公司内部多个项目，优先评估「装一次、REST/MCP 接入」的独立记忆服务：

| 方案 | 许可 | 部署形态 | 它替你做什么 | 主要代价 |
| --- | --- | --- | --- | --- |
| **Hindsight** | MIT | 单 Docker（内置 Postgres）或外接 Postgres；有 Helm 与控制台 | retain / recall / reflect；语义 + BM25 + 图 + 时间多路检索与重排；支持 25+ 模型（含 Ollama / llama.cpp / OpenAI 兼容）；REST + MCP | 项目较新；benchmark 为厂商及合作方口径；租户与细粒度权限需自行验证/封装；无原生事实有效期 |
| **Memobase** | Apache 2.0 | Docker：FastAPI + Postgres + Redis | 用户画像 + 事件时间线；批量缓冲降低 LLM 成本；时间感知检索；有 Go / Python / Node SDK 与 MCP | 偏「用户画像记忆」，通用知识记忆较弱；社区较小，组织级多租户需验证 |
| **mem0** | Apache 2.0 / 商业托管 | Python 服务 + Postgres/pgvector，或库 + Qdrant | 每轮事实抽取、user/agent/run/app 作用域、混合检索；社区最大 | 写入有损、每轮 LLM 成本；无真正有效时间窗；benchmark 有争议 |
| **Redis Agent Memory** | 商业（Redis Iris） | Redis Cloud 托管，或自管 K8s | 会话记忆 + 长期事实；共享命名空间；审计/来源追踪/PII 遗忘；OAuth/JWT；REST/MCP | 付费且计价不公开；原开源 Agent Memory Server 已停止维护 |
| **Graphiti / Zep** | Apache 2.0 引擎 / 商业托管 | Graphiti 需图库（FalkorDBLite / Neo4j）；Zep CE 已废弃 | 双时间事实（`valid_at/invalid_at`）、审计级时间真相 | 图库运维；不是单容器打包服务 |
| **Cognee** | Apache 2.0 | 可内嵌（SQLite/LanceDB/Ladybug）或自管 | 图构建管线、多种检索模式，偏知识库型记忆 | 聊天记忆公开评测少；管线较重 |
| **托管云记忆** | 商业 | Bedrock AgentCore Memory / Vertex AI Memory Bank / Azure | 零运维、自带部分合规能力 | 数据出域、厂商锁定 |

选型倾向（届时按 PoC 结果定）：

- **首选对比 Hindsight 与 Memobase**：前者最像通用记忆服务，后者最偏用户画像且 Go SDK 最顺。
- 公司已有 Redis 且愿意采购时，再评估 **Redis Agent Memory** 的企业治理能力。
- 只有在需要「事实随时间失效、可回溯某天真相」时，才把 **Graphiti** 作为引擎候选。
- **mem0 只做对照实验，不作为唯一真相源**；Letta 是 agent 运行时，不单独引入。

#### D3 接入约定（两种路线都适用）

1. **业务只认 REST/MCP**：Bot 只调 `remember / recall / forget`，引擎可替换。
2. **原始事件自留**：即使外部服务做抽取和摘要，聊天原文仍落在自己的事件表，换引擎或改抽取 prompt 时可重建。
3. **Brain Build 作为元数据**：每次写入带 `build_id / aimodel / group_id`，召回时可按「哪个时期的我」过滤。
4. **治理包一层**：租户/群映射、ACL、保留期、删除权、来源追溯、注入防护，不指望引擎全包。

#### D4 选型 PoC 口径

用 200–500 条真实群聊、20 个问题，对比 Hindsight / Memobase（必要时加 mem0）：召回正确率、单次 P95 延迟、每轮成本、中文检索效果、删除与隔离行为。预计 2–3 天，结果单独汇报，不混入单测/冒烟口径。

「时间段」这个需求已经被 `brain_epochs` 满足，不需要为此上图数据库。

## 8. 测试与验证

报告时区分四类，不混口径：

- 单测：`build_key` 规范化与稳定性（顺序、注释不敏感；模型/提示词变化敏感）；任期开合与崩溃恢复；`Switcher` 并发换客户端时的在途调用；档案块拼装位置。
- 状态层测试：新表建表、`SaveMessage` 写归属、时间线查询、补摘要扫描。
- e2e（Playwright API + FakeLLM）：注入消息触发回复，断言出站消息带 `brain_epoch_id`；改 fixture 配置触发换任期，断言时间线两段；`/api/brain/timeline` 鉴权与返回结构。
- 真机 + 真实模型：本地 llama.cpp 两套模型来回切换，核对日志、时间线、前任自述口吻、以及「不泄露模型名」的提示词约束；观察换任期后首次请求的缓存命中率归零一次。

## 9. 风险与取舍

| 编号 | 风险 | 处置 |
| --- | --- | --- |
| R1 | `state.db` 升版需删库重建，历史消息丢失 | 早期阶段可接受：直接删库重建，不写迁移、不备份、不保留旧版本兼容 |
| R2 | 每次换任期，system prompt 变化导致首个请求前缀缓存失效 | 档案块追加在尾部，把失效范围压到最小；这是换脑的必要成本 |
| R3 | 提示词微调也会产生新构建/任期，时间线变密 | 保留 `prompt_digest`，在时间线里标注「同型号，提示词修订」；不合并不同行为版本 |
| R4 | 换客户端时限速/熔断状态重置 | 维持「保护参数只启动生效」的现状并打日志；不在本计划改造成有状态热迁移 |
| R5 | 摘要把 A 群内容带进 B 群提示词 | 前任日记按 `(workspace, group)` 隔离；全局只留不含正文的风格概括 |
| R6 | 换脑瞬间的回复归属错误 | 在 `Generate` 入口取一次归属并随 `Reply` 传递，不按发送时刻现取 |
| R7 | 提示词要求不报模型名，但模型仍可能说漏 | 档案块写死约束 + 真机用例验证；内部台账仍记真实模型，便于排查 |
| R8 | 误把 OneBot 12 当成归属的承载/回传通道 | 归属以本地消息表为准；入站没有模型概念，出站扩展字段会被当前桥接忽略。只有出现明确消费者时才加协议扩展并同步改插件 |
| R9 | 外置记忆服务带来厂商锁定、数据出域或 benchmark 口径偏差 | 业务只经 REST/MCP 薄适配层接入；原始事件始终自留；选型前用自有语料做 PoC；敏感数据优先自托管 |

## 10. 待决项（编号 + 推荐默认）

| 编号 | 问题 | 推荐默认 |
| --- | --- | --- |
| D1 | 脑构建身份是否包含全局提示词 | 包含；提示词变了就是不同的脑 |
| D2 | 群人格是否进身份/归属 | 不进身份；阶段 C 可按需在出站行补 `persona_keyword` |
| D3 | 同一构建跨重启是否合并任期 | 合并；只有构建变化才断开 |
| D4 | 归属存哪里 | `messages` 出站行同时加 `brain_epoch_id` 和 `aimodel`；`send_ledger` 只管幂等不动 |
| D5 | 换脑是否全工作空间一起换 | 是；现有架构就是全局共享一个客户端，按群分脑另议 |
| D6 | 前任日记由谁写 | 由接手的新脑在任期关闭时写一次；质量波动再考虑独立档案模型 |
| D7 | 记忆默认按什么粒度隔离 | 按群；跨群只共享时间线和风格概括 |
| D8 | 是否主动在群里宣布换脑 | 不主动宣布；被问到或自嘲时提 |
| D9 | 长期记忆底座选自建还是外置打包服务 | 先按 D4 口径做 Hindsight + Memobase 小样本对比，再定；本计划不锁定厂商 |

## 11. 变更记录

| 版本 | 日期 | 说明 |
| --- | --- | --- |
| v1 | 2026-12-11 | 初稿：术语、数据模型、A/B/C 三阶段、风险与待决项 |
| v1 修订 | 2026-12-11 | 补充消息级 `aimodel` 字段，明确 OneBot 12 不承载归属、桥接插件的透传边界（§6、§7A、D4、R8） |
| v1 修订 | 2026-12-11 | 明确早期开发阶段 `state.db` 可随意删除重建，不做迁移/备份/升级提示（§6、R1） |
| v1 修订 | 2026-12-11 | 阶段 D 补充外置打包记忆服务选型（Hindsight / Memobase / mem0 / Redis Agent Memory / Graphiti 等）、接入约定与 PoC 口径（§7D、D9、R9） |
