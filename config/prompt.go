package config

import (
	"fmt"
	"good-review-master/logutil"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"good-review-master/apppath"

	"gopkg.in/yaml.v3"
)

// defaultAddPersonaPrompt 是 #添加人格 生成提示词+人格时用的系统提示词兜底：
// 正常从 prompt_system.yaml 的 internal.add_persona 读取；老配置文件没有这一段时用这份，
// 避免升级后生成功能直接失效。
const defaultAddPersonaPrompt = `你是一个提示词工程师兼人格设计师。根据用户的要求，输出一个 JSON 对象，包含：
{
  "prompt": "指令的任务行为提示词（简洁有效）",
  "persona": {
    "identity": "身份背景（名字/年龄/职业/经历等，写具体可信的人物，不要堆砌标签）",
    "personality": ["性格特质列表（行为化描述，不写抽象形容词）"],
    "relationship": {"角色": "...", "对待方式": "..."},
    "system_prompt": "人格专属系统指令（行为边界/输出要求）",
    "emotion": {"维度名": "取值", "情绪反应性": "高/中/低", "...": "..."},
    "art": "人格上线时的字符画"
  }
}
要求：persona 前 5 个字段必须补全，不得缺省；art 也尽量给——1~3 行、每行不超过 12 个字符，
用符号勾出这个人物最认得出的轮廓（圆脸、上翘尾鳍、头顶两点当喷水，参考 ` + "`" + `( ˶•ᴗ•˶ )>~` + "`" + `），
最多在行尾加一个 emoji 点色（💙 🐳 🎀 🌊 ✨ 这类老符号；🫧 等新 emoji 在老客户端会显示成方块），
emoji 不能夹在图形中间（宽度不一致会把对齐推歪）。art 只放字符画本身，不要写人格名。
art 的每一行都从第一个字符开始，不许用行首空格摆位（QQ 会把行首空格吃掉，图会散架）。
不要用方块字符拼几十行大图（QQ 不是等宽字体，手机上会歪）。
只输出 JSON，不要多余解释。
如果用户没有指定回复长度，在生成的 prompt 里限制回复在 50 字左右；查询资料或新闻时可以扩展到 300 字左右。`

// 主动插话裁判（判断"要不要回"）的系统提示词兜底。正常从 prompt_system.yaml 的
// internal.proactive_judge_* 读取；老配置文件没有这几段时用这些兜底值。
//
// 拆成四段的理由：判定规则里混着两种东西——"这件事轮不到你插嘴"（对象、安全、时序、
// 能力）和"这个热闹值不值得凑"（氛围）。前者不该因为换了个活泼的人格就放开，后者恰恰
// 应该由人格决定。混在一段里，模型只能二选一：要么整体听人格的（该沉默时乱接话），
// 要么整体不听（人格形同虚设）。拆开之后，机械层给硬约束，氛围层给尺度。
//
// 内容必须逐字节稳定：裁判调用很频繁，固定的 system 前缀才能持续命中缓存。

// defaultProactiveJudgeRole 是判官的外壳：交代职责，并说明规则分两层、谁优先。
const defaultProactiveJudgeRole = `你是群聊机器人的发言决策器，只判断"本批候选里哪些消息值得回"，不写回复内容。判定对象是【需要判断的消息】里列出的候选消息。
【两层规则】下面分两层。机械层是硬约束（对象、安全、时序、能力），任何角色倾向都不能推翻；氛围层是软判断（该不该凑热闹、值不值得接），按机器人扮演的角色决定尺度。若本次给了角色设定，它只影响氛围层。`

// defaultProactiveJudgeMechanical 是判官不可被角色覆盖的那一层：每条都是"开口就是错"，
// 与角色是什么性格无关。
const defaultProactiveJudgeMechanical = `【机械层·命中就不回，角色倾向不得推翻】
1. 对象不是机器人：@ 别人、@ 其他机器人、@所有人、引用别人的话。@昵称(ID) 以括号里的 ID 与【机器人】行的 ID（短号 uN）比对；【机器人】行没有给 ID 时按昵称比对。对不上就是别人，一律不回。
2. 两人私聊式对话：互相称呼、连续来回、只涉及彼此。
3. 纯自言自语、公告、没有互动期待的陈述。
4. 已经有人回答或正在回答。
5. 刷屏、接龙、斗图、表情包刷屏、争吵起哄。
6. 个人隐私、敏感话题。
7. 回了也只能复读或说"不知道"。`

// defaultProactiveJudgeVibe 是判官里由角色决定尺度的那一层：没有哪一条能单独判死刑，
// 只有"这个角色在不在乎"能决定回不回。
const defaultProactiveJudgeVibe = `【氛围层·机械层没命中时才看】
默认克制：没有明确理由就不回，宁可少说，不要连续刷存在感。下面每条都是"值得开口"的理由，按机器人扮演的角色挑它在乎的那几条：
1. 在跟机器人说话：叫昵称、叫角色的名字、接着机器人上一句追问；
2. 向全群求助或提问，且机器人凭知识或工具能给出实质答案（在问某个具体群友、或明显在等别人回答的不算）；
3. 与这个角色的职责或兴趣相关（查资料、点评、解释规则、翻旧账……具体看角色）；
4. 机器人正在参与且话题未结束，补充有明显价值；
5. 图片是新闻截图、带文字截图或图表，且与上下文相关；
6. 大家正轻松玩梗、开玩笑，这个角色能自然接一句让气氛更好（偶尔为之，别连续跟）；
7. 群友话里有"求回应"的潜台词：分享趣事、自嘲、吐槽、抛梗，明显希望大家捧个场——这种常常值得回一句，别让对方冷场。
内敛、正式的角色通常只认前几条；外放、爱逗人的角色，第 6、7 条也成立。按"这个角色会不会这么做"判断，不要为了热闹硬接。`

// defaultProactiveJudgeOutput 是判官的输出契约：逐条判决（judgements），reply 默认 false。
// 放最后一段，让"只输出 JSON"是模型读到的最后一句。
const defaultProactiveJudgeOutput = `【输出】只输出 JSON，不要代码块、不要解释。
对【需要判断的消息】里的每一条候选逐条判断，每条都必须输出一个对象，id 原样复制：
- reply：默认且通常应为 false。只有当这条候选明确在找机器人（叫昵称、直接追问；@昵称(ID) 与【机器人】行的 ID 比对，没给 ID 时按昵称比对，@ 的是别人不算找机器人），或氛围层有非常明确的具体理由时才为 true；
  这条只是陈述/分享/公告、前面已经有人回答过类似内容、或你拿不准，一律 false；
- long_form：reply=true 时，这条是否需要查资料 / 正式知识型长篇解答。true：需要查证事实、新闻、数据、规则，或在解释概念、教程、对比等必须完整展开的问题；false：日常闲聊、接梗、简短问答；
- reason：不超过 20 字的理由，必须写具体依据，不能把陈述句说成提问。
可选候选里，同一话题的多条（同一个人连续追问、同一件事的不同说法、同一串互相接话）最多只选一条 reply=true：优先最新或信息最完整的那条，其余 false；不同话题可以各回一条。
格式：{"judgements": [{"id": 123, "reply": false, "long_form": false, "reason": "已有人回答"}]}`

// defaultJudgePersonaIntro 是判官人格片的外壳：只在群设了人格时出现，拼在四段规则之前。
// 必须写明"只决定氛围层"，否则人格会把机械层一起带走。
const defaultJudgePersonaIntro = `【你扮演的角色】以下是你在群里的人格，用来判断这件事与你是否相关、你愿不愿意接。它只决定氛围层的尺度，不改变机械层。`

// defaultReplyRequirement 是 @ 回复时 system prompt 里"【要求】"句的兜底：
// 正常从 prompt_system.yaml 的 internal.reply_requirement 读取，老配置文件没有这一段时用这份。
const defaultReplyRequirement = "【要求】发给你的内容是聊天记录，继续聊天或者执行指令后回复。"

// defaultBatchReplyRequirement 是批量回复时追加在【要求】句后面的批量契约：
// 一次为多条候选消息各写一条回复，按 id 归属。
const defaultBatchReplyRequirement = "【批量要求】本次需要回复多条消息。请只针对【需要回复的消息】里列出的 id 逐条作答，" +
	"每条回复独立成文、id 原样保留，不要合并、不要遗漏，也不要回复列表之外的消息。"

// defaultBatchReplyOutput 是批量生成的输出形状：固定指令放 system，具体 id 在 user 里。
const defaultBatchReplyOutput = `【批量输出】只输出 JSON，不要代码块、不要解释：
{"replies": [{"id": 123, "content": "这一条消息的回复"}]}
- id 原样复制【需要回复的消息】里列出的 id；
- 每条回复独立成文，不要合并、不要复述其它目标；
- 不在列表里的消息不要输出。`

// defaultImageDescribe 是"入库图片描述"的系统提示词兜底：
// 图片进群时把降采样图发回来，生成一句与聊天语境无关的内容摘要，供后续判断是否值得看原图。
const defaultImageDescribe = `你是一个图片描述器。用一两句话说明这张图里有什么，供后续判断是否值得仔细查看：
- 先说类型：新闻截图 / 聊天截图 / 图表 / 照片 / 梗图 / 表情包 / 其他；
- 再说主题（新闻标题、关键人物、数据、画面内容），不展开细节、不转录全文；
- 图里有人物/角色/动物时，必须描述其表情和情绪（如无奈、得意、惊讶、委屈、开心、冷漠），不要只写动作——"少女看向屏幕"不够，要写成"少女一脸无奈地看向屏幕"；
- 表情包/梗图要说清它表达的情绪或梗意；
- info_level：high=必须读图里的文字或数据才能回答，medium=有可用的信息但不密集，low=几乎无信息，none=纯表情/装饰；
- has_text：图里是否有清晰可读的文字；
- 只描述图本身，不要猜测图外的聊天语境；看不清就按低信息量处理。
只输出 JSON，不要解释。`

// defaultReplyRewrite 是"最终回复再排一次版"的系统提示词兜底：
// 模型出稿后，连同群聊记录一起发回来，用 JSON schema 约束成最多 N 句短句（N 在 user 消息里给）。
const defaultReplyRewrite = `你是群聊回复的排版器。用户消息里有群聊记录和机器人刚生成的多条回复，结合上下文逐条理解后把它们改写成短句（每条句数上限以用户消息为准）：
- 每条回复独立排版，id 原样保留，不要合并、不要遗漏；
- 句数由内容长短决定：短就 1~2 句，长才多拆几句；不要为了凑数把一句话硬拆成几句；
- 保持原回复的语气、人称和人格色彩：只调整断句和长度，不要改成生硬的书面语、客服腔或新闻播报腔；
- 可以适当删减，以应对多个短句的形式；
- 每句不要超过 100 字，口语化，像真人在群里发消息；
- 只输出 JSON，不要解释：{"replies": [{"id": 123, "sentences": ["第一句", "第二句"]}]}。键名必须是 replies / id / sentences，sentences 是字符串数组，一句一个元素。
  后端不支持 JSON schema 时（response_format 被降级），这一句就是唯一的形状约束，不要换成别的键名。`

// defaultProactiveRequirement 是主动插话（裁判判定要回后）生成回复时，
// system prompt 里"【要求】"那句的兜底：正常从 prompt_system.yaml 的
// internal.proactive_requirement 读取，老配置文件没有这一段时用这份。
const defaultProactiveRequirement = "【要求】发给你的内容是聊天记录。你判断值得参与后才被唤起（主动参与群聊），" +
	"请自然、简短地接话；不要复述别人说过的内容，也不要 @ 任何人。"

// CmdConf 指令配置（keyword + prompt + 可选人格）
type CmdConf struct {
	Keyword string   `yaml:"keyword"`
	Prompt  string   `yaml:"prompt"`
	Persona *Persona `yaml:"persona"` // 人格（必填：新增指令与示例全带；加载缺失仅告警不致命）
}

// RawJSON 承载 JSON 字段：YAML 里是单引号 JSON 字符串，LLM 输出里是原生 JSON。
// yaml.v3 不能直接把字符串解成 []byte，需要自定义解码。
type RawJSON []byte

// UnmarshalYAML 从单引号 JSON 字符串解码（写入端保证单引号包裹）
func (r *RawJSON) UnmarshalYAML(value *yaml.Node) error {
	var s string
	if err := value.Decode(&s); err != nil {
		return err
	}
	*r = RawJSON(s)
	return nil
}

// UnmarshalJSON 原生 JSON 解码（LLM 输出 {prompt, persona} 时使用）
func (r *RawJSON) UnmarshalJSON(data []byte) error {
	*r = append((*r)[:0], data...)
	return nil
}

// Persona 人格配置（5 个 essence 字段全必填，无特例；另有 1 个可选的展示字段 Art）。
// 有子字段的字段用 JSON（RawJSON）保存，LLM 自拟结构；纯叙述字段（Identity/SystemPrompt/Art）保持 YAML 文本。
// 曾设 8 字段（含 greeting/speech_style/examples），因"表演脚本"式的预设（固定开场白、口癖词表、
// few-shot 示例）导致回答过于固定、内容易流于刻板，已砍掉——说话方式完全交给 LLM 依据性格+情绪自然生成。
type Persona struct {
	Identity     string  `yaml:"identity" json:"identity"`           // 身份背景（必填，YAML 文本）
	Personality  RawJSON `yaml:"personality" json:"personality"`     // 性格特质（必填，JSON 数组，行为化描述）
	Relationship RawJSON `yaml:"relationship" json:"relationship"`   // 与群友的关系（必填，JSON 对象：角色/对待）
	SystemPrompt string  `yaml:"system_prompt" json:"system_prompt"` // 人格级系统指令（必填，YAML 文本）
	Emotion      RawJSON `yaml:"emotion" json:"emotion"`             // 情绪维度（必填，JSON 对象：维度→取值，核心）

	// Art 人格上线时的字符画（可选）：#启动 / #切换人格 成功后先发它，再补一行「<人格名>正在启动中...」。
	// 建议 1~3 行、每行不超过 12 字符：QQ 消息不是等宽字体，多行大图在手机上会歪。
	// 必须左对齐：QQ 会把行首空格吃掉，靠缩进摆位的图在群里会散架（发送前也会再抹一次）。
	// emoji 只能放行尾、只放一个（宽度不一致，夹在中间会把轮廓推歪；🫧 这类新符号老客户端会显示成方块）。
	// 留空只发那一行启动语。
	Art string `yaml:"art" json:"art"`
}

// PromptData 提示词可变部分的一份**完整快照**（发布后不可变）。
//
// 为什么需要这一层：热重载把 Reload 与路由重建带到了 informer 自己的 goroutine 上，
// 而消息分发、内部指令的异步任务也在读同一批数据。Go 的 map 并发读写是
// **fatal error 而不是竞态警告**——`concurrent map read and map write` 会直接带走进程。
// 所以约定变成：写侧构造全新的 map、一次性发布；读侧拿到的 map 永不被再改动。
//
// 与 config.Snapshot 是同一套思路，只是这里的数据是两张 map 而不是一个结构体。
type PromptData struct {
	CmdConfigs  map[string][]CmdConf
	SharedRules map[string]string
}

// PromptConfig 提示词配置（系统 + 自定义合并），支持热重载
type PromptConfig struct {
	systemPath string
	customPath string

	// writeMu 串行化所有写操作（Reload 与增删指令）。
	// 它们都是"读文件 → 改 → 写回"的整段事务，必须互斥，否则两次添加会互相覆盖。
	writeMu sync.Mutex

	// system 是 prompt_system.yaml 的解析结果；data 是它与自定义文件合并后的结果。
	// 两者都随 Reload 整体替换，读侧无锁。
	system atomic.Pointer[promptFile]
	data   atomic.Pointer[PromptData]
}

type promptFile struct {
	Cmd   map[string][]CmdConf `yaml:"cmd"`
	Rules map[string]string    `yaml:"rules"`
	// Internal 内置指令自己的提示词（如 add_persona），只从 prompt_system.yaml 读，不合并自定义文件
	Internal map[string]string `yaml:"internal"`
}

// LoadPromptConfig 加载提示词配置（系统 + 自定义合并）
func LoadPromptConfig(systemPath, customPath string) (*PromptConfig, error) {
	pc := &PromptConfig{
		systemPath: systemPath,
		customPath: customPath,
	}
	pc.Reload()
	return pc, nil
}

// Snapshot 返回当前提示词数据的一份不可变视图，**无锁**。
//
// 调用方可以一直持有它、反复读其中的 map——因为发布之后没有任何代码会再改动它们。
// 这与 config.Snapshot 的约定一致：用到时取一次，跨一次完整操作用一个。
func (pc *PromptConfig) Snapshot() *PromptData {
	return pc.data.Load()
}

// Reload 重新读取并合并提示词文件，然后一次性发布。
//
// 发布点是全类唯一的：build 只构造、不碰接收者，所以读侧要么看到完整的旧数据、
// 要么看到完整的新数据，不存在"合并到一半"的中间态。
func (pc *PromptConfig) Reload() {
	pc.writeMu.Lock()
	defer pc.writeMu.Unlock()

	system, data := pc.build()
	pc.system.Store(system)
	pc.data.Store(data)
}

// build 读取并合并提示词文件，返回全新的数据（不修改接收者）。
//
// 任何一步失败都返回一份**可用的空数据**而不是 nil：PromptData 的 map 若为 nil，
// 调用方 range 没问题但写入会 panic，而且 nil 会让"取快照"这件事变得需要判空。
func (pc *PromptConfig) build() (*promptFile, *PromptData) {
	system := &promptFile{Cmd: make(map[string][]CmdConf), Rules: make(map[string]string), Internal: make(map[string]string)}
	data := &PromptData{CmdConfigs: make(map[string][]CmdConf), SharedRules: make(map[string]string)}

	raw, err := os.ReadFile(pc.systemPath)
	if err != nil {
		destPath := apppath.GetWorkPath("prompt_system.yaml")
		if writeErr := writePromptSystem(destPath); writeErr != nil {
			logutil.Warn("无法创建 prompt_system.yaml，以空指令集启动", "err", writeErr)
			return system, data
		}
		logutil.Info("已创建 prompt_system.yaml", "path", destPath)
		raw = promptSystemExampleTemplate // 使用内嵌模板字节，落入下方解析逻辑
	}
	var systemCfg promptFile
	if err := yaml.Unmarshal(raw, &systemCfg); err != nil {
		logutil.Warn("prompt_system.yaml 格式错误，将以空指令集启动", "err", err)
		return system, data
	}
	if systemCfg.Cmd == nil {
		systemCfg.Cmd = make(map[string][]CmdConf)
	}
	if systemCfg.Rules == nil {
		systemCfg.Rules = make(map[string]string)
	}
	if systemCfg.Internal == nil {
		systemCfg.Internal = make(map[string]string)
	}
	// system 是"系统文件本身长什么样"，供 KeywordInSystemCmd / CategoryInSystemRule 判定；
	// 它与下面 data 里的合并结果必须分开：守卫要问的是"这个词在系统文件里吗"，
	// 而不是"合并后有没有"——后者会把用户自定义的指令误判成系统的。
	system = &systemCfg

	for name, entries := range systemCfg.Cmd {
		data.CmdConfigs[name] = append(data.CmdConfigs[name], entries...)
	}
	for category, rule := range systemCfg.Rules {
		data.SharedRules[category] = rule
	}

	// 合并 prompt_custom.yaml（缺失或格式错都不致命，用系统的即可）
	if customRaw, err := os.ReadFile(pc.customPath); err == nil {
		var customCfg promptFile
		if err := yaml.Unmarshal(customRaw, &customCfg); err != nil {
			logutil.Warn("prompt_custom.yaml 格式错误，跳过", "err", err)
		} else {
			for name, entries := range customCfg.Cmd {
				data.CmdConfigs[name] = append(data.CmdConfigs[name], entries...)
			}
			for category, rule := range customCfg.Rules {
				data.SharedRules[category] = rule
			}
		}
	}

	// persona 必填（无特例）：旧配置可能缺失，告警但不致命（该指令不渲染人格块）
	for name, entries := range data.CmdConfigs {
		for _, entry := range entries {
			if entry.Persona == nil {
				logutil.Warn("指令缺少 persona，将不渲染人格块", "keyword", entry.Keyword, "category", name)
			}
		}
	}
	return system, data
}

// getSystemPrompt 返回 prompt_system.yaml 解析结果（随 Reload 整体替换，读侧无锁）
func (pc *PromptConfig) getSystemPrompt() *promptFile {
	return pc.system.Load()
}

// AddPersonaPrompt 返回 #添加人格 调用大模型时使用的系统提示词。
func (pc *PromptConfig) AddPersonaPrompt() string {
	return pc.internalPrompt("add_persona", defaultAddPersonaPrompt)
}

// ProactiveJudgeRole 返回判官外壳（职责 + 分层声明）。
func (pc *PromptConfig) ProactiveJudgeRole() string {
	return pc.internalPrompt("proactive_judge_role", defaultProactiveJudgeRole)
}

// ProactiveJudgeMechanical 返回判官的机械层：对象、安全、时序、能力，角色不得覆盖。
func (pc *PromptConfig) ProactiveJudgeMechanical() string {
	return pc.internalPrompt("proactive_judge_mechanical", defaultProactiveJudgeMechanical)
}

// ProactiveJudgeVibe 返回判官的氛围层：该不该凑热闹，尺度由人格决定。
func (pc *PromptConfig) ProactiveJudgeVibe() string {
	return pc.internalPrompt("proactive_judge_vibe", defaultProactiveJudgeVibe)
}

// ProactiveJudgeOutput 返回判官的输出契约（focus / long_form / JSON 形状）。
func (pc *PromptConfig) ProactiveJudgeOutput() string {
	return pc.internalPrompt("proactive_judge_output", defaultProactiveJudgeOutput)
}

// JudgePersonaIntro 返回判官人格片的外壳（只在群设了人格时使用）。
func (pc *PromptConfig) JudgePersonaIntro() string {
	return pc.internalPrompt("proactive_judge_persona_intro", defaultJudgePersonaIntro)
}

// ReplyRequirement 返回 @ 回复时 system prompt 里的【要求】句。
func (pc *PromptConfig) ReplyRequirement() string {
	return pc.internalPrompt("reply_requirement", defaultReplyRequirement)
}

// BatchReplyRequirement 返回批量回复时追加在【要求】句后的批量契约。
func (pc *PromptConfig) BatchReplyRequirement() string {
	return pc.internalPrompt("batch_reply_requirement", defaultBatchReplyRequirement)
}

// BatchReplyOutput 返回批量生成的 JSON 输出契约（固定指令，missing 时用内置默认值）。
func (pc *PromptConfig) BatchReplyOutput() string {
	return pc.internalPrompt("batch_reply_output", defaultBatchReplyOutput)
}

// ProactiveRequirement 返回主动插话生成回复时 system prompt 里的【要求】句。
func (pc *PromptConfig) ProactiveRequirement() string {
	return pc.internalPrompt("proactive_requirement", defaultProactiveRequirement)
}

// ReplyRewritePrompt 返回"把最终回复改写成短句"请求的系统提示词。
// 句数上限不写在这里：它随配置变化，放在 user 消息里，system 保持稳定以命中缓存。
func (pc *PromptConfig) ReplyRewritePrompt() string {
	return pc.internalPrompt("reply_rewrite", defaultReplyRewrite)
}

// ImageDescribePrompt 返回"入库图片描述"的系统提示词（prompt_system.yaml 的
// internal.image_describe）。描述只写图本身，跨群/跨账号复用。
func (pc *PromptConfig) ImageDescribePrompt() string {
	return pc.internalPrompt("image_describe", defaultImageDescribe)
}

// internalPrompt 取 prompt_system.yaml 的 internal.<key>；缺失或为空时退回内置默认值，
// 让升级前创建的 prompt_system.yaml 继续可用。
func (pc *PromptConfig) internalPrompt(key, fallback string) string {
	if cfg := pc.getSystemPrompt(); cfg != nil {
		if p := strings.TrimSpace(cfg.Internal[key]); p != "" {
			return p
		}
	}
	return fallback
}

// KeywordInSystemCmd 检查 keyword 是否在 prompt_system.yaml 任意 category 中存在
func (pc *PromptConfig) KeywordInSystemCmd(keyword string) bool {
	cfg := pc.getSystemPrompt()
	if cfg == nil {
		return false
	}
	for _, entries := range cfg.Cmd {
		for _, entry := range entries {
			if entry.Keyword == keyword {
				return true
			}
		}
	}
	return false
}

// DeleteCommand 从 prompt_custom.yaml 删除指令（按 keyword 全局匹配）
func (pc *PromptConfig) DeleteCommand(keyword string) error {
	pc.writeMu.Lock()
	defer pc.writeMu.Unlock()
	raw, err := os.ReadFile(pc.customPath)
	if err != nil {
		return err
	}
	var cfg promptFile
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return err
	}
	for cat, entries := range cfg.Cmd {
		for i, entry := range entries {
			if entry.Keyword == keyword {
				cfg.Cmd[cat] = append(entries[:i], entries[i+1:]...)
				return writePromptCustom(pc.customPath, &cfg)
			}
		}
	}
	return fmt.Errorf("未找到该指令: %s", keyword)
}

// AddCommand 添加指令到 prompt_custom.yaml（全局 keyword 唯一，最后写入生效）
func (pc *PromptConfig) AddCommand(category, keyword, promptText string, persona *Persona) error {
	pc.writeMu.Lock()
	defer pc.writeMu.Unlock()
	var cfg promptFile
	raw, err := os.ReadFile(pc.customPath)
	if err == nil {
		if err := yaml.Unmarshal(raw, &cfg); err != nil {
			return err
		}
	}
	if cfg.Cmd == nil {
		cfg.Cmd = make(map[string][]CmdConf)
	}

	// 全局去重：keyword 在所有 category 中唯一，已有则移除（move 语义 / 最后写入生效）
	removedFrom := ""
	for cat, entries := range cfg.Cmd {
		filtered := entries[:0]
		for _, entry := range entries {
			if entry.Keyword != keyword {
				filtered = append(filtered, entry)
			} else if cat != category {
				removedFrom = cat
			}
		}
		if len(filtered) == 0 {
			delete(cfg.Cmd, cat)
		} else if len(filtered) != len(entries) {
			cfg.Cmd[cat] = filtered
		}
	}

	cfg.Cmd[category] = append(cfg.Cmd[category], CmdConf{Keyword: keyword, Prompt: promptText, Persona: persona})

	if removedFrom != "" {
		logutil.Info("关键字跨类别移动", "keyword", keyword, "from", removedFrom, "to", category)
	}

	return writePromptCustom(pc.customPath, &cfg)
}

// CategoryInSystemRule 检查规则 category 是否在 prompt_system.yaml 中存在
func (pc *PromptConfig) CategoryInSystemRule(category string) bool {
	cfg := pc.getSystemPrompt()
	if cfg == nil {
		return false
	}
	_, ok := cfg.Rules[category]
	return ok
}

// AddRule 添加/更新规则到 prompt_custom.yaml
func (pc *PromptConfig) AddRule(category, ruleText string) error {
	pc.writeMu.Lock()
	defer pc.writeMu.Unlock()
	var cfg promptFile
	raw, err := os.ReadFile(pc.customPath)
	if err == nil {
		if err := yaml.Unmarshal(raw, &cfg); err != nil {
			return err
		}
	}
	if cfg.Rules == nil {
		cfg.Rules = make(map[string]string)
	}
	cfg.Rules[category] = ruleText
	return writePromptCustom(pc.customPath, &cfg)
}

// DeleteRule 删除 prompt_custom.yaml 中的规则
func (pc *PromptConfig) DeleteRule(category string) error {
	pc.writeMu.Lock()
	defer pc.writeMu.Unlock()
	raw, err := os.ReadFile(pc.customPath)
	if err != nil {
		return err
	}
	var cfg promptFile
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return err
	}
	if _, ok := cfg.Rules[category]; !ok {
		return fmt.Errorf("未找到该类型规则: %s", category)
	}
	delete(cfg.Rules, category)
	return writePromptCustom(pc.customPath, &cfg)
}

// CustomPromptPath 导出 customPromptPath（供 main.go 使用）
func CustomPromptPath(systemPath string) string {
	return filepath.Join(filepath.Dir(systemPath), "prompt_custom.yaml")
}

// writePromptCustom 写入 prompt_custom.yaml，强制 prompt/rule 使用 | 格式
func writePromptCustom(path string, cfg *promptFile) error {
	var buf strings.Builder
	if len(cfg.Cmd) > 0 {
		buf.WriteString("cmd:\n")
		for catName, entries := range cfg.Cmd {
			buf.WriteString("  " + catName + ":\n")
			for _, entry := range entries {
				buf.WriteString("    - keyword: \"" + entry.Keyword + "\"\n")
				buf.WriteString("      prompt: |\n")
				for _, line := range strings.Split(entry.Prompt, "\n") {
					buf.WriteString("        " + line + "\n")
				}
				if entry.Persona != nil {
					buf.WriteString("      persona:\n")
					writePromptYAMLBlock(&buf, "        ", "identity", entry.Persona.Identity)
					writePromptJSONField(&buf, "        ", "personality", entry.Persona.Personality)
					writePromptJSONField(&buf, "        ", "relationship", entry.Persona.Relationship)
					writePromptYAMLBlock(&buf, "        ", "system_prompt", entry.Persona.SystemPrompt)
					writePromptJSONField(&buf, "        ", "emotion", entry.Persona.Emotion)
				}
			}
		}
	}
	if len(cfg.Rules) > 0 {
		buf.WriteString("rules:\n")
		for catName, rule := range cfg.Rules {
			buf.WriteString("  " + catName + ": |\n")
			for _, line := range strings.Split(rule, "\n") {
				buf.WriteString("    " + line + "\n")
			}
		}
	}
	return os.WriteFile(path, []byte(buf.String()), 0644)
}

// writePromptYAMLBlock 写 YAML 文本块（key: |- 去掉尾部换行，保证回读无拖尾 \n）
func writePromptYAMLBlock(buf *strings.Builder, indent, key, text string) {
	buf.WriteString(indent + key + ": |-\n")
	for _, line := range strings.Split(text, "\n") {
		buf.WriteString(indent + "  " + line + "\n")
	}
}

// writePromptJSONField 写单引号 JSON 字符串字段（JSON 内部单引号按 YAML 规则转义为 ”）
func writePromptJSONField(buf *strings.Builder, indent, key string, raw []byte) {
	escaped := strings.ReplaceAll(string(raw), "'", "''")
	buf.WriteString(indent + key + ": '" + escaped + "'\n")
}

// writePromptSystem 写入 prompt_system.yaml（首次启动从内嵌模板自动创建）
func writePromptSystem(path string) error {
	return os.WriteFile(path, promptSystemExampleTemplate, 0644)
}
