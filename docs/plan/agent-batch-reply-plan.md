# Agent 批量处理与多消息回复改造计划

> 状态：已实现（阶段 1—5 完成；单测与 bot/pipeline 用例随代码落地）
> 目标版本：good-review-master
> 核心目标：agent 节点一次处理一批消息；裁判、生成、排版、交付都支持“一条输入对应多条消息”。

---

## 1. 背景与现状

### 1.1 当前行为

- 同一会话（`workspace|chatID`）在 agent 节点内严格串行，处理期间新消息进入 `pipeline.MemoryBuffer` 等待。
- `bot/domains.go` 的 `handleAgent` 是 `for _, item := range items`，每条消息单独处理：
  - 被 @：`RouteMessageNow` → 一次生成 → 一次排版 → 一次发送。
  - 非 @：只有 `latestProactive` 的最后一条进入 `TryProactiveNow`，其余丢弃。
- 裁判输出单个结论：

  ```json
  {"reply": true, "long_form": false, "focus": "最后一条消息", "reason": "..."}
  ```

- 生成输出一段纯文本；排版输出一组句子；交付一次对应一个触发事件。

### 1.2 已有可复用的机制

- `pipeline.Consumer` 已提供：
  - 同 key 串行（`inflight`）；
  - 处理期间新消息在缓冲里排队；
  - 处理完 `release` 时发现积压，自动重新挂回就绪队列；
  - `takeBatch` 先取 1 条、等 `Linger`、再补齐到 `Batch`。
- 因此不需要新增队列，只需要把 agent 节点从“逐条业务”改成“整批业务”。

---

## 2. 目标行为

```text
第一波 4 条 ─┐
             ├─ agent 节点一次处理：
新消息 ──────┘   1. 一次裁判 → focus 列表（哪些 message_id 要回）
                 2. 一次生成 → replies 列表（每个 id 一条回复内容）
                 3. 一次排版 → 每个 id 一组短句
                 4. 按 id 逐条交付（各自引用/@ 自己的触发消息）
                 5. 整批推进锚点，EventReplied 仍按 item 逐条上报
```

- 处理期间新到的消息留在缓冲里，不打断本轮。
- 本轮结束后，Consumer 自动取下一批；积压多时连续跑多轮，每轮最多 `agent_max_batch` 条（默认 10）。
- 被 @ 的消息必须回复；非 @ 消息由裁判决定是否回复。

---

## 3. 总体设计

### 3.1 批量调度

- 复用现有 `pipeline.Consumer`，不新增队列。
- 配置：
  - `pipeline.agent_max_batch`：单轮最多处理几条，默认 10。
  - `pipeline.agent_linger_ms`：第一波攒批窗口，默认 300ms。
- `pipeline/consumer.go` 调整 `takeBatch`：

  ```text
  取 1 条
  if 队列剩余 >= Batch:
      不再等待 Linger，直接取满
  else if Linger > 0:
      等待 Linger，再补齐到 Batch
  ```

  目的：首波用 Linger 攒批；处理完一轮后如果已经积压很多，不再被 Linger 拖慢。

#### 3.1.1 `agent_linger_ms` 的 5W1H

| 维度 | 说明 |
| --- | --- |
| What（是什么） | agent 节点的**攒批等待窗口**，单位毫秒。Consumer 已经取到第一条后，最多再等这么久，把这段时间内到达的同一会话消息补进本批，直到 `agent_max_batch` 上限。 |
| Why（为什么要有） | 用户连续发几条消息时，如果来一条就立刻调一次大模型，会连续烧多次裁判/生成/排版。等待一个很短的窗口，可以把“一句话拆成几条发”的情况合并成一次请求，同时让裁判看到更完整的上下文。 |
| Who（谁在用） | 运维/部署者在 `config.yaml` 的 `pipeline` 段配置；`pipeline.Consumer.takeBatch` 在执行 agent 节点时读取并执行。 |
| When（什么时候生效） | 只在“已经取到第一条、但当前队列不足一批”时等待；如果队列里已经够 `agent_max_batch` 条，就不等，直接取满。**处理本轮期间**新到的消息不受它影响，会留在缓冲里等下一轮。 |
| Where（在哪一层） | `pipeline/consumer.go` 的 `takeBatch`，属于传输/调度层，不属于 speech；agent 节点是主要使用方，其它节点如果配置了 linger 也走同一逻辑。 |
| How（怎么执行） | 非阻塞取 1 条 → 判断剩余队列是否已够一批 → 不够则启动 `time.Timer(Linger)` 等待，期间 `ctx` 取消会提前结束 → 等待结束后再取到 `Batch` 上限。代价是首条消息最多增加 `agent_linger_ms` 的延迟，换来更少的模型调用和更完整的批上下文。 |

举例：`agent_max_batch=10`、`agent_linger_ms=300`。

- 群里先到 1 条，0ms 时取到它；队列只有 1 条，于是等 300ms。300ms 内又到 2 条，本批就是 3 条，一次处理。
- 如果一开始队列里就有 10 条，取到第一条后发现已经够一批，不再等 300ms，直接处理 10 条。
- 本轮处理花 8 秒，这 8 秒里新到 6 条；本轮结束时不额外等（或只在不足一批时等），下一轮把这 6 条取走。

- `handleAgent` 改成批量入口：
  1. 逐条解码、写缓存、学习身份、判断 record-only / 会话开关 / 窗口老化；
  2. 收集成 `[]speech.AgentUnit`；
  3. 调用一次 `Router.RunAgentBatch`；
  4. 对每个输入 item 都产出一条 `EventReplied`（包括没回、放弃的）。

- 删除 `latestProactive` 和 `b.orch.backlog(...) == 0` 的判断：整批处理之后，积压交给 Consumer 调度。

### 3.2 数据模型

聊天记录里的 `message_id` 是 `conversation.Message.RowID`（state.db 自增主键），不是平台原始 ID。模型只认识这个号，因此裁判/生成/排版统一用它。

新增 `speech/batch.go`：

```go
// AgentUnit 是 agent 节点交给 speech 的一条候选消息。
type AgentUnit struct {
    Event      onebot.Event
    Content    string
    MessageID  string // 平台消息 ID，交付时引用/@ 用
    RowID      int64  // 聊天记录里的 message_id，模型寻址用
    Addressed  bool   // 是否被 @ / 私聊 / 叫昵称
    CommandRan bool   // #启动 等门控指令已执行，禁止再按关键字匹配
}

// FocusItem 是裁判输出的一条“要回复的消息”。
type FocusItem struct {
    ID       int64  `json:"id"`
    Reason   string `json:"reason"`
    LongForm bool   `json:"long_form"`
}

// ReplyItem 是生成输出的一条回复。
type ReplyItem struct {
    ID      int64  `json:"id"`
    Content string `json:"content"`
}

// SentenceItem 是排版输出的一条消息的短句列表。
type SentenceItem struct {
    ID        int64    `json:"id"`
    Sentences []string `json:"sentences"`
}
```

`bot` 层维护 `RowID -> AgentUnit` 映射，交付时按 id 找回原始 `Event`。

---

## 4. 裁判：逐条判决（`judgements`）

> 实施修正（2026-12-01）：原方案的 `focus` 仅列表形状会让小模型偏“多选回”。
> 用本机 4B 裁判做同条件对照：旧 `reply` 布尔对“已有人回答”判不回 3/3，
> `focus` 列表判回 3/3；改成逐条 `reply` 布尔后恢复不回 3/3。因此正式契约为 `judgements`，
> `focus` 列表仅保留解析兼容。

### 4.1 新 schema

```json
{
  "type": "object",
  "properties": {
    "judgements": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "id":        {"type": "integer"},
          "reply":     {"type": "boolean"},
          "long_form": {"type": "boolean"},
          "reason":    {"type": "string"}
        },
        "required": ["id", "reply", "long_form", "reason"],
        "additionalProperties": false
      }
    }
  },
  "required": ["judgements"],
  "additionalProperties": false
}
```

### 4.2 语义

- 每条候选输出一个 `judgement` 对象；`reply=true` 才进入生成，默认 false。
- `judgements` 为空数组 = 本批都不回复。
- `id` 必须原样复制聊天记录里的 `message_id`（`RowID`）。
- 内部统一把 `reply=true` 的判决筛成 focus 列表，交付链路数据形状不变。
- **旧的整体上下文 / 最后一条消息语义取消**：判决只表示“这条要不要回”。
- 被 @ / 私聊的候选必须 `reply=true`；裁判漏掉或判 false 时解析后强制补上（`long_form=false`）。
- 非 @ 消息继续受主动接话限流约束：
  - 进入裁判前按 `proactive_max_streak` 留出预算；
  - 裁判返回的主动目标超过预算时截断；
  - `proactive_cooldown_sec` / `proactive_judge_interval_sec` 仍按批级别判断。
- 裁判失败：
  - 非 @ 全部按不回；
  - 被 @ 的强制进入 focus，照常生成；生成失败再走兜底话术。
- 解析保持宽松：
  - 正式契约只要求 `judgements`；
  - 上一版 `focus` 列表（视为要回）与更早的单结论 `reply` 布尔仅作容错降级；
  - 未知 id、重复 id 过滤并记日志。

### 4.3 图片

- 现有 `judgeImages` 只处理最后一条候选的图片。
- 批量裁判需要收集候选消息的图片，最多 `proactive_judge_images` 张。
- user 消息里给每张图标明“属于消息 id=...”，生成时复用同一批图片。
- 被 @ 消息仍保留现有 `view_image` 工具路径；批量图片主要服务主动候选。

### 4.4 已回复消息过滤

**问题**

机器人自己的回复已经由 `recordSelfReply` 写进缓存和 state.db，聊天记录里能看到。但现有 `recordSelfReply` **没有记下“这条回复对应哪条入站消息”**，`Message.ReplyToID` 是空的，所以无法从聊天记录反推。下一批裁判看窗口时旧消息仍在，可能再次要求回复。

**目标**

已经被机器人回复过的入站消息，不再进入裁判目标；即使裁判返回了它，也要在生成前过滤掉。

**存储：复用现有 `messages.reply_to`，不新建表**

- `conversation.Message` 已有 `ReplyToID`（平台消息 ID），`messages` 表已有 `reply_to` 列。
- 入站消息的 `ReplyToID` 由 `workspace/sync.go` 从 `event.QuotedMessageID()` 写入。
- 出站回复只需要补上同一个字段：

```go
// recordSelfReply：机器人这条回复引用的是哪条入站消息
msg := conversation.Message{
    ...
    ReplyToID: event.MessageID, // 新增：bot 回复的目标
}
```

- 一条入站消息可能被拆成最多 5 条出站消息，它们的 `ReplyToID` 都指向同一条目标；用集合去重即可。
- 不需要新表、不需要新接口，也避免再维护一份“已回复”数据导致不一致。

**识别“bot 的回复”**

在聊天窗口里扫一遍，满足任一条件即视为 bot 自己发的消息：

- `msg.MessageID` 以 `bot-` 开头（`recordSelfReply` 生成的合成 ID）；
- `msg.UserID == event.BotID()`（`EchoSelfMessages=true` 时入站回传的 bot 消息）。

然后收集 `msg.ReplyToID`，得到“已回复目标集合”。

**过滤时机**

1. `handleAgent` 收集完 `AgentUnit`、进入裁判之前：
   - 从本批聊天窗口（已经在内存里）收集 `已回复目标集合`；
   - 候选里 `MessageID` 命中集合的移除，但**仍然保留在聊天记录里**，作为上下文给裁判和生成看。
2. 裁判返回 `focus` 后、生成之前：
   - 再用候选 map 过滤一次，防止裁判编造 id、返回不在候选里的 id，或返回已回复目标；
   - 被过滤掉的目标记日志，不计数为“回复”。

**持久化兜底**

- 如果 bot 回复已经掉出内存窗口、但目标仍在候选中（极端情况），按 `messages` 表补一次查询：

```sql
SELECT reply_to FROM messages
WHERE workspace_id = ? AND group_id = ? AND reply_to IN (...);
```

- 建议补索引，避免全表扫描：

```sql
CREATE INDEX IF NOT EXISTS idx_messages_reply_to
    ON messages(workspace_id, group_id, reply_to);
```

- 正常情况下走内存集合，只有窗口缺失时才查库。

**标记时机**

- 不需要额外“标记”动作：`sendReply` / `deliverChat` 发完第一条时调用 `recordSelfReply`，它写入的 `ReplyToID` 天然就是标记。
- 兜底话术、关键字回复、主动接话都走这条路径。
- `SayFixed`（record-only 固定话术）不经过 `recordSelfReply`，建议也补一次记录，避免策略切换后被再次回复。

**边界**

- 用户对同一条消息再次 @ 不会发生（平台消息 ID 不同）；已回复过滤不会误伤新消息。
- 历史数据里 `reply_to` 为空，升级后第一次可能重复回复一次；之后正常。
- bot 自己的消息不在候选列表里，裁判无法选中；未知 id 也会被过滤。
- 同一批内多条消息各自独立判断，不会因为其中一条已回复而丢掉整批。
- `EchoSelfMessages=true` 时，bot 自己的消息由入站链路写库，`reply_to` 是否带引取决于实现端；内存合成 ID 分支仍覆盖 `recordSelfReply` 路径。

---

## 5. 生成：输出 replies 对象列表

### 5.1 新 schema

```json
{
  "type": "object",
  "properties": {
    "replies": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "id":      {"type": "integer"},
          "content": {"type": "string"}
        },
        "required": ["id", "content"],
        "additionalProperties": false
      }
    }
  },
  "required": ["replies"],
  "additionalProperties": false
}
```

### 5.2 user 消息新增候选块

```text
【需要回复的消息】
id=1287 被点名 long_form=false 原因：...
id=1288 主动接话 long_form=true 原因：...

请为每一条输出一个 {id, content}：
- id 原样复制；
- 不要合并、不要遗漏；
- 不在列表里的消息不要输出。
```

### 5.3 统一列表路径（单条也用新格式）

不再保留“单目标走旧纯文本路径”的分支。无论本批选中 1 条还是多条，生成契约都是 `replies` 对象列表：

- 选中 1 条：`replies` 列表长度为 1。
- 选中多条：每个目标一个对象，id 与裁判的 `focus` 一一对应。
- 排版同样统一走列表 schema；单条只是列表长度为 1。

这样裁判、生成、排版、交付四段的数据形状完全一致，不需要在中间判断“这次是不是单条”。

**没有 MCP 工具时**

- 直接用 `ChatJSON` 调生成 schema，一次拿到 `replies`。

**有 MCP 工具时**

1. 工具循环仍按现有方式返回一段合并草稿；
2. 再调用一次结构化“归属/拆分”请求，把草稿按候选 id 拆成 `replies`。

#### 5.3.1 “工具循环后再加一次结构化归属调用”的 5W1H

| 维度 | 说明 |
| --- | --- |
| What（是什么） | 在带 MCP 工具的生成链路里，把“工具调研”和“按消息 id 输出 JSON 列表”拆成两个阶段：工具循环先产出自然语言草稿，再用一次独立的 `ChatStructured` 调用把草稿归属/拆分成 `[{id, content}]`。 |
| Why（为什么不能合成一步） | 现有实现已经踩过坑：工具调用和严格 JSON 模式冲突。Qwen 等模型的 tool_calls 走模板文本，一旦在带工具的轮次强制 JSON，模型可能不再发 tool_calls，或把调用结构写进正文。所以工具阶段必须保持原生 function calling，JSON 列表只能在工具结束后单独要。 |
| Who（谁执行） | `speech.Router` 的批量生成路径；只要本批有目标、且当前有可注入 MCP 工具，就会触发（单条目标也一样，因为输出必须是列表）。 |
| When（什么时候触发） | 本批裁判选中 1 条以上（统一列表路径下都算）、`r.mcp != nil` 且 `len(r.mcp.Tools()) > 0`、工具循环已经拿到最终草稿之后，排版之前。 |
| Where（在哪一层） | `speech/generate.go` 新增的批量生成入口，复用 `speech/mcp_loop.go` 的工具循环能力；结构化归属调用本身不携带工具。 |
| How（怎么执行） | 把“候选列表（id / reason / long_form）+ 聊天记录 + 工具循环草稿”拼成一次 user 消息，用 `replies` schema 调 `ChatStructured`；解析后得到每个 id 的 `content`。某个 id 缺失时，被 @ 的目标回退单条生成、主动目标跳过；整批失败按 5.5 的兜底处理。代价是多一次模型调用，但只发生在“有工具 + 有目标”的路径上。 |

**为什么值得多这一次调用**

- 工具循环负责“查资料/看图片/调外部服务”，它需要原生 tool_calls；
- 结构化归属负责“把答案准确分配给哪几条消息”，它需要严格 JSON；
- 两者拆开后，两个阶段都能用各自最稳的模式，避免为了省一次调用把工具能力或 JSON 可靠性牺牲掉。
- 没有工具时不需要这一步：直接用 `ChatJSON` 一次生成 `replies` 即可。


### 5.4 提示词

- 新增 `internal.batch_reply_requirement`：明确“逐条回复列表中的每一条，不要只回最后一条”。
- 新增 `internal.batch_reply_output`：说明 `replies` JSON 契约。
- 不要直接复用现有 `reply_requirement` / `proactive_requirement`，它们都是单条语境。

### 5.5 失败与回退

- 生成结果缺某个 id：
  - 被 @ 的目标：回退到单条生成（输出仍然是长度为 1 的列表）；
  - 主动目标：跳过并记日志。
- 整批生成失败：
  - 被 @ 的目标逐条走现有兜底话术；
  - 主动目标静默。
- 生成失败不返回 `FailedItem`，避免整批重跑导致重复发送。

---

## 6. 排版：输出对象列表

### 6.1 新 schema

```json
{
  "type": "object",
  "properties": {
    "replies": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "id":        {"type": "integer"},
          "sentences": {
            "type": "array",
            "minItems": 1,
            "items": {"type": "string"}
          }
        },
        "required": ["id", "sentences"],
        "additionalProperties": false
      }
    }
  },
  "required": ["replies"],
  "additionalProperties": false
}
```

### 6.2 行为

- 输入：`[]ReplyItem` + 同一份聊天记录。
- 一次调用处理多个目标。
- `long_form=true` 的目标不送排版，直接保留原文。
- 每个目标仍受 `llm.reply_max_sentences` 限制。
- 短于 `reply_rewrite_min_runes` 的目标跳过排版，原样保留。
- 某个 id 缺失或该目标解析失败：只有该目标回退原文，不影响其它目标。
- 整批排版失败：所有目标回退原文。

---

## 7. 交付：一次交付多条

### 7.1 新类型

agent 的批量路径统一使用新增的 `BatchReply`（即使只有一条，也是 `Parts` 长度为 1）；老的 `Reply` 只保留给面板/调试等非 agent 单条调用。新增类型：

```go
type BatchReplyPart struct {
    Event     onebot.Event
    Sentences []string
    LongForm  bool
}

type BatchReply struct {
    Parts  []BatchReplyPart
    Anchor *conversation.LLMAnchor // 整批一个锚点
}
```

### 7.2 发送规则

- 每个 part 使用自己的触发事件做引用和 @：
  - 被点名：第一条动作 `Mention=true`、`Quote=true`；
  - 主动接话：第一条不 @，只引用；
  - 后续短句纯文本发送。
- 每个目标仍然最多 5 条消息（`maxReplyMessages`），不同目标分别计算。
- 发送台账 ID 继续用 `workspace|event.MessageID|第几条`，按目标天然区分，重试不会重复发。
- `recordSelfReply` 写入 `ReplyToID = event.MessageID`，出站消息天然记录“回复了哪条入站消息”（见 4.4）。
- 整批全部发完才推进锚点。
- 中途失败记日志/报警，不整批重跑。
- `recordSelfReply` 按 part 写回缓存与 state.db。
- `proactive.noteDirect` 每批结束后调用一次（有被 @ 回复时重置连续发言计数）。

---

## 8. 提示词与配置改动

### 8.1 prompt_system.yaml

- `internal.proactive_judge_output`
  - 改成 focus 列表契约；
  - 删除外部 `reply / long_form / reason`；
  - 明确“只输出要回复的 id；被 @ 的必须输出；空数组表示不回”。
- 新增 `internal.batch_reply_requirement`。
- 新增 `internal.batch_reply_output`。
- `internal.reply_rewrite`
  - 改成“输入多条草稿，输出每个 id 的短句列表”。

### 8.2 config/prompt.go

- 新增上述提示词的默认值与读取函数。
- 保持 system prompt 稳定：动态的 id / 原因 / 草稿只放 user 消息，保住前缀缓存。

### 8.3 pipeline 配置

- `config/section_pipeline.go`
  - `agent_max_batch`：新增/改名，默认 10。
  - `agent_linger_ms`：默认从 0 调整到 300ms。
- `config.yaml` 同步示例值。
- README / README_EN / docs/domains/speech.md 更新说明。

---

## 9. 必须保留的边界

| 场景 | 处理 |
| --- | --- |
| 关键字/人格消息 | 不再按每条消息的历史关键字人格分组；以本批**最新一条**命中的关键字/当前人格为准，整批共用一份 system prompt。之前的人格不保留 |
| `CommandRan`（#启动等） | 不参与关键字匹配，按当前人格直答；可加入默认组 |
| record-only 账号 | 不进批，逐条处理；被点名回固定话术 |
| 已回复消息 | 裁判前按聊天记录里 `reply_to` 过滤候选；裁判返回后再过滤一次；聊天记录仍保留作为上下文 |
| 会话开关关闭 | 不进批、不回，但仍上报 `EventReplied` |
| 窗口老化 | 逐条 `FindMsgIndex`，找不到的丢弃并记录 `window_too_small` |
| `RowID=0` | 聊天记录里没有 id，模型无法寻址；按单条生成处理，不能塞进列表契约 |
| 私聊 | 天然一批 1 条，不受影响 |
| 重试 | agent 重试只用于解码等无副作用失败；裁判/生成/交付失败不返回 `FailedItem` |
| 主动限流 | 冷却/间隔/连发上限按批级别判断；被 @ 不受限流阻断 |

---

## 10. 实施阶段

### 阶段 1：批量调度骨架

- `pipeline/consumer.go`：`takeBatch` 满批不等 linger。
- `config/section_pipeline.go` / `config.yaml`：新增/改名 `agent_max_batch`（默认 10），`agent_linger_ms` 默认 300。
- `bot/domains.go`：`handleAgent` 收集 `AgentUnit`，调用批量入口（先可内部按旧逻辑逐条执行，验证批调度）。
- 测试：4 条先到、处理中再来消息、不足一批时 linger。

### 阶段 2：裁判列表化

- `speech/proactive.go`：`judgeVerdict` 改为 `Focus []FocusItem`；解析、兼容、强制补 @ 目标。
- `speech/prompt.go` + `config/prompt.go` + `prompt_system.yaml`：新输出契约。
- `judgeLongForm` 改为调用批量裁判，取唯一目标的 `long_form`；不再保留旧的单条判断口径。
- 测试：列表解析、空列表、未知/重复 id、单条消息也必须输出列表、@ 强制补回。

### 阶段 3：生成与排版列表化

- `speech/generate.go`：新增批量生成；单条与多条统一输出 `replies` 列表。
- `speech/mcp_loop.go`：有工具时走“工具循环 + 结构化归属调用”。
- `speech/reply_format.go`：批量排版 schema 与 fallback。
- 测试：多 id 正常、缺 id 回退、long_form 跳过、单条输出长度为 1 的列表。

### 阶段 4：批量交付与 handleAgent 串通

- 新增 `speech/batch.go`。
- `speech/deliver.go`：`DeliverBatch`，按 part 发送、整批锚点；`recordSelfReply` 补写 `ReplyToID = event.MessageID`。
- `state/schema.go`：新增 `idx_messages_reply_to` 索引；窗口缺失时按 `messages.reply_to` 兜底查询。
- `bot/domains.go`：完整批量入口，逐条上报 `EventReplied`；裁判前/生成前过滤已回复目标。
- 测试：引用/@ 正确、每目标 ≤5 条、台账幂等、部分失败不重跑、已回复消息不再次进入目标。

### 阶段 5：文档与指标

- 更新 README、docs/domains/speech.md。
- 指标：
  - 裁判按目标数计 yes/no；
  - 新增单轮批量大小、批量生成/排版耗时；
  - 记录每个目标的 `reason` 和 `long_form`。

---

## 11. 测试计划

### 单元测试

- `parseJudgeVerdict`：列表、空列表、重复 id、未知 id、缺字段、旧格式。
- 被 @ 目标强制补回；裁判失败时 @ 仍回、非 @ 不回。
- 生成/排版：多 id、缺 id、long_form、单条消息输出长度为 1 的列表。
- 已回复过滤：bot 消息的 `ReplyToID` 命中候选、同一条目标多条出站消息去重、窗口缺失时走 DB 兜底查询。
- `parseSentenceReply` 列表化后的兼容形状。

### pipeline / bot 测试

- 4 条先到 → 一次取 4。
- 处理中再来 6 条 → 本轮结束后继续取。
- 不足一批时 linger 生效；满批不等 linger。
- 每个输入 item 都发一条 `EventReplied`。
- record-only、关闭、老化、关键字消息各走正确分支。
- 同群串行、不同群并行。

### 交付测试

- 每条回复引用/@ 自己的触发消息。
- 每目标最多 5 条。
- 台账 ID 唯一，重试不重复发送。
- 出站消息的 `ReplyToID` 指向对应入站消息。
- 整批成功才推进锚点；部分失败不重跑。
- 下一批窗口仍包含已回复消息，但它不会再次进入裁判目标。

### 集成 / e2e

- 4 条消息 → 1 次裁判、1 次生成、1 次排版、4 次交付。
- 2 条 @ + 2 条非 @ 混合。
- 生成期间再来消息，下一轮能取到。
- 第一轮回复过的消息仍在窗口里，第二轮不会被裁判再次选中。

---

## 12. 已确认决策

1. **批大小**
   - 配置项改名为 `pipeline.agent_max_batch`。
   - 默认每轮最多 10 条；积压超过 10 条时连续跑多轮，直到清空。

2. **focus 语义**
   - 旧的整体上下文 / 最后一条消息语义彻底去掉。
   - 裁判输出逐条 `judgements`（`reply` 默认 false），内部筛出 focus 列表；生成、排版使用 `replies` 列表格式，即使只有一条也输出长度为 1 的列表。
   - 2026-12-01 修正：裁判侧不再让模型直接输出 focus 列表（会诱发小模型多回），见第 4 节实施修正。

3. **关键字/人格消息**
   - 不再按每条消息的历史关键字人格分组。
   - 以本批最新一条命中的关键字/当前人格为准，整批共用一份 system prompt；之前的人格不保留。

4. **带 MCP 工具的多目标生成**
   - 采用“工具循环 + 结构化归属调用”：工具阶段保持原生 function calling，结束后再用一次 `ChatStructured` 输出 `replies` 列表。
   - 详细 5W1H 见 5.3.1。

5. **默认值**
   - `agent_max_batch` 默认 10。
   - `agent_linger_ms` 默认 300ms。

6. **已回复消息去重**
   - 已经被机器人回复过的消息，不再进入裁判目标列表；即使裁判要求回复，也要过滤掉。
   - 复用 `messages.reply_to`：`recordSelfReply` 写入 `ReplyToID = event.MessageID`，不新增表；数据落库后重启仍然有效。

---

## 13. 风险与注意事项

- **上下文膨胀**：批量越大，聊天记录 + 候选列表 + 多条回复越长；必须保留 `agent_max_batch` 上限和 token 护栏。
- **裁判/生成成本**：多目标一次调用通常比多次单条便宜，但工具模式多一次归属调用；需要指标验证。
- **回复顺序**：一次生成多条回复时，模型可能重复或互相引用；提示词要明确“每条独立回复，不要复述其他目标”。
- **关键字/人格**：整批以最新一条命中的关键字/当前人格为准；这是有意的取舍，代价是同一批里较早消息的历史人格不生效。
- **发送限流**：多目标 × 多短句可能触发平台限流；保留 `ReplySendInterval`，必要时在批次之间增加间隔。
- **幂等**：台账是最后一道防线；任何批量重试都必须先查台账，禁止重复发送。
- **已回复标记**：沿用 `messages.reply_to`，不新增表；历史数据 `reply_to` 为空时，升级后可能重复回复一次。bot 消息掉出内存窗口时按索引查库兜底。
