package speech

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"good-review-master/config"
	"good-review-master/conversation"
	"good-review-master/llm"
	"good-review-master/logutil"
	"good-review-master/mcpserver"
	"good-review-master/onebot"
	"good-review-master/telemetry"
)

// 主动插话：没有被 @ 时，先让一个轻量"裁判"调用判断要不要接话，
// 判定为要才走与普通 @ 相同的生成链路。设计上的四个关键点：
//
//  1. 两步：裁判只输出 {reply, long_form, focus, reason}，不带 MCP 工具；
//     它拿到的是**判官视角的人格片**（只有身份/性格/与群友的关系，见 judge_persona.go），
//     不是生成用的完整人格块。绝大多数消息止步于此，成本远低于每次都跑完整锐评。
//  2. 默认沉默：解析失败、超时、报错一律按"不回"处理（fail closed）。
//  3. 每 (工作空间, 群) 串行：Router 本来就是每工作空间一个，所以这里的
//     状态表按 groupID 建键即可。运行期间新消息只覆盖单槽 pending（latest-wins），
//     不排队、不并发——群里刷屏时旧消息不会攒成一串过期判定。
//  4. 三重限流：发言后冷却、判定最小间隔、同一话题连续发言上限。
//
// 显式 @ 的回复不经过这里：handler 会直接走 RouteMessage → chatReview；
// TryProactive 自己也会再检查一次 mention 并转给 RouteMessage，点名绝不进裁判。

// proactiveSilenceReset 群静默超过这个时长视为新话题，连续发言计数清零。
const proactiveSilenceReset = 5 * time.Minute

// proactiveVerdictSchema 裁判输出的 JSON Schema：逐条判决（judgements）。
// 提示词只要求输出需要回复的候选，因此输出里的 reply 恒为 true；保留 reply 字段
// 是为了让"要不要回"仍是显式信号，而不是靠"是否出现在列表里"隐式表达。
// strict 模式的硬要求：所有属性都进 required、additionalProperties 必须是 false。
var proactiveVerdictSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "judgements": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "id":        {"type": "integer", "description": "候选消息的 message_id，原样复制"},
          "reply":     {"type": "boolean", "description": "这条消息是否需要机器人回复；出现即 true"},
          "long_form": {"type": "boolean", "description": "是否需要查资料或正式知识型长篇解答"},
          "reason":    {"type": "string",  "description": "不超过 20 字的理由"}
        },
        "required": ["id", "reply", "long_form", "reason"],
        "additionalProperties": false
      }
    }
  },
  "required": ["judgements"],
  "additionalProperties": false
}`)

// JudgementItem 裁判对单条候选的判决。
type JudgementItem struct {
	ID       int64  `json:"id"`
	Reply    bool   `json:"reply"`
	LongForm bool   `json:"long_form"`
	Reason   string `json:"reason"`
}

// judgeVerdict 裁判结论：focus 里每条 = 一条要回复的消息（由 reply=true 的判决筛出）。
// 空列表表示本批都不回。旧的整体上下文/最后一条消息语义已去掉。
type judgeVerdict struct {
	Focus []FocusItem `json:"focus"`
}

// hasFocus 本批是否有要回复的消息。
func (v judgeVerdict) hasFocus() bool { return len(v.Focus) > 0 }

// proactiveCandidate 一个等待判定的消息（可能是运行期间被覆盖后剩下的最新一条）。
type proactiveCandidate struct {
	event    onebot.Event
	content  string
	snapshot []conversation.Message // 提交时的冻结窗口；nil = 判定时现读缓存
	id       botIdentity            // 机器人身份；零值表示调用方没带，判定/生成时现查
}

// proactiveGroup 一个机器人在一个群里的主动插话状态。
type proactiveGroup struct {
	running     bool                // 有 worker 在跑（覆盖"判定 + 生成"两段）
	pending     *proactiveCandidate // 单槽：运行期间新消息只覆盖，不排队
	lastJudgeAt time.Time           // 上次判定**开始**时刻；判定间隔从这一刻算，含本轮大模型耗时
	lastReplyAt time.Time           // 上次发言时刻（冷却）
	streak      int                 // 当前话题里连续主动发言次数
	lastActive  time.Time           // 群里最后一次活动（静默重置 streak）
}

// proactiveRegistry 主动插话状态表。Router 每个工作空间一份，
// 所以键只有 groupID 时语义就是 (workspace, group) 联合。
type proactiveRegistry struct {
	mu     sync.Mutex
	groups map[string]*proactiveGroup
}

// group 取（必要时创建）某个群的状态；调用方必须持锁。
func (p *proactiveRegistry) group(groupID string) *proactiveGroup {
	if p.groups == nil {
		p.groups = make(map[string]*proactiveGroup)
	}
	g := p.groups[groupID]
	if g == nil {
		g = &proactiveGroup{}
		p.groups[groupID] = g
	}
	return g
}

// enqueue 把一条消息交给主动链路。同步、零大模型调用。
//
// 返回 true 表示当前没有 worker，调用方负责起 goroutine；
// 返回 false 表示已被拒（限流/上限）或已合并进运行中的 worker。
func (p *proactiveRegistry) enqueue(groupID string, cand *proactiveCandidate, cfg *config.Config, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	g := p.group(groupID)
	// 静默太久视为新话题：连续发言计数清零
	if !g.lastActive.IsZero() && now.Sub(g.lastActive) > proactiveSilenceReset {
		g.streak = 0
	}
	g.lastActive = now

	// 已经有 worker 在跑：只更新单槽，冷却/上限交给 worker 出队时复查。
	// 这里不能做间隔检查——lastJudgeAt 刚被前一次判定写过，会把运行期间的消息全丢掉。
	if g.running {
		g.pending = cand
		return false
	}

	if g.streak >= cfg.ProactiveMaxStreak {
		return false
	}
	if coolingDown(g, cfg, now) {
		return false
	}
	if g.lastJudgeAt.Add(cfg.ProactiveJudgeEvery).After(now) {
		return false
	}

	// 判定间隔从"上次判定开始"算：本轮裁判+生成的耗时已经包含在间隔里。
	// 因此单轮耗时 ≥ 间隔时，下一条会立刻接上；间隔内的新消息直接丢弃，不排队延后。
	g.running = true
	g.pending = cand
	return true
}

// next 供 worker 出队：取走 pending 并复查限流。
// done=true 表示没有待处理消息、worker 应退出（running 已复位）；
// cand=nil 且 done=false 表示这条被丢弃，worker 继续看下一条。
func (p *proactiveRegistry) next(groupID string, cfg *config.Config, now time.Time) (*proactiveCandidate, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	g := p.group(groupID)
	if !g.lastActive.IsZero() && now.Sub(g.lastActive) > proactiveSilenceReset {
		g.streak = 0
	}
	g.lastActive = now

	cand := g.pending
	g.pending = nil
	if cand == nil {
		g.running = false
		return nil, true
	}
	if g.streak >= cfg.ProactiveMaxStreak || coolingDown(g, cfg, now) ||
		g.lastJudgeAt.Add(cfg.ProactiveJudgeEvery).After(now) {
		// 间隔没过：这条待判消息直接丢弃（不是留到间隔结束后补判）。
		// lastJudgeAt 是上一轮的开始时刻，所以上一轮跑得越久，这里越容易直接放行。
		return nil, false
	}
	g.lastJudgeAt = now
	return cand, false
}

// recordReply 记录一次主动发言：冷却起点、连续计数。
// 不存"上次说了什么"——那句话已经作为机器人自己的一行进聊天记录/缓存了，裁判直接能看到。
func (p *proactiveRegistry) recordReply(groupID string, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()

	g := p.group(groupID)
	g.lastReplyAt = now
	g.streak++
}

// noteDirect 被点名/引用后的回复：对话对象切回了机器人，
// 连续主动发言计数清零；同时机器人刚说过话，主动链路也要等冷却。
func (p *proactiveRegistry) noteDirect(groupID string, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()

	g := p.group(groupID)
	g.streak = 0
	g.lastReplyAt = now
}

// abandon worker 退出/panic 时兜底复位，避免一个群被永久锁死。
func (p *proactiveRegistry) abandon(groupID string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	g := p.group(groupID)
	g.running = false
	g.pending = nil
}

// allowBatch 批量路径进裁判前的粗门控：冷却、判定间隔、连续发言上限。
// 和 enqueue 的区别是不排队、不置 running——批处理本身由节点串行保证。
func (p *proactiveRegistry) allowBatch(groupID string, cfg *config.Config, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	g := p.group(groupID)
	if g.running {
		return false
	}
	if !g.lastActive.IsZero() && now.Sub(g.lastActive) > proactiveSilenceReset {
		g.streak = 0
	}
	g.lastActive = now
	if g.streak >= cfg.ProactiveMaxStreak {
		return false
	}
	if coolingDown(g, cfg, now) {
		return false
	}
	return !g.lastJudgeAt.Add(cfg.ProactiveJudgeEvery).After(now)
}

// proactiveBudget 本批还能说几句主动接话：连续发言上限减去已经用掉的次数。
// allowBatch 已经放行时才调用；静默已久同样视为新话题、预算重新给满。
func (p *proactiveRegistry) proactiveBudget(groupID string, cfg *config.Config, now time.Time) int {
	p.mu.Lock()
	defer p.mu.Unlock()

	g := p.group(groupID)
	if !g.lastActive.IsZero() && now.Sub(g.lastActive) > proactiveSilenceReset {
		g.streak = 0
	}
	if cfg.ProactiveMaxStreak <= 0 {
		return 0
	}
	return max(0, cfg.ProactiveMaxStreak-g.streak)
}

// noteJudge 记录本批裁判开始时刻（判定间隔从这一刻算）。
func (p *proactiveRegistry) noteJudge(groupID string, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()

	g := p.group(groupID)
	g.lastJudgeAt = now
	g.lastActive = now
}

func coolingDown(g *proactiveGroup, cfg *config.Config, now time.Time) bool {
	return !g.lastReplyAt.IsZero() && g.lastReplyAt.Add(cfg.ProactiveCooldown).After(now)
}

// proactiveGroupAllowed 主动插话只在主号群生效：该群开启普通聊天且本 workspace
// 映射到某个活跃项目（super agent 所在 workspace 的群）。未注入群配置时（单测）
// 不做限制，保持纯配置开关的行为。
func (r *Router) proactiveGroupAllowed(groupID string) bool {
	if r.settings == nil {
		return true
	}
	return r.settings.ChatEnabled(groupID) && r.settings.MappedToProject(groupID)
}

// TryProactive 是非 @ 消息的入口：先做零成本的代码门控，再异步判定+回复。
//
// 必须在消息已写入缓存之后调用（缓存里才有完整窗口）。
func (r *Router) TryProactive(ctx context.Context, event onebot.Event, groupID, content string) {
	r.tryProactive(ctx, event, groupID, content, nil, false, botIdentity{})
}

// TryProactiveNow 是 agent 的同步入口：提交后在当前 goroutine 里处理完 latest-wins
// 队列再返回，保证同一会话的 Agent 任务严格串行（全局并发由节点池控制）。
// id 是 sync 入库时带下来的机器人身份；老调用方传零值，内部退回现查。
func (r *Router) TryProactiveNow(ctx context.Context, event onebot.Event, groupID, content string, snapshot []conversation.Message, id botIdentity) {
	r.tryProactive(ctx, event, groupID, content, snapshot, true, id)
}

func (r *Router) tryProactive(ctx context.Context, event onebot.Event, groupID, content string, snapshot []conversation.Message, sync bool, id botIdentity) {
	// 点名（@ 本账号）必须回答，绝不经过裁判：裁判默认沉默，问它等于可能不回。
	// handler 已在入口把 @ 分给 RouteMessage，这里再兜一层，任何调用方都不能
	// 把点名消息送进"要不要回"的判定。
	if event.MentionsBot() || event.AdapterAtMe() {
		if sync {
			r.RouteMessageNow(ctx, content, event, groupID, snapshot, id)
		} else {
			r.RouteMessage(ctx, content, event, groupID)
		}
		return
	}
	cfg := r.appCfg()
	if !cfg.ProactiveEnabled || groupID == "" {
		return
	}
	// 机器人发言不作触发源；主动插话只在主号（映射到项目的 workspace）并且该群
	// 开启聊天（chat_enabled=1）的群生效。
	if isPeerRobot(cfg, event.UserID) || !r.proactiveGroupAllowed(groupID) {
		return
	}
	// 定向消息：@全体、引用某人、@ 了别的群友——都属于有明确对象的对话，
	// 主动插话不介入。回复机器人消息在 v1 里也归到"引用"一并跳过。
	if event.MentionsAll() || event.QuotedMessageID() != "" || event.QuotedRefIdx() != "" {
		return
	}
	if mentionsOther(event) {
		return
	}
	if botID := event.BotID(); botID != "" && event.UserID == botID {
		return
	}
	// 纯图片/表情消息：没有看图能力就直接放弃，省掉一次注定无意义的裁判
	if isPlaceholderOnly(content) && (cfg.ProactiveJudgeImages <= 0 || cfg.LLMConfig.ImageMax <= 0) {
		return
	}

	cand := &proactiveCandidate{event: event, content: content, snapshot: snapshot, id: id}
	if !r.proactive.enqueue(groupID, cand, cfg, time.Now()) {
		return
	}
	if sync {
		r.runProactive(ctx, groupID)
		return
	}
	r.GoCtx(ctx, func(workerCtx context.Context) error {
		// 只有异常退出（panic）才需要兜底复位：正常路径由 next() 在发现空槽时
		// 复位 running。用 done 标记避免误清掉"本 worker 结束后新启动的 worker"的状态。
		finished := false
		defer func() {
			if !finished {
				r.proactive.abandon(groupID)
			}
		}()
		r.runProactive(workerCtx, groupID)
		finished = true
		return nil
	})
}

// runProactive 每 (工作空间, 群) 的唯一 worker：串行处理 pending，直到队列空。
func (r *Router) runProactive(ctx context.Context, groupID string) {
	for {
		cfg := r.appCfg()
		cand, done := r.proactive.next(groupID, cfg, time.Now())
		if done {
			return
		}
		if ctx.Err() != nil {
			r.proactive.abandon(groupID)
			return
		}
		if cand == nil {
			continue
		}
		r.handleProactive(ctx, cand, groupID, cfg)
	}
}

// handleProactive 对一个候选消息执行"选窗 → 裁判 → 必要时生成并发送"。
// 这是 TryProactive 单条入口用的旧链路；agent 批量入口走 RunAgentBatch。
func (r *Router) handleProactive(ctx context.Context, cand *proactiveCandidate, groupID string, cfg *config.Config) {
	// 图片只下载一次：裁判看它决定要不要回，生成时也直接复用这份像素。
	images := r.judgeImages(ctx, cand.event, cfg)
	id := r.identityFor(groupID, cand.event, cfg, cand.id)

	// 选窗放在裁判之前，算出来的这一份同时交给裁判和生成。
	window := r.proactiveWindow(cand, groupID, cfg, id)
	if len(window) == 0 {
		logutil.Warn("没有可判定的聊天记录，本条不处理", "group", groupID)
		return
	}

	verdict, err := r.judgeProactive(ctx, groupID, id, cand.content, cfg, images, window, false)
	if err != nil {
		telemetry.ProactiveJudgeTotal.WithLabelValues(r.workspace, telemetry.ProactiveJudgeError).Inc()
		logutil.Warn("主动判定失败，本条不回复", "group", groupID, "err", err)
		return
	}
	if !verdict.hasFocus() {
		telemetry.ProactiveJudgeTotal.WithLabelValues(r.workspace, telemetry.ProactiveJudgeNo).Inc()
		logutil.Info("主动判定：不回复", "group", groupID)
		return
	}
	item := verdict.Focus[0]
	telemetry.ProactiveJudgeTotal.WithLabelValues(r.workspace, telemetry.ProactiveJudgeYes).Inc()
	logutil.Info("主动判定：回复", "group", groupID, "long_form", item.LongForm, "reason", item.Reason)

	systemPrompt := r.proactiveSystemPrompt(cfg, cand.event, groupID, id)
	sent := r.replyWithWindow(ctx, replyParams{
		event: cand.event, groupID: groupID, cfg: cfg,
		systemPrompt: systemPrompt, keywordPrompt: "",
		mention: false, images: images, window: window, verdict: &verdict, id: id,
	})
	if sent {
		r.proactive.recordReply(groupID, time.Now())
	}
}

// proactiveWindow 在裁判之前就把这次要用的窗口定下来。
// 裁判与随后的生成看同一段记录，避免两边各算各的。
func (r *Router) proactiveWindow(cand *proactiveCandidate, groupID string, cfg *config.Config, id botIdentity) []conversation.Message {
	msgs := cand.snapshot
	if msgs == nil {
		msgs = r.cacheStore().GetGroupCache(groupID, cfg.MaxCacheMsg).GetAll()
	}
	// 和生成链路一样截到候选消息为止：worker 判定时缓存里可能已经有更新的消息，
	// 不能让裁判去判比触发消息更晚的内容。
	msgs = cutAtMessage(msgs, cand.event.MessageID)
	if len(msgs) == 0 {
		return nil
	}
	return r.selectChatWindow(msgs, groupID, r.proactiveSystemPrompt(cfg, cand.event, groupID, id), cfg)
}

// proactiveSystemPrompt 主动插话的 system prompt：在普通问答基础上换成
// "主动参与"的要求（原始提示词里那句"根据最后@你的群友"在这里不成立）。
// 人格块与直答一样由 ComposeProactiveSystemPrompt 放在最前。
func (r *Router) proactiveSystemPrompt(cfg *config.Config, event onebot.Event, groupID string, id botIdentity) string {
	return composeSystemPromptFor(cfg, id.Name, id.ShortID, r.groupPersonaBlock(groupID),
		r.promptCfg.ProactiveRequirement())
}

// judgeSystemPrompt 拼主动判定与直答判定共用的 system prompt：
// 人格片（群设了人格时才有）→ 判官外壳 → 机械层 → 氛围层 → 输出契约。
//
// 人格片按群变化，放最前面之后，同一个群后面的四段永远逐字节一致，
// 于是每个群各自形成一条稳定的缓存前缀。没有群人格时只少第一段。
func (r *Router) judgeSystemPrompt(groupID string) string {
	if b, ok := r.getGroupPersona(groupID); ok {
		return composeJudgeSystem(r.promptCfg, &b.persona)
	}
	return composeJudgeSystem(r.promptCfg, nil)
}

// judgeProactive 单条入口：把一条消息包装成候选列表后走批量裁判。
// 任何失败都由调用方按"不回"处理。mention=true 表示这条本身 @ 了机器人（或私聊），
// 必须进 focus，只借裁判拿 long_form。
func (r *Router) judgeProactive(ctx context.Context, groupID string, id botIdentity, content string, cfg *config.Config, images []llm.Image, window []conversation.Message, mention bool) (judgeVerdict, error) {
	// 纯图片消息但一张都没读到：裁判看不到内容，只能按"不回"处理（直答链路不受此限）
	if !mention && isPlaceholderOnly(content) && len(images) == 0 {
		return judgeNo("纯图片消息未能读取到图片"), nil
	}
	return r.judgeCandidates(ctx, groupID, id, "", cfg,
		[]judgeCandidate{{ID: 0, Addressed: mention}}, images, nil, window)
}

// judgeCandidates 批量裁判：一次问清"本批候选里哪些值得回"。
// 返回的 focus 已做归属校验：未知 id 丢弃、被点名的候选被漏掉时强制补入。
// imageOwners 与 images 按顺序一一对应，用来在 user 消息里标明每张图属于哪条消息。
func (r *Router) judgeCandidates(ctx context.Context, groupID string, id botIdentity, chatLog string, cfg *config.Config, candidates []judgeCandidate, images []llm.Image, imageOwners []int64, window []conversation.Message) (judgeVerdict, error) {
	if len(window) == 0 {
		return judgeVerdict{}, fmt.Errorf("没有可判定的聊天记录")
	}
	if len(candidates) == 0 {
		return judgeVerdict{Focus: []FocusItem{}}, nil
	}

	dataURLs := make([]string, 0, len(images))
	for _, img := range images {
		dataURLs = append(dataURLs, llm.DataURL(img.MIMEType, img.Data))
	}
	if chatLog == "" {
		chatLog = r.chatLog(groupID, window)
	}
	userText := buildJudgeText(chatLog, id.Name, id.ShortID, len(dataURLs) > 0, candidates, imageOwners)
	// 裁判提示词来自 prompt_system.yaml 的 internal.proactive_judge_*（缺失时用内置默认值）。
	// 内容必须逐字节稳定才能持续命中 prompt 缓存；动态内容都在 user 消息里。
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: r.judgeSystemPrompt(groupID)},
		{Role: llm.RoleUser, Content: userText, ImageDataURLs: dataURLs},
	}

	timeout := cfg.ProactiveJudgeTimeout
	if timeout <= 0 {
		timeout = cfg.LLMTimeout
	}
	judgeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	resp, err := r.llmClient.ChatJSON(judgeCtx, messages, proactiveVerdictSchema)
	if err != nil {
		return judgeVerdict{}, err
	}
	verdict, err := parseJudgeVerdict(resp.Content)
	if err != nil {
		return judgeVerdict{}, err
	}
	return reconcileFocus(verdict, candidates), nil
}

// reconcileFocus 校验裁判的 id 归属，并保证被点名的候选一定被回复。
func reconcileFocus(verdict judgeVerdict, candidates []judgeCandidate) judgeVerdict {
	known := make(map[int64]judgeCandidate, len(candidates))
	for _, cand := range candidates {
		known[cand.ID] = cand
	}
	seen := make(map[int64]bool, len(verdict.Focus))
	out := make([]FocusItem, 0, len(verdict.Focus)+len(candidates))
	for _, item := range verdict.Focus {
		cand, ok := known[item.ID]
		if !ok || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		item.Reason = strings.TrimSpace(item.Reason)
		if item.Reason == "" && cand.Addressed {
			item.Reason = "被点名"
		}
		out = append(out, item)
	}
	for _, cand := range candidates {
		if cand.Addressed && !seen[cand.ID] {
			out = append(out, FocusItem{ID: cand.ID, Reason: "被点名，强制回复"})
		}
	}
	verdict.Focus = out
	return verdict
}

// judgeNo 构造一个空结论（本地兜底时用，理由只进日志）。
func judgeNo(reason string) judgeVerdict {
	return judgeVerdict{Focus: []FocusItem{}}
}

// firstLongForm 单条链路取裁判给的 long_form；没有焦点时按普通回复处理。
func (v judgeVerdict) firstLongForm() bool {
	if len(v.Focus) == 0 {
		return false
	}
	return v.Focus[0].LongForm
}

// judgeLongForm 直答（@/私聊）链路的轻量判定：只取 long_form，
// 是否要回一律忽略——被点名必须回，裁判说"不回"也不作数。
//
// window 是调用方选好的生成窗口：这次判定和随后的正式生成看同一段记录，不重复选窗。
// 返回 longForm=true 表示这条是查资料/知识型长篇解答，生成后跳过排版（不强制 ≤N 句）。
// 任何失败都返回 false（照常排版）：排版只是格式，不该因为它挡住回复。
func (r *Router) judgeLongForm(ctx context.Context, event onebot.Event, groupID string, id botIdentity, cfg *config.Config, window []conversation.Message) bool {
	// 排版已关闭时 long_form 没有消费方，省掉这次调用。
	if cfg.LLMConfig.ReplyMaxSentences <= 0 {
		return false
	}
	id = r.identityFor(groupID, event, cfg, id)
	verdict, err := r.judgeProactive(ctx, groupID, id, "", cfg, nil, window, true)
	if err != nil {
		logutil.Warn("直答 long_form 判定失败，按普通回复排版", "group", groupID, "err", err)
		return false
	}
	if !verdict.hasFocus() {
		return false
	}
	item := verdict.Focus[0]
	if item.LongForm {
		logutil.Info("直答判定：知识型长篇，跳过排版", "group", groupID, "reason", item.Reason)
	}
	return item.LongForm
}

// judgeImages 读取候选消息的图（最多 cfg.ProactiveJudgeImages 张）。
// 用的是与 view_image 相同的下载器和本地目录白名单：QQ 官方图片是 AstrBot 的临时文件。
func (r *Router) judgeImages(ctx context.Context, event onebot.Event, cfg *config.Config) []llm.Image {
	urls := event.Images()
	if len(urls) == 0 || cfg.ProactiveJudgeImages <= 0 || cfg.LLMConfig.ImageMax <= 0 {
		return nil
	}
	limit := min(cfg.ProactiveJudgeImages, len(urls))
	fetcher := mcpserver.DefaultFetcher(cfg.LLMConfig.ImageLocalDirs...)

	out := make([]llm.Image, 0, limit)
	for _, url := range urls[:limit] {
		data, mime, err := fetcher.FetchImage(ctx, url)
		if err != nil {
			logutil.Warn("读取判定图片失败", "group", event.GroupID, "err", err)
			continue
		}
		out = append(out, llm.Image{Data: data, MIMEType: mime})
	}
	return out
}

// buildJudgeText 组装裁判的 user 消息。动态内容全部在这里，system prompt 保持稳定。
//
// botID 是机器人在本群聊天记录里的短号（uN），与正文「@昵称(ID)」同一套命名空间；
// 靠它才能分辨这条消息 @ 的是机器人自己还是别的成员（同群常常还有别的机器人）。
// 拿不到时省略，身份行会写明按昵称识别。
//
// candidates 是本批要判定的消息：被点名的标【必须回复】，其余是可选主动接话。
// 不再写「机器人上次发言」：机器人自己说过的话已经作为一行在聊天记录里。
func buildJudgeText(chatLog, botName, botID string, hasImage bool, candidates []judgeCandidate, imageOwners []int64) string {
	var b strings.Builder
	b.WriteString("【最近聊天】\n")
	b.WriteString(chatLog)
	if hasImage {
		if len(imageOwners) > 0 {
			b.WriteString("\n【图片归属】按顺序：")
			for i, id := range imageOwners {
				fmt.Fprintf(&b, "第%d张属于 message_id=%d；", i+1, id)
			}
			b.WriteByte('\n')
		} else {
			b.WriteString("\n【提示】候选消息附带图片，图片内容已随本次请求提供。\n")
		}
	}
	if line := identityLine(botName, botID); line != "" {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	b.WriteString("【需要判断的消息】\n")
	for _, cand := range candidates {
		mark := "可选：值得参与才回"
		if cand.Addressed {
			mark = "必须回复：@ 了机器人或私聊"
		}
		fmt.Fprintf(&b, "- message_id=%d（%s）\n", cand.ID, mark)
	}
	// 收尾句实测会显著影响判断：强调"必须回复/只输出候选"会把小模型推向多选；
	// 明确"聊天记录只作语境、拿不准就不选"才是稳定的默认不回口径。
	b.WriteString("只输出需要回复的候选（默认一个都不选，reply 一律为 true）；判断对象只有列出的候选，" +
		"聊天记录只作语境；拿不准就不选。")
	return b.String()
}

// parseJudgeVerdict 解析裁判输出。宽松剥围栏 + 取 JSON 区间：
// 现行契约是 judgements 逐条判决（提示词只要求输出需要回复的候选，reply 恒 true）。
// 兼容上一版 focus 列表（列表里都视为要回）与更早的单结论（reply 布尔）。
// 全都不匹配时按失败处理（调用方按"只回被点名"兜底）。
func parseJudgeVerdict(raw string) (judgeVerdict, error) {
	text := stripJSONFences(raw)
	start := strings.Index(text, "{")
	end := strings.LastIndex(text, "}")
	if start < 0 || end <= start {
		return judgeVerdict{}, fmt.Errorf("裁判输出不是 JSON：%s", truncateJudgeLog(raw))
	}
	body := []byte(text[start : end+1])

	var judgementPayload struct {
		Judgements *[]JudgementItem `json:"judgements"`
	}
	if err := json.Unmarshal(body, &judgementPayload); err == nil && judgementPayload.Judgements != nil {
		focus := make([]FocusItem, 0, len(*judgementPayload.Judgements))
		for _, item := range *judgementPayload.Judgements {
			if !item.Reply {
				continue
			}
			focus = append(focus, FocusItem{ID: item.ID, Reason: item.Reason, LongForm: item.LongForm})
		}
		return judgeVerdict{Focus: focus}, nil
	}

	var focusPayload struct {
		Focus *[]FocusItem `json:"focus"`
	}
	if err := json.Unmarshal(body, &focusPayload); err == nil && focusPayload.Focus != nil {
		return judgeVerdict{Focus: *focusPayload.Focus}, nil
	}

	if legacy, ok := legacyJudgeVerdict(body); ok {
		return legacy, nil
	}
	var syntax map[string]json.RawMessage
	if err := json.Unmarshal(body, &syntax); err != nil {
		return judgeVerdict{}, fmt.Errorf("裁判输出解析失败：%w（原文 %s）", err, truncateJudgeLog(raw))
	}
	return judgeVerdict{}, fmt.Errorf("裁判输出缺少 judgements 字段：%s", truncateJudgeLog(raw))
}

// legacyJudgeVerdict 把旧的单结论字段降级成一条 id=0 的 focus。
// 旧输出没有消息 id，只能对应"唯一候选"的单条链路；批量里 reconcileFocus 会把它丢掉。
func legacyJudgeVerdict(body []byte) (judgeVerdict, bool) {
	var legacy struct {
		Reply    *bool  `json:"reply"`
		LongForm bool   `json:"long_form"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal(body, &legacy); err != nil || legacy.Reply == nil {
		return judgeVerdict{}, false
	}
	if !*legacy.Reply {
		return judgeVerdict{Focus: []FocusItem{}}, true
	}
	return judgeVerdict{Focus: []FocusItem{{
		ID: 0, Reason: legacy.Reason, LongForm: legacy.LongForm,
	}}}, true
}

func truncateJudgeLog(raw string) string {
	runes := []rune(strings.TrimSpace(raw))
	if len(runes) <= 200 {
		return string(runes)
	}
	return string(runes[:200]) + "…"
}

// mentionsOther 这条消息是否 @ 了机器人以外的具体用户。
func mentionsOther(event onebot.Event) bool {
	botID := event.BotID()
	for _, seg := range event.Message {
		if seg.Type != onebot.SegmentMention {
			continue
		}
		if seg.String("user_id") != botID {
			return true
		}
	}
	return false
}

// isPlaceholderOnly 消息是否只有非文字内容（图片/语音/视频/文件/位置）。
// 这类消息没有文字线索，必须靠看图能力才能判断价值。
func isPlaceholderOnly(content string) bool {
	text := content
	for _, placeholder := range []string{"[图片]", "[语音]", "[视频]", "[文件]", "[位置]"} {
		text = strings.ReplaceAll(text, placeholder, "")
	}
	return strings.TrimSpace(text) == ""
}
