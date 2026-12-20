# 存档

所有需要活过重启的东西都在 PostgreSQL 里（库名默认 `good_review`，连接配置在 `config.yaml` 的 `database` 段，密码在 `secret.yaml` 的 `database_password`）。没有第二个存储，也没有缓存中间件——内存里那份群聊缓存只是为了少查库，真值都在表里。

> 2026-12 起已从 SQLite（工作目录下的 `state.db`）整体迁到 PostgreSQL，程序不再读写 SQLite。
> 旧 `state.db` 的历史数据用 `go run ./cmd/migrate-sqlite-to-pg` 一次性导入（保留 `id`、重置自增序列、迁移前后逐表核对行数）。

## 边界

| 它做 | 它不做 |
| --- | --- |
| 建库、建表、建索引、建触发器 | 决定窗口取多长（策略在 `speech`，锚点存在这） |
| 所有表的读写，全带 `workspace_id` | 业务判定：谁该回、回什么 |
| 启动时恢复最近消息、画像、人格、成员名 | HTTP 和鉴权 |
| 给面板提供群列表、消息、异常现场 | 存配置文件的正文（只存运行时覆盖） |

## 库的形状

21 张业务表 + 1 张结构版本表 `schema_meta`、19 条索引、2 个群统计触发器（schemaVersion 20）。

| 表 | 存什么 | 主要写入方 |
| --- | --- | --- |
| `messages` | 所有入站消息，也是给模型看的行号来源 | 前置 `sync` |
| `anchors` | 选窗锚点：上次发送的窗口起点 | `speech` 生成之后 |
| `members` | 成员显示名、群昵称 | 前置 `sync` 补名 |
| `member_info_history` | 成员资料变更 | 补名时发现不一致 |
| `groups` | 群档案与预计算统计 | 触发器 |
| `group_info_history` | 群资料变更 | 同步群信息时 |
| `workspace_profile` | 每个工作空间的画像（自我 ID、昵称等） | 开通与学身份 |
| `image_notes` | 图片描述图库，按内容哈希索引 | `assets` |
| `asset_tag_jobs` | 没打完的图片标签欠条 | `assets` / 后台补 |
| `send_ledger` | 发送台账（动作 ID → 结果；`sent`/`send_ok` 为 BOOLEAN） | `deliver` |
| `alerts` | 异常现场：窗口太小、重试超限等 | `bot` / `speech` |
| `settings` | 运行时参数覆盖（键为 `pipeline` / `assets`） | 面板改参数 |
| `processed_items` | 消息处理台账（`Item.ID` → 何时处理完）；把重投变幂等。接口已就位，还没有域调用 | 暂无（为接 MQ 预留） |
| `projects` | 项目档案（`knowledge` / `publish` JSON 配置、状态） | 管理端「项目」页 |
| `project_groups` | 群映射与派活管理员 `dispatch_admins`（同平台同群唯一） | 管理端「项目」页 |
| `group_settings` | 「机器人 × 群」的 `chat_enabled` / `task_enabled` / `command_admins` / `harness_session_id`（唯一事实源） | `#启动`·`#关闭` / 管理端 |
| `workspace_settings` | 机器人账号级 `record_only` | 管理端 |
| `tasks` | harness 子代理台账镜像（计划版本、`doc_name`、产物摘要等） | harness 插件同步 / 对账 |
| `task_events` | 任务全过程事件（含否决类事件） | 同步接口 |
| `message_files` | 群内 `file` 消息段元数据与本地副本状态（`local_path` / `sha256`） | `sync` 入站 / `groupfiles` worker |
| `task_artifacts` | 任务产物与云文档发布状态（`cloud_url` / `publish_status`） | 产物接口 / `DocPublisher` |
| `schema_meta` | 结构版本（只有 `id=1` 一行，`version` 当前为 20） | `migrate` |

## 写入规则

**一、先 UPDATE，没命中才 INSERT。**

`messages` 的唯一键是 `(workspace_id, group_id, message_id)`，主键是自增 `id`（`BIGSERIAL`）。`INSERT ... ON CONFLICT` 在真正走更新/忽略分支前也会先消耗一次序列号——同一条消息被补名回填、图片回填各写一次，号就跳三次。

所以 `SaveMessage` 是：先 `UPDATE`，`RowsAffected == 0` 才 `INSERT`。这样一次写入最多消耗一个号，且只有真正的新消息才消耗。为什么关心这个号：它就是发给模型看的 `message_id`，跳号会让"第 37 条"这种引用对不上。`anchors` / `members` / `send_ledger` / `settings` / `asset_tag_jobs` / `workspace_profile` 同理。

`processed_items` 是个例外：它只有“在不在”这一个状态，没有要更新的列，所以用 `ON CONFLICT DO NOTHING`。

**二、连接池与并发。**

`Store` 打开一个 8 连接的上限（idle 4）的 `pgx` 连接池，多工作空间 / 面板查询共享。唯一键 + 上面的幂等写法保证并发写入安全；租约类更新（`asset_tag_jobs`）用带条件的单条 `UPDATE` 抢占，靠 PostgreSQL 行锁保证只有一个连接 `RowsAffected == 1`。

群统计的两个触发器（`trg_messages_group_stats` / `trg_members_group_stats`）是 plpgsql 函数：先 `UPDATE groups` 累加计数，`IF NOT FOUND` 才 `INSERT` 新群行；并发撞唯一键时捕获 `unique_violation` 再 `UPDATE` 一次。顺序写入不浪费序列号，并发写入不丢计数。

## 建库

`state/schema.go` 的 `migrate`：

1. 查 `to_regclass('schema_meta')`。存在就读 `version`：等于当前 `schemaVersion`（20）直接返回，不等则报错要求重建。
2. 不存在但已经有 `messages` 表：**报错并要求重建**（不做原地升级）。
3. 只有全新空库才往下建：21 张业务表 + `schema_meta`（`BIGSERIAL` 主键、`BIGINT` 时间戳、`TEXT` 正文、`BOOLEAN` 开关列）、19 条索引、2 个触发器，最后写入 `schema_meta.version = 20`。

`database.schema` 可选；测试与 e2e 用它在同一个库里开随机 schema / `e2e` schema 隔离，通过 DSN 的 `search_path` 启动参数生效；生产留空即 `public`。

为什么不做升级链见 [ADR-0003](../adr/0003-no-migration-chain.md)（原写于 SQLite 时期，原则同样适用于 PostgreSQL）。

## 打开与关闭

```mermaid
sequenceDiagram
  participant App as app
  participant St as state.Open
  participant WS as workspace.Manager
  participant DB as PostgreSQL

  App->>St: Open(DatabaseConf)
  St->>DB: 连接池（pgx，search_path 来自 database.schema）
  St->>DB: migrate：读 schema_meta.version
  alt 全新空库
    St->>DB: 建表/索引/触发器/函数，写 schema_meta.version
  else 版本不一致
    St-->>App: 报错，提示重建数据库
  end
  App->>WS: 构造工作空间，按 workspace_id 恢复最近消息
  Note over App,DB: 运行中所有读写走 Scope
  App->>WS: Wait()（等异步写退完）
  App->>St: Close()
```

`Scope` 是按工作空间切出来的库作用域：同一个 `Store`，带上固定的 `workspace_id`。所有方法都不需要调用方再传工作空间 ID，也就不会出现"某个查询漏了过滤条件，把别的账号数据混进来"。

## 失败怎么办

| 失败 | 行为 |
| --- | --- |
| 连不上 PostgreSQL | 启动直接失败（主程序报错退出，不再降级为纯内存）；排查 `database` 段与 `database_password` |
| 写消息失败 | `SaveMessage` 返回 0，只记日志；调用方当"这条没有行号"继续走 |
| 写欠条失败 | 记 WARN，图片标签就这次没打上，消息照常回复 |
| 读失败 | 向上返回错误，由调用方决定降级 |
| 库是旧结构 | `state.Open` 报错（版本不匹配），提示重建数据库 |
| 库损坏 | 用 PostgreSQL 的备份恢复（`pg_dump` / 物理备份） |

## 迁移旧 SQLite 数据

```bash
go run ./cmd/migrate-sqlite-to-pg -source state.db -config config.yaml -secret secret.yaml
```

- 目标库由 `state.Open` 自动建表；已有数据默认拒绝，加 `-force` 先 `TRUNCATE` 再重导。
- 保留每张表的 `id` 原值；导入期间临时 `DISABLE TRIGGER USER` 避免群计数重复累加，完成后 `ENABLE`。
- 导入完成后 `setval` 重置全部自增序列；逐表打印 `sqlite=... postgres=... OK` 核对行数。

## 重建

停进程，重建数据库（或清空目标 schema）：

```sql
DROP SCHEMA public CASCADE; CREATE SCHEMA public;   -- 库的 owner 执行
```

重启后自动建表。全新库是空的，工作空间在第一条消息到达时自动开通。

## 代码位置

| 文件 | 看什么 |
| --- | --- |
| `state/schema.go` | 建库门槛、21 张表的 DDL、索引、群统计触发器/函数 |
| `state/project.go` / `group_settings.go` / `workspace_settings.go` | 项目、群映射、群配置、账号配置 |
| `state/task.go` / `task_artifacts.go` / `message_files.go` | 任务台账与事件、产物与云发布、群文件元数据 |
| `state/state.go` | `Open(DatabaseConf)`、连接池、`Store`、`Scope`、`Close`、`Report` |
| `state/processed.go` | 处理台账：`Processed` / `MarkProcessed` / `PurgeProcessed` |
| `state/messages.go` | `SaveMessage` 的"先 UPDATE 后 INSERT"、`LoadRecent`、`Messages` |
| `state/directory.go` | 成员名、自我 ID、资料历史 |
| `cmd/migrate-sqlite-to-pg` | 旧 SQLite `state.db` → PostgreSQL 的一次性数据迁移 |
| `internal/testutil/pg.go` | 单测用随机 schema 隔离与清理 |
