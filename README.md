<p align="center">
  <a href="README.md">中文</a> | <a href="README_EN.md">English</a>
</p>

---

<h1 id="中文" align="center">🔪 不是好评大师</h1>

<p align="center">QQ 群聊锐评机器人 —— 基于 AstrBot（QQ 官方机器人）+ 大模型，@一下即可锐评群友、问答互动</p>

<p align="center">
  <img src="https://img.shields.io/badge/Go-1.25+-00ADD8?style=flat&logo=go" alt="Go version">
  <img src="https://img.shields.io/badge/Node.js-18+-339933?style=flat&logo=nodedotjs" alt="Node.js">
  <img src="https://img.shields.io/badge/license-MIT-blue.svg" alt="License">
  <img src="https://img.shields.io/badge/QQ-AstrBot-12B7F5?style=flat" alt="AstrBot">
</p>

## 📑 目录

- [特性](#-特性)
- [架构](#-架构)
- [快速开始](#-快速开始)
- [配置说明](#-配置说明)
- [项目结构](#-项目结构)
- [扩展新指令](#-扩展新指令)
- [部署说明](#-部署说明)
- [测试](#-测试)
- [核心机制](#-核心机制)

## ✨ 特性

- **@机器人 + 关键词触发**：群内 @机器人并说出关键词（如"锐评下"），即可触发大模型生成回复
- **群聊上下文感知**：基于最近的群聊记录生成上下文相关的锐评，不是无脑随机回复
- **插件式指令扩展**：在 `prompt_system.yaml` 里加配置即可新增同类型指令变体，无需改代码
- **群内动态添加指令**：在群里 @机器人即可动态增删自定义指令，无需重启
- **全量接入 + 群级开关**：所有机器人账号与群的消息一律接收落库；是否推给 Agent 由管理端维护的 `group_settings`（`chat_enabled` / `task_enabled`）决定，新群默认只留档不回复，安全可控
- **纯内网通信**：AstrBot 桥接插件通过本地 HTTP 推送事件，无需公网 IP
- **单二进制部署**：编译为单个可执行文件，丢到服务器上就能跑
- **人格系统**：每条指令可配 5 维人格（身份/性格/关系/情绪/系统指令），回复有性格但有边界
- **@机器人直接问答**：@机器人但没匹配到指令时，直接把消息发给大模型回答（不带人格）
- **主动插话**：没被 @ 时先由大模型判定要不要接话（默认关闭；有冷却/连续发言上限，按「机器人+群」串行）
- **富消息回复**：回复支持引用、@、图片、语音、视频、文件；QQ 官方机器人自动上传媒体并尽量走被动回复
- **成本优化缓存命中**：无状态请求 + 前缀缓存，按 token 成本自动扩展/重置窗口，省钱省算力

## 🏗 架构

```
QQ 官方机器人 ←→ AstrBot（sidecar，只做 IM 网关）←→ Go Bot ←→ LLM API
```

```
┌──────────┐  OneBot 12  ┌───────────┐  OneBot 12   ┌──────────────────┐
│   QQ 群   │ ←─────────→ │ AstrBot   │ ←──────────→ │  Go Bot          │
└──────────┘    (WS/HTTP) │ + 桥接插件 │  事件/动作    │ (speech/LLM/缓存) │
                          └───────────┘              └────────┬─────────┘
                                                             │ OpenAI API
                                                             ▼
                                                     ┌──────────────┐
                                                     │  LLM 大模型   │
                                                     │ (DeepSeek等)  │
                                                     └──────────────┘
```

AstrBot 只负责平台接入：收到消息后由桥接插件转成 OneBot 12 事件推给 Go；Go 的
`send_message` / `get_self_info` / `get_group_member_info` 等动作再由插件翻译回平台。
部署方式见 [sidecar/README.md](sidecar/README.md)。

## 🚀 快速开始

### 前置条件

- QQ 官方机器人（AppID / AppSecret）
- [AstrBot](https://github.com/AstrBotDevs/AstrBot) 已安装，并装有本仓库的
  [桥接插件](sidecar/astrbot_plugin_onebot_bridge)（`qq_official` 适配器已连上平台）
- 一个 OpenAI 兼容的大模型 API Key（DeepSeek、豆包、通义千问等均可）

### 代码启动

> 请先安装 [Go](https://go.dev/dl/) 1.25+ 和 [Node.js](https://nodejs.org/) 18+。

```bash
# Windows：双击 start_main.bat
# Linux/macOS：./start_main.sh
# 脚本会自动完成 3 步：
#   1. 安装前端依赖 + 构建前端
#   2. 拷贝到嵌入目录
#   3. go run ./cmd/good-review 启动服务
# 首次运行会自动创建 config.yaml 并退出
# 编辑 config.yaml 填入你的配置，重新运行即可
```

### 打包为可执行文件启动

> 打包还需要 [Git](https://git-scm.com/)，用于自动提取版本号。

```bash
# Windows：双击 build_exe.bat
# Linux/macOS：./build_linux.sh
# 脚本会自动完成 3 步：
#   1. 安装前端依赖 + 构建前端
#   2. 拷贝到嵌入目录
#   3. 交叉编译 4 个平台的可执行文件到 dist/ 目录
#
# 版本号自动从 git tag 提取，无需手动维护：
#   打了 tag v1.0.0 → 文件名带 v1.0.0
#   没打 tag  → 文件名带 abc1234（commit hash）
#   有未提交修改 → 文件名带 abc1234-dirty
#
# 输出示例：
#   dist/good-review-master-windows-amd64-v1.0.0.exe
#   dist/good-review-master-linux-amd64-v1.0.0
#   dist/good-review-master-darwin-amd64-v1.0.0     (Intel Mac)
#   dist/good-review-master-darwin-arm64-v1.0.0     (Apple Silicon)
# 将对应平台的文件复制到任意目录运行，首次运行会自动创建 config.yaml 并退出
# 编辑 config.yaml 填入你的配置，重新运行即可
```

## ⚙ 配置说明

> 「哪些机器人在哪些群、谁说了算」已迁到 PostgreSQL 数据库（`group_settings` / `workspace_settings` / `project_groups`），由管理端「机器人与群」「项目」页维护（接口见 `/api/projects`、`/api/group-settings`、`/api/workspace-settings`）；`config.yaml` 只保留全局运行参数。新群默认 `chat_enabled=0` / `task_enabled=0`（只留档），群内 `#启动` / `#关闭` 与面板开关写同一个字段。

| 配置项                         | 说明                              | 示例值                        |
|-----------------------------|---------------------------------|----------------------------|
| `im.api_base`               | 所有账号默认的出站地址（实现端动作服务） | `http://127.0.0.1:6199` |
| `im.echo_self_messages`     | 实现端是否回传机器人自己发的消息（NapCat 会，AstrBot 桥不会）；true 时回复靠回传事件入库、本地不再重复记录 | `false` |
| `im.accounts`               | 可选：多实现端时按账号覆盖出站地址 `[{id, api_base}]`；`id` = `平台名_接收账号` | 一般不用配 |
| `database.*`                | PostgreSQL 连接：`host` / `port` / `dbname` / `user` / `sslmode` / `schema`（可选）；密码在 `secret.yaml` 的 `database_password`（或 `GOOD_REVIEW_DATABASE_PASSWORD`）。旧 SQLite `state.db` 可用 `go run ./cmd/migrate-sqlite-to-pg` 迁移 | `127.0.0.1:5432` / `good_review` |
| `files.root`                | 统一文件存储根目录（小型网盘）：按内容寻址落盘 `<root>/objects/<sha256 前两位>/<sha256>`；大小与 sha256 都一致即同一个文件，跨群/跨机器人只存一份；项目通过数据库里的群映射查 `local_path` | `data/files` |
| `files.max_size_mb` / `allowed_types` / `download_timeout_sec` / `max_attempts` / `concurrency` / `scan_interval_sec` | 群文件后台下载的单文件大小上限、类型白名单、超时、重试、并发与扫描间隔 | 见 `config.yaml` 注释 |
| `bot.proactive_enabled`     | 主动插话：没被 @ 时也先由大模型判定要不要接话（仅主号群且 `chat_enabled=1` 生效） | `false`                    |
| `bot.proactive_cooldown_sec`| 主动发言后该群冷却秒数（期间不再判定；0=不冷却）        | `0`                        |
| `bot.proactive_max_streak`  | 同一话题最多连续主动发言次数（0=不主动发言）              | `5`                        |
| `bot.proactive_judge_interval_sec` | 两次判定的最小间隔（秒，0=不设；从上次判定开始计时）            | `0`                        |
| `bot.proactive_judge_timeout_sec`  | 单次判定超时（秒，超时=不回复；0=沿用 `runtime.llm_timeout_sec`）          | `60`                       |
| `bot.proactive_judge_images` | 每次判定最多附几张图（0=图片消息不判定）       | `3`                        |
| `llm.provider`              | 固定填 `openai`（兼容所有 OpenAI 格式）    | `openai`                   |
| `llm.api_key`               | 大模型 API Key（写在 `secret.yaml`）    | `sk-xxx`                   |
| `llm.api_base`              | 大模型接口地址                         | `https://api.deepseek.com` |
| `llm.model_name`            | 模型名称                            | `deepseek-v4-flash`        |
| `llm.reasoning_effort`      | 主回复 thinking 档位（原样发 `reasoning_effort`；取值随模型模板，空=不发） | `medium`                   |
| `llm.temperature`           | 锐评风格：1.0=发散 0.5=集中              | `1.2`                      |
| `llm.top_p`                 | 核采样参数：越小输出越集中                   | `0.95`                     |
| `llm.cache_hit_cost`        | 缓存命中单价（相对值）                     | `0.033`                    |
| `llm.cache_miss_cost`       | 缓存未命中单价（相对值）                    | `1.0`                      |
| `llm.max_context_tokens`    | 单次发送大模型的上下文 token 上限（超限强制重置）    | `12000`                    |
| `llm.image_max`             | 单次回复最多实际查看的图片张数（0=关闭看图）        | `3`                        |
| `llm.reply_max_sentences`   | 最终回复的句数上限（出稿后再排版一次，最多几句；0=关闭排版） | `3`                        |
| `llm.reply_rewrite_min_runes` | 原稿不足这么多字就不排版（直接发原文）；0=不设下限 | `150`                     |
| `llm.image_note_max_side`   | 入库描述用的降采样长边（像素）；0=关闭入库描述 | `640`                      |
| `llm.image_note_max_pixels` | 入库描述图的总像素上限；0=不限制 | `400000`                   |
| `llm.image_note_timeout_sec` | 单张图描述超时（秒）；0=用 `runtime.llm_timeout_sec` | `15`                       |
| `llm.image_note_retries`    | 描述失败重试次数；0=不重试 | `2`                        |
| `llm.image_note_concurrency` | 单条消息内并发描述张数；0=按 1 | `3`                        |
| `llm.image_local_dirs`      | `view_image` 允许读取的本地图片目录（QQ 官方图片是 AstrBot 本地临时文件） | `["~/.astrbot/data/temp"]` |
| `runtime.llm_send_count`    | 每次发送的最近消息条数（重置窗口）               | `200`                      |
| `runtime.max_cache_msg`     | 环形缓冲条数上限（建议 ≈31×llm_send_count） | `6200`                     |
| `runtime.llm_timeout_sec`   | 大模型超时（秒）                        | `20`                       |
| `runtime.max_msg_rune`      | 单条消息最大字符数                       | `1000`                      |
| `runtime.reply_send_interval_ms` | 分句发送间隔：>0 拆成最多 5 条逐条发；0=合成一条 | `800`                      |
| `runtime.im_listen_addr`    | AstrBot 推送事件的监听地址               | `127.0.0.1:18090`           |
| `runtime.web_port`          | Web 管理面板端口（<=0 禁用）              | `17090`                    |
| `runtime.web_username`      | Web 面板登录用户名                     | `admin`                    |
| `runtime.web_password`      | Web 面板登录密码（必填；写在 `secret.yaml`） | `"123456"`                 |
| `pipeline.*`                | 各节点的批量/凑批/并发/重试/容量/空闲回收/排空；详见 `config/config_example.yaml` | 默认即可 |
| `assets.*`                  | 后台补标签、消息描述预算、原图副本与台账保留；详见 `config/config_example.yaml` | 默认即可 |

`pipeline` 与 `assets` 的大部分参数可以在运行时通过 PostgreSQL 的 `settings` 表覆盖（键为 `pipeline` / `assets`，值为同名字段 JSON），库里的值优先于 `config.yaml`，约 30 秒生效。

### Web 管理面板

Gin + JWT + 内嵌 Vue SPA，提供群消息监控页面。

| 方法 | 路径 | 鉴权 | 说明 |
|---|---|---|---|
| POST | `/api/login` | 否 | 返回 JWT token（账号密码校验） |
| GET | `/api/status` | JWT | 昵称、账号数、群数量 |
| GET | `/api/groups` | JWT | 各群信息 + 活跃状态（只列库里有的群） |
| GET | `/api/groups/:id` | JWT | 单群消息记录（库里最近 500 条） |
| POST | `/api/logout` | JWT | 登出（无状态 token，占位） |

`web_password` 必填，登录页面始终需要账号密码。`web_port` 设为 0 或负数可以完全禁用 Web 面板。

> **密钥文件**：`llm_api_key`、`web_password`、`jwt_secret`、`im_token`、`mcp_builtin_token`、`mcp_server_tokens`
> 全部写在同目录的 `secret.yaml`（首次运行自动创建，权限 0600、已在 `.gitignore` 中）。
> 优先级为 **环境变量 > secret.yaml**。可用环境变量：`GOOD_REVIEW_LLM_API_KEY`、`GOOD_REVIEW_WEB_PASSWORD`、`GOOD_REVIEW_IM_TOKEN`。

### 指令提示词配置

指令提示词存放在 `prompt_system.yaml` 中，采用 list 格式，同一类型指令可配多个 keyword + prompt 变体：

```yaml
cmd:
  chat_review:            # 形式：发送最近群聊记录给大模型
    - keyword: "猫娘"
      prompt: |
        你是一只可爱的猫娘，在群聊里撒娇。基于群聊记录，选出你觉得最可爱的一位群友，用符合猫娘气质的语气夸夸TA、撒个娇。
      persona:            # 可选：5 维人格（配了就全必填）
        identity: |-
          一只软萌的猫娘，粘人爱撒娇，最喜欢被夸，看到可爱的人会忍不住想贴贴。
        personality: '["爱撒娇粘人","单纯容易开心","被夸会炸毛","护短但不记仇"]'
        relationship: '{"角色":"群里的团宠猫娘","对待方式":"对谁都软乎乎地撒娇"}'
        system_prompt: |-
          撒娇自然、不过度堆砌语气词；选出最可爱的一位群友夸夸TA。
        emotion: '{"情绪底色":"愉悦","情绪反应性":"高","情绪外显度":"外放","恢复速度":"快","表达方式":"撒娇卖萌"}'

rules:
  chat_review: |          # 共享规则：追加到每条 chat_review 指令的 prompt 末尾
    1. 禁止人身攻击和违禁内容
    2. 字数控制在 100 字以内
    3. 直接输出结果，不额外解释
    4. 重点关注最近 10 条消息
```

新增同类型变体只需在对应列表下加一项，无需改 Go 代码。`persona` 5 字段全必填，渲染在发给大模型的 user 消息末尾（详见[核心机制](#-核心机制)）。

`internal` 下是内置指令自己的提示词，可直接在 `prompt_system.yaml` 里修改，热重载生效。前三项按拼进回复 system prompt 的先后排列，其余是独立调用：

1. `internal.reply_requirement`：@ 回复时 system prompt 里的【要求】句
2. `internal.batch_reply_requirement`：批量回复时追加在【要求】后的批量契约；要求按【需要回复的消息】里的 id 逐条作答，不合并、不遗漏
3. `internal.proactive_requirement`：主动接话时替代【要求】句的版本
4. `internal.proactive_judge`：没有被 @ 时，判断“本批候选里哪些消息值得主动回复”的裁判提示词；只输出需要回复的候选 `judgements`（`id / reply / long_form / reason`，出现即 `reply=true`），不需要回复的不出现，被点名的候选强制补回
5. `internal.add_persona`：`#添加人格` 生成 prompt + persona 时发给大模型的系统提示词
6. `internal.reply_rewrite`：模型出稿后，把多条草稿发回来逐条改写成最多 N 句短句（N 见 `llm.reply_max_sentences`）的排版提示词；请求里会附上机器人身份、生成回复时用的群聊记录和每条草稿，并要求保持原回复的语气
7. `internal.image_describe`：图片入库时生成与聊天语境无关的内容摘要（类型 / 主题 / 信息量 / 是否有文字），写入全局图库 `image_notes`，供候选列表判断是否值得看原图

### 群内动态添加指令

在群里 @机器人 发送以下格式，即可动态添加指令到 `prompt_custom.yaml`，重启后依然生效：

```
@机器人 #添加人格(人格名)指令类型(指令类型)大模型想提示词(要点)
```

示例：
```
@机器人 #添加人格(雌小鬼锐评下)指令类型(chat_review)大模型想提示词(嘴臭的雌小鬼，毒舌，喜欢说老登)
```

添加后立即生效，无需重启。动态添加的指令保存在 `prompt_custom.yaml`，与 `prompt_system.yaml` 分离。

通过群内指令只能增删 `prompt_custom.yaml` 中的自定义指令，无法修改或删除 `prompt_system.yaml` 中的系统指令和内置指令（如 `帮助`、`添加人格`）。

## 📁 项目结构

```
good-review-master/
├── cmd/
│   └── good-review/
│       └── main.go           # 入口：日志初始化、首跑提示、app.Run + 退出码
├── app/                     # 组合根：装配全部组件（App）、启动与优雅关闭
├── go.mod / go.sum           # Go 模块依赖
├── config.yaml               # 运行时配置（gitignore）
├── prompt_system.yaml        # 系统提示词配置（gitignore）
├── prompt_custom.yaml        # 动态添加的提示词（gitignore，程序自动创建）
├── secret.yaml               # 密钥（API Key / 登录密码 / token；gitignore，权限 0600）
├── start_main.bat / .sh      # 开发启动脚本（含前端构建）
├── build_exe.bat / .sh       # 编译打包脚本（交叉编译 4 平台）
├── version/
│   └── version.go            # 版本号注入（编译时由 -ldflags 写入）
├── apppath/
│   └── apppath.go            # 可执行文件同目录路径解析
├── pool/
│   └── pool.go               # 通用协程池（固定 worker，有界队列）
├── config/
│   ├── config.go             # 运行时配置加载（config.yaml → struct）
│   ├── config_example.yaml   # 内置配置模板（编译时嵌入 exe）
│   ├── prompt_system_example.yaml  # 内置提示词模板（编译时嵌入 exe）
│   ├── embed.go              # //go:embed 模板嵌入
│   ├── init.go               # 首次运行自动创建配置文件
│   └── prompt.go             # 提示词配置加载+热重载+增删改
├── conversation/             # 会话域：消息值对象 + 每群环形缓冲 + 锚点 + 选窗
│   ├── types.go              # Inbound / Synced / ImageID / ImageNote（随消息在节点间走）
│   ├── asset.go              # 消息里带的资产值对象（assets → agent）
│   ├── cache.go              # 环形缓冲（零拷贝写入，O(1) 去重）+ 窗口选择 + 锚点
│   ├── token.go              # token 启发式估算（CJK 每字 1，ASCII 每 4 字符 1）
│   └── bench_test.go         # BenchmarkAdd：allocs/op 必须是 0
├── assets/                   # 资产域：图片描述（视觉模型）+ 全局图库 + 欠条补打
│   ├── tagger.go             # 降采样 → ImageID → 查图库 → 写描述
│   ├── image.go              # 全局图库读写
│   └── jobs.go               # 后台补打 worker
├── policy/                   # 策略域：管理指令管理员 / 派活权限判定（纯函数，输入来自数据库）
│   └── policy.go
├── state/                    # 存储：共享 PostgreSQL 档案，一张表一类文件
│   ├── state.go              # Scope 门面 + 公共类型
│   ├── schema.go             # 建表 + 版本迁移
│   └── messages.go / anchors.go / directory.go / persona.go / images.go / jobs.go / ops.go
├── kv/                       # 进程内 KV（Ristretto：成员名、群名）
├── pipeline/                 # 编排：节点缓冲 + 消费者 + 重试/死信
│   ├── buffer.go             # 每会话分区缓冲（有界，满则回 503）
│   ├── consumer.go           # 协程池 + 就绪队列 + 批量/linger + 每会话串行
│   └── contracts.go          # Item{ID, Key, Node, Tag, Body, Attempts}
├── llm/
│   └── llm.go                # 大模型客户端（go-openai SDK，连接池，类型安全）
├── async/
│   └── async.go              # 安全 goroutine 管理器（基于 pool + ctx 自动传播 + panic recover）
├── logutil/
│   └── logger.go             # 日志（zap + lumberjack，20MB 切割，30 天保留）
├── onebot/
│   ├── client.go             # OneBot 动作客户端（resty，指向 AstrBot 桥接代理）
│   ├── message.go            # 消息段模型 + CQ 码解析/渲染（协议归协议）
│   └── types.go              # API 数据类型定义
├── im/
│   └── server.go             # AstrBot 事件入口（鉴权、解码、入队）
├── bot/                      # 编排层：一个前置 + 两条工作流
│   ├── ingest.go             # 入口与起停：AcceptEvent、Run、排空（优雅退出）
│   ├── orchestrator.go       # 编排层：挂节点、连工作流、声明终点、投递下一跳
│   ├── router.go             # 前置择路：补全之后回一句「走哪条工作流」
│   ├── domains.go            # 四个域：补全 / 打标签 / 生成 / 管理指令
│   └── handler.go            # 装配：挂节点、声明工作流、连线（NewBot）
├── workspace/                # 账号域：身份、开通、恢复、昵称、成员目录
│   ├── workspace.go          # 一个工作空间的运行时（conversation.Store + speech.Router + state.Scope）
│   ├── sync.go               # PrepareBatch：补名 + 入库（前置 sync）
│   └── ledger.go / settings.go
├── speech/                   # 发言域：谁在说话、要不要回、怎么生成、怎么排版、怎么发
│   ├── router.go             # Router 装配与生命周期（Set* 注入、Go/Wait、群人格）
│   ├── dispatch.go           # 薄入口：命中指令就分发，没命中走直答
│   ├── command.go            # 指令表：前缀树 + atomic 整表替换
│   ├── judge.go              # IsAddressed / stripCQPrefix / trimLeadingMentionToken
│   ├── prompt.go             # system prompt 拼装
│   ├── generate.go           # 选窗 → 拼 user 消息 → 调模型 → *Reply
│   ├── reply_format.go       # 长回复拆成最多 N 句
│   ├── deliver.go            # Reply + Sink + Deliver + 发送台账
│   ├── proactive.go          # 主动接话：裁判 + 每群串行 worker + 三重限流
│   ├── mcp_loop.go           # 带工具的多轮对话
│   ├── chat_window.go        # 缓存窗口决策：扩展 vs 重置（纯函数，可单测穷举）
│   └── persona_render.go     # 人格渲染（5 维 → system prompt 末尾片段）
└── web/
    ├── server/                # Gin Web 管理面板后端
    │   ├── server.go          # Gin 引擎、API 路由、SPA 回退、优雅关闭
    │   ├── handlers.go        # API 处理函数（login/status/groups/messages）
    │   ├── auth.go            # JWT 签发与校验（HS256，24h 过期）
    │   ├── middleware.go       # 中间件（日志、panic 恢复、CORS、JWT 鉴权）
    │   └── embed.go           # //go:embed static/frontend
    └── frontend/              # uni-app Vue 3 SPA
        └── src/               # 页面：登录、群列表、消息详情
```

### 包依赖关系

```
main → app, config, apppath, logutil, version
app → bot, config, config/store, im, llm, logutil, mcpclient, mcpserver, onebot, speech, telemetry, web/server, workspace
bot → assets, config, conversation, logutil, onebot, pipeline, policy, speech, state, telemetry, workspace
workspace → assets, config, conversation, llm, logutil, onebot, policy, speech, state, telemetry
web/server → config, conversation, logutil, onebot, policy, telemetry, version, workspace
speech → async, config, conversation, llm, logutil, mcpserver, onebot, telemetry
assets → config, conversation, llm, logutil, mcpserver, state
state → conversation, kv, logutil
conversation → onebot
policy → config
im → logutil, onebot, telemetry
async → logutil, pool
pool → (无内部依赖：仅标准库 sync)
onebot → logutil
kv → (无内部依赖：仅 ristretto)
llm → logutil, telemetry
config → apppath, logutil
config/store → logutil, telemetry
logutil → apppath
telemetry → (无内部依赖：仅 prometheus / otel)
apppath → (无内部依赖)
version → (无内部依赖)
```

层次约束：`conversation`、`assets`、`speech`、`workspace`、`policy` 是中层，**不许 import `pipeline`、`bot`、`app`、`web/server`**。分层、每个包的职责和依赖规则见 [`docs/architecture/domains.md`](docs/architecture/domains.md)。

`app` 是组合根，只有 `main` 引它；组件需要别的组件时在 `app` 里注入，不要跨包直接 import。

### 消息处理流程

```
IM ingress POST /im/event/{account} → 按 {platform}_{account} 开通/加载工作空间
  → bot.AcceptEvent：去重（O(1) message_id 集合）→ 写前置的 pipeline 分区缓冲
  → 前置 sync（bot/domains.go → workspace.PrepareBatch）
     → 全量接收 → 按 rune 截断 → 批量补名 → 同步入库拿 RowID（file 消息段写入 message_files）
     → 择路（bot/router.go）：管理指令 → command 工作流，其余 → chat 工作流
  → chat · assets（bot/domains.go → assets.Tagger）
     → 图片降采样 → ImageID → 查全局图库 / 写描述 → 没打完的记欠条等后台补
  → chat · agent（bot/domains.go → speech）
     → 冻结窗口快照 → 点名：RouteMessageNow（命中指令则分发，否则选窗生成 → 排版 → 发送）
                    → 未点名：主动接话裁判（TryProactiveNow）
  → command · command（bot/domains.go → speech.RunInternalCommand）
     → 再判一次匹配 → 判权限 → 执行 handler
```

## ➕ 扩展新指令

### 在 prompt_system.yaml 中添加同类型变体（无需改代码）

在 `chat_review` 列表下新增一项即可：

```yaml
cmd:
  chat_review:
    - keyword: "雌小鬼锐评下"
      prompt: |
        你是嘴臭的雌小鬼...
```

### 新增指令类型（需写代码）

三步完成：

**1. 在 `prompt_system.yaml` 的 `cmd:` 下添加新类型配置**

```yaml
cmd:
  weather:
    - keyword: "天气"
      prompt: "你是天气助手..."
```

**2. 在 `speech/` 下新建 handler 文件**（如 `weather.go`），handler 为 Router 的方法，签名固定为 `(ctx, event, groupID, systemPrompt, keywordPrompt, mentionerNick, extra)`：

```go
func (r *Router) weatherHandler(ctx context.Context, event onebot.Event, groupID, systemPrompt, keywordPrompt, mentionerNick, extra string) {
    r.Go(func(ctx context.Context) error {
        // 异步安全启动：ctx 自动继承 shutdown 信号（Ctrl+C 可取消进行中的 LLM 调用）
        // systemPrompt  = 机器人身份（模型名+昵称）+ 该指令共享规则
        // keywordPrompt = 该指令的 prompt；persona = 5 维人格渲染（未配则空串）
        // 组装 user 消息：聊天记录 + @者信息 + 关键词 prompt + 人格
        userMsg := buildUserMsg(chatLog, mentionerNick, keywordPrompt, extra, persona)
        reply, err := r.llmClient.Review(ctx, userMsg, systemPrompt)
        ...
        return nil
    })
}
```

**3. 在 `speech/router.go` 的 `NewRouter()` 中注册到 `handlerMap`**：

```go
r.handlerMap = map[string]HandlerFunc{
    "chat_review": r.chatReview,
    "weather":     r.weatherHandler,  // 新增这一行
}
```

## 🌐 部署说明

- 本机或云服务器均可，无需公网 IP
- 编译为单二进制文件（前端页面一并嵌入），丢上去就跑
- **首次启动自动创建配置文件**：exe 运行时若同目录没有 `config.yaml` 和 `prompt_system.yaml`，自动从内置模板生成，编辑后重新运行即可
- 推荐使用 `systemd`（Linux）或任务计划程序（Windows）设为开机自启

## 🧪 测试

三层测试体系：

1. **单元测试**：`speech/chat_window_test.go` 表格驱动穷举缓存窗口决策（扩展 vs 重置）各分支；决策函数为纯函数、显式传参、无全局依赖。
2. **测试模式基建**：`GOOD_REVIEW_TEST=1` 启动时用 FakeLLM（固定回复并记录每次调用）替代真实大模型、AstrBot 桥接指向配置地址，并注册 `/api/debug/*` 自测接口（inject/reset/state/trigger）——仅测试模式可达，生产模式会被 SPA fallback 回成页面 HTML。
3. **E2E**：Playwright **API 层自测**（`request` fixture，不启动浏览器），直打真实测试二进制的 HTTP 接口：

```bash
cd tests/e2e && pnpm test
```

- 覆盖：登录鉴权、群数据、消息数据、bot 全流程（注入→触发锐评→断言回复）、缓存命中成本（扩展 vs 重置窗口）。
- 进程内缓存/锚点是全局的，用例串行（`workers: 1`），靠 `/api/debug/reset` 隔离；`trigger` 同步等待 handler 收尾（锚点更新）再返回，异步副作用不跨用例泄漏。
- 详情见 [docs/ops/testing.md](docs/ops/testing.md)。

## 🛠 核心机制

本项目围绕「并发安全 + 优雅退出 + 可测试性」设计了以下机制：

### 异步与并发控制

- **协程池**（`pool/`）：固定 worker（默认 `runtime.NumCPU()*2`）+ 有界任务队列；`Submit` 非阻塞，队列满返回 `false` 由上层处理背压；`Shutdown` 优雅排空。纯标准库，无内部依赖。
- **安全 goroutine 管理器**（`async/`）：`async.Group` 封装协程池，**context 自动继承**（Ctrl+C 可取消进行中的 LLM 调用）、**panic recover** 防止单任务 panic 拖垮进程；`Wait()` 先取消再排空。
- **单写者架构**：事件消费循环是唯一写缓存的 goroutine，配合 `RWMutex`，写侧几乎无竞争。

### 优雅停机

`app.New` 用 `signal.NotifyContext` 捕获 SIGINT/SIGTERM，三层消费同一个生命周期 ctx（`app.App.ctx`）：

```
信号 → ctx 取消 → 事件消费循环 select ctx.Done() 正常退出
                → IM 入口 Shutdown（停止接收新事件）
                → webSrv.Shutdown(ctx)（10s 超时排空请求）
                → speech.Router.Wait() 等所有 in-flight goroutine（LLM 调用可被取消）
```

启动与关闭的顺序集中在 `app` 包：`app.New` 只负责装配（`main.go` 只做日志初始化、首跑提示和退出码），`app.Run()` 阻塞到信号后按上面的顺序关闭。

### 缓存窗口决策：扩展 vs 重置（成本优化）

每次发大模型前按 token 成本二选一（`speech/chat_window.go`）：

- **扩展窗口**（缓存命中）：锚点 `LLMAnchor{Start, LastSent, At}` 定位上次发送窗口，成本 = `命中前缀 × cache_hit_cost + 新增 × cache_miss_cost`；
- **重置窗口**：最近 `llm_send_count` 条，成本 = `全部 × cache_miss_cost`。

三者全满足才扩展（锚点可用 + 扩展更便宜 + 未超 `max_context_tokens` 护栏），否则重置；重置窗口超护栏时从旧到新逐条截断。token 用启发式估算（`conversation/token.go`：CJK 每字 1 token，ASCII 每 4 字符 1 token），不建字符串、不分配。

### 无状态请求 + 前缀缓存命中

- **无状态请求**：每次调用大模型（`llm.Review`）都是全新的 `system + user` 单次请求，不维护任何服务端会话。"对话连续感"由机器人把该群聊天记录拼进 user 消息实现——请求无状态，但前缀连续。
- **前缀缓存命中**：DeepSeek 对"从第 0 个 token 完全一致"的请求前缀自动做磁盘缓存（内容寻址、每用户独立、best-effort），命中部分按 `cache_hit_cost` 计费并复用计算。扩展窗口时本次请求头部与上次完全一致 → 命中前面一大段，只对新增消息计未命中。
- **按群隔离**：环形缓存与扩展锚点都按 `groupID` 键控，每个群独立维护聊天记录与窗口——不同群前缀各异、各占各的缓存单元，互不挤占（内容寻址，非"一条缓存被覆盖"）。
- **不破坏命中的关键**：人格渲染放 user 消息**末尾**（见下），让 `system + 以下是群聊记录 + 聊天记录前缀` 在换指令/换人格时保持稳定；只有单群自己前缀变化（被迫重置、长期沉默缓存被清）才会丢命中。

### 人格系统（Persona）

每条指令可配 5 维人格（`config/prompt.go` 的 `Persona`），字段全必填：

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `identity` | 文本 | 身份背景（名字/年龄/职业/经历，具体可信） |
| `personality` | JSON 数组 | 性格特质（行为化描述） |
| `relationship` | JSON 对象 | 与群友的关系（角色 / 对待方式） |
| `system_prompt` | 文本 | 人格级系统指令（行为边界 / 输出要求） |
| `emotion` | JSON 对象 | 情绪维度（维度 → 取值，人格核心） |

**渲染位置**：`RenderPersona`（`speech/persona_render.go`）把人格渲染成 system prompt **末尾**的片段（身份头之后），user 消息（聊天记录）里不携带人格块。

**无状态机**：不维护人格状态，对话窗口即隐式状态，LLM 是维度变化与回答的最终解释者。

### 数据结构机制

- **环形缓冲缓存**（`conversation/`）：定长数组 + 写指针，满了循环覆盖，**零拷贝写入**；`msgIDSet` O(1) 去重；`GetAll()` 两段拼接保持时间序。
- **前缀树指令路由**（`speech/command.go`）：`trieMatch` 逐字符返回**最长匹配前缀**（「锐评下」优先于「锐评」），O(k) 与路由总数无关；用户指令从 YAML 动态 rebuild，内部指令持久保留。

### 工程健壮性

- **显式依赖注入，零 `init()` 副作用**：所有组件在 `main()` 自上而下构造。
- **防御性**：群级开关默认关闭只留档、消息按 rune 截断、@检测以标准 mention 为主并用带边界的唯一昵称兜底（同群存在第二个机器人时禁用昵称兜底）、机器人发言不作触发源、配置缺失自动从模板生成并退出。
- **可观测性**：zap + lumberjack 双输出（控制台 + 文件 20MB 轮转、30 天保留、gzip）。
- **Web 面板**：`//go:embed` 内嵌 SPA、JWT(HS256) 鉴权、无免密模式。

---
