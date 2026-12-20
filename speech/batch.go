package speech

import (
	"context"
	"sort"
	"strings"
	"time"

	"good-review-master/config"
	"good-review-master/conversation"
	"good-review-master/llm"
	"good-review-master/logutil"
	"good-review-master/onebot"
	"good-review-master/telemetry"
)

// 批量发言：agent 节点一次交来一批消息，裁判、生成、排版、交付都按“消息 id 列表”
// 组织。这样一轮只调一次裁判/生成/排版，处理期间新到的消息留在节点缓冲里等下一轮。
//
// 消息 id 统一用聊天记录里的 message_id（conversation.Message.RowID）：
// 模型只认识这个号，平台原始 ID 太长，不适合让它复述。

// AgentUnit 是 bot 层交给 speech 的一条候选消息。
type AgentUnit struct {
	Event      onebot.Event
	Content    string
	MessageID  string // 平台消息 ID，交付时引用/@ 用
	RowID      int64  // 聊天记录里的 message_id，裁判/生成/排版用它
	Addressed  bool   // 被 @ / 私聊 / 叫昵称；必须回复
	CommandRan bool   // #启动 等门控指令已执行，禁止再按关键字匹配
	Snapshot   []conversation.Message

	// BotName / BotShortID 机器人自身身份，由 sync 入库时解析后随 Synced 带进来。
	// 裁判/生成/排版直接用，不再查库；为空时退回 Router 的现查逻辑（调试/老路径）。
	BotName    string
	BotShortID string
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

// BatchReplyPart 一次批量交付里的一条回复。Event 是它自己回应的那条入站消息。
type BatchReplyPart struct {
	Event     onebot.Event
	Sentences []string
	LongForm  bool
	Proactive bool
}

// BatchReply 一轮批量生成的产物。Anchor 整批一个，全部发完才推进。
type BatchReply struct {
	ChatID string
	Parts  []BatchReplyPart
	Anchor *conversation.LLMAnchor
}

// judgeCandidate 一条参与裁判的消息。
type judgeCandidate struct {
	ID        int64
	Addressed bool
}

// batchImage 一张附图及其所属消息 id。裁判与生成复用同一份像素。
type batchImage struct {
	ID    int64
	Image llm.Image
}

// genTarget 一条进入生成的消息。
type genTarget struct {
	Unit      AgentUnit
	LongForm  bool
	Reason    string
	Addressed bool
}

// RunAgentBatch 处理一批消息：选窗 → 裁判 → 生成 → 排版 → 交付。
// 同一轮里裁判/生成/排版各只调一次；被点名和被回复过滤都在这里收口。
func (r *Router) RunAgentBatch(ctx context.Context, groupID string, units []AgentUnit) {
	if len(units) == 0 {
		return
	}
	cfg := r.appCfg()

	// 没有聊天记录行号的消息无法按 id 寻址：逐条走老路径，不能塞进列表契约。
	var batchable []AgentUnit
	for _, unit := range units {
		if unit.RowID > 0 {
			batchable = append(batchable, unit)
			continue
		}
		r.runSingleUnit(ctx, groupID, unit)
	}
	if len(batchable) == 0 {
		return
	}
	telemetry.SpeechBatchSize.WithLabelValues(r.workspace).Observe(float64(len(batchable)))

	botID := r.batchIdentity(groupID, batchable, cfg)
	systemPrompt, keywordPrompt := r.batchPrompt(groupID, batchable, botID)
	base := batchable[0].Snapshot
	for _, unit := range batchable[1:] {
		if len(unit.Snapshot) > len(base) {
			base = unit.Snapshot
		}
	}
	if len(base) == 0 {
		base = r.cacheStore().GetGroupCache(groupID, cfg.MaxCacheMsg).GetAll()
	}
	if len(base) == 0 {
		return
	}
	window := r.selectChatWindow(base, groupID, systemPrompt, cfg)
	if len(window) == 0 {
		return
	}
	// 裁判和生成看同一份窗口，短号映射也只算一次。
	chatLogText := r.chatLog(groupID, window)

	replied := r.repliedTargets(window, batchable, groupID)

	now := time.Now()
	proactiveAllowed := r.proactiveGroupAllowed(groupID) && r.proactive.allowBatch(groupID, cfg, now)
	proactiveBudget := 0
	if proactiveAllowed {
		proactiveBudget = r.proactive.proactiveBudget(groupID, cfg, now)
	}
	var direct []AgentUnit
	var eligible []AgentUnit
	for _, unit := range batchable {
		// 门控指令的“正在启动”回执不算回答：同一条消息还要用刚绑好的人格回一次。
		if replied[unit.MessageID] && !unit.CommandRan {
			logutil.Debug("消息已回复过，跳过", "group", groupID, "message", unit.MessageID)
			continue
		}
		if unit.Addressed || unit.CommandRan {
			direct = append(direct, unit)
			continue
		}
		if proactiveAllowed && r.proactiveEligible(unit, cfg) {
			eligible = append(eligible, unit)
		}
	}
	// 进裁判前先按连续发言预算收口：只把最新的几条主动候选送进去，
	// 免得裁判一次性选中一堆，回复时才发现超出上限。
	if len(eligible) > proactiveBudget {
		eligible = eligible[len(eligible)-proactiveBudget:]
	}
	proactive := eligible

	candidates := make([]judgeCandidate, 0, len(direct)+len(proactive))
	for _, unit := range direct {
		candidates = append(candidates, judgeCandidate{ID: unit.RowID, Addressed: true})
	}
	for _, unit := range proactive {
		candidates = append(candidates, judgeCandidate{ID: unit.RowID})
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].ID < candidates[j].ID })
	if len(candidates) == 0 {
		return
	}
	if len(proactive) > 0 {
		r.proactive.noteJudge(groupID, now)
	}

	images := r.batchJudgeImages(ctx, candidates, batchable, cfg)
	imageList := make([]llm.Image, len(images))
	imageOwners := make([]int64, len(images))
	for i, img := range images {
		imageList[i] = img.Image
		imageOwners[i] = img.ID
	}
	verdict, err := r.judgeCandidates(ctx, groupID, botID, chatLogText, cfg, candidates, imageList, imageOwners, window)
	if err != nil {
		telemetry.ProactiveJudgeTotal.WithLabelValues(r.workspace, telemetry.ProactiveJudgeError).Inc()
		logutil.Warn("批量裁判失败，只回复被点名的消息", "group", groupID, "err", err)
		verdict = judgeVerdict{}
		for _, cand := range candidates {
			if cand.Addressed {
				verdict.Focus = append(verdict.Focus, FocusItem{ID: cand.ID, Reason: "被点名，裁判失败兜底"})
			}
		}
	}

	byID := make(map[int64]AgentUnit, len(batchable))
	for _, unit := range batchable {
		byID[unit.RowID] = unit
	}
	targets := make([]genTarget, 0, len(verdict.Focus))
	seen := make(map[int64]bool, len(verdict.Focus))
	proactiveUsed := 0
	for _, item := range verdict.Focus {
		if seen[item.ID] {
			continue
		}
		unit, ok := byID[item.ID]
		if !ok {
			continue
		}
		addressed := unit.Addressed || unit.CommandRan
		// 裁判可能多选主动目标：超出本轮预算的丢掉，被点名的不受限。
		if !addressed {
			if proactiveUsed >= proactiveBudget {
				logutil.Info("主动目标超出连续发言预算，跳过", "group", groupID,
					"id", item.ID, "reason", item.Reason)
				continue
			}
			proactiveUsed++
		}
		seen[item.ID] = true
		logutil.Info("批量目标", "group", groupID, "id", item.ID,
			"addressed", addressed, "long_form", item.LongForm, "reason", item.Reason)
		targets = append(targets, genTarget{
			Unit: unit, LongForm: item.LongForm, Reason: item.Reason,
			Addressed: addressed,
		})
	}
	if len(targets) == 0 {
		return
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].Unit.RowID < targets[j].Unit.RowID })

	telemetry.ProactiveJudgeTotal.WithLabelValues(r.workspace, telemetry.ProactiveJudgeYes).Add(float64(len(targets)))

	batch, err := r.generateBatch(ctx, groupID, cfg, systemPrompt, keywordPrompt, chatLogText, window, imageList, imageOwners, targets)
	if err != nil {
		logutil.Warn("批量生成失败", "group", groupID, "err", err)
		batch = r.fallbackBatch(groupID, window, targets)
	}
	if batch == nil || len(batch.Parts) == 0 {
		return
	}
	if err := r.DeliverBatch(ctx, groupID, batch); err != nil {
		logutil.Warn("批量交付未完全成功", "group", groupID, "err", err)
	}
}

// runSingleUnit 老路径兜底：没有 row id、或需要走关键字 handler 的单条消息。
func (r *Router) runSingleUnit(ctx context.Context, groupID string, unit AgentUnit) {
	if unit.CommandRan {
		r.ReplyAddressedNow(ctx, unit.Content, unit.Event, groupID, unit.Snapshot, unit.botIdentity())
		return
	}
	if unit.Addressed {
		r.RouteMessageNow(ctx, unit.Content, unit.Event, groupID, unit.Snapshot, unit.botIdentity())
		return
	}
	r.TryProactiveNow(ctx, unit.Event, groupID, unit.Content, unit.Snapshot, unit.botIdentity())
}

// botIdentity 返回随载荷带下来的身份；字段为空时让下游按零值处理（现查兜底）。
func (u AgentUnit) botIdentity() botIdentity {
	return botIdentity{Name: u.BotName, ShortID: u.BotShortID}
}

// batchIdentity 取本批机器人的身份：优先用 sync 入库时带下来的昵称/短号；
// 老路径（调试触发、无 row id 的单条）没带时才退回现查。
func (r *Router) batchIdentity(groupID string, units []AgentUnit, cfg *config.Config) botIdentity {
	id := botIdentity{Name: cfg.BotNickname}
	if len(units) == 0 {
		return id
	}
	for i := len(units) - 1; i >= 0; i-- {
		if units[i].BotName != "" {
			id.Name = units[i].BotName
			break
		}
	}
	for i := len(units) - 1; i >= 0; i-- {
		if units[i].BotShortID != "" {
			id.ShortID = units[i].BotShortID
			break
		}
	}
	if id.ShortID == "" {
		id.ShortID = r.botShortID(groupID, units[len(units)-1].Event.BotID())
	}
	return id
}

// batchPrompt 取本批最新一条命中的关键字/当前人格，整批共用一份 system prompt。
func (r *Router) batchPrompt(groupID string, units []AgentUnit, id botIdentity) (string, string) {
	cfg := r.appCfg()
	var lastRoute *Command
	for _, unit := range units {
		if unit.CommandRan {
			continue
		}
		text := stripCQPrefix(unit.Content, cfg)
		if text == "" {
			continue
		}
		if route := trieMatch(r.table.Load().trie, text); route != nil && route.Category != "internal" {
			lastRoute = route
		}
	}
	persona, keywordPrompt := "", ""
	if lastRoute != nil {
		if lastRoute.Persona != nil {
			persona = RenderPersona(*lastRoute.Persona, lastRoute.SharedRules)
		}
		keywordPrompt = lastRoute.Prompt
	}
	if persona == "" {
		persona = r.groupPersonaBlock(groupID)
	}
	systemPrompt := composeSystemPromptFor(cfg, id.Name, id.ShortID, persona, r.promptCfg.ReplyRequirement()) +
		"\n" + r.promptCfg.BatchReplyRequirement() +
		"\n" + r.promptCfg.BatchReplyOutput()
	return systemPrompt, keywordPrompt
}

// repliedTargets 找出"已经被机器人回复过"的入站消息：
// 机器人自己的每条回复都带 ReplyToID（recordSelfReply 写入），窗口里有就直接收集；
// 窗口里看不到时再按 messages.reply_to 查库兜底。
func (r *Router) repliedTargets(window []conversation.Message, units []AgentUnit, groupID string) map[string]bool {
	botIDs := make(map[string]bool, len(units))
	botID := ""
	for _, unit := range units {
		if id := unit.Event.BotID(); id != "" {
			botIDs[id] = true
			botID = id
		}
	}
	out := make(map[string]bool)
	for _, msg := range window {
		if msg.ReplyToID == "" {
			continue
		}
		if strings.HasPrefix(msg.MessageID, "bot-") || botIDs[msg.UserID] {
			out[msg.ReplyToID] = true
		}
	}
	if r.repliedLookup == nil || len(units) == 0 {
		return out
	}
	ids := make([]string, 0, len(units))
	for _, unit := range units {
		if unit.MessageID != "" && !out[unit.MessageID] {
			ids = append(ids, unit.MessageID)
		}
	}
	if len(ids) == 0 {
		return out
	}
	for id := range r.repliedLookup(groupID, ids, botID) {
		out[id] = true
	}
	return out
}

// proactiveEligible 非 @ 消息进入主动裁判前的零成本门控。
func (r *Router) proactiveEligible(unit AgentUnit, cfg *config.Config) bool {
	if !cfg.ProactiveEnabled {
		return false
	}
	event := unit.Event
	if event.MentionsAll() || event.QuotedMessageID() != "" || event.QuotedRefIdx() != "" {
		return false
	}
	if mentionsOther(event) {
		return false
	}
	if botID := event.BotID(); botID != "" && event.UserID == botID {
		return false
	}
	if isPeerRobot(cfg, event.UserID) {
		return false
	}
	if isPlaceholderOnly(unit.Content) && (cfg.ProactiveJudgeImages <= 0 || cfg.LLMConfig.ImageMax <= 0) {
		return false
	}
	return true
}

// batchJudgeImages 收集候选消息的图片，最多 cfg.ProactiveJudgeImages 张。
// 每张都带着它属于哪条消息（ID），裁判和生成都能据此对号入座。
func (r *Router) batchJudgeImages(ctx context.Context, candidates []judgeCandidate, units []AgentUnit, cfg *config.Config) []batchImage {
	if cfg.ProactiveJudgeImages <= 0 || cfg.LLMConfig.ImageMax <= 0 {
		return nil
	}
	byID := make(map[int64]AgentUnit, len(units))
	for _, unit := range units {
		byID[unit.RowID] = unit
	}
	var out []batchImage
	for _, cand := range candidates {
		unit, ok := byID[cand.ID]
		if !ok {
			continue
		}
		for _, img := range r.judgeImages(ctx, unit.Event, cfg) {
			out = append(out, batchImage{ID: cand.ID, Image: img})
		}
		if len(out) >= cfg.ProactiveJudgeImages {
			break
		}
	}
	if len(out) > cfg.ProactiveJudgeImages {
		out = out[:cfg.ProactiveJudgeImages]
	}
	return out
}

// fallbackBatch 整批生成失败时：被点名的逐条给一句能看见的回应，主动目标静默。
func (r *Router) fallbackBatch(groupID string, window []conversation.Message, targets []genTarget) *BatchReply {
	if len(targets) == 0 {
		return nil
	}
	batch := &BatchReply{ChatID: groupID}
	for _, target := range targets {
		if !target.Addressed {
			continue
		}
		batch.Parts = append(batch.Parts, BatchReplyPart{
			Event: target.Unit.Event, Sentences: []string{"大师今天罢工了，稍后再试~"},
		})
	}
	if len(batch.Parts) == 0 {
		return nil
	}
	if len(window) > 0 {
		batch.Anchor = &conversation.LLMAnchor{
			Start: window[0].MessageID, LastSent: window[len(window)-1].MessageID, At: time.Now(),
		}
	}
	return batch
}
