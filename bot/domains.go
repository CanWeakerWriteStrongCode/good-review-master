package bot

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"good-review-master/assets"
	"good-review-master/config"
	"good-review-master/conversation"
	"good-review-master/logutil"
	"good-review-master/pipeline"
	"good-review-master/speech"
	"good-review-master/state"
	"good-review-master/telemetry"
	"good-review-master/workspace"
)

// handleSync 是前置的补全段：同一会话的一批消息统一补名、组装并同步入库。
//
// 它只回答「这条消息现在长什么样」，不回答「它该去哪」——后者是 router 的事，
// 在下面那行 b.route 里（见 router.go 的文件头：为什么它是函数不是节点）。
// 分开的理由很实际：这一段会失败、要重试；那一件不会。
//
// 它不属于任何一条工作流：加一条工作流不用动它。
func (b *Bot) handleSync(ctx context.Context, _ string, items []pipeline.Item) RouterOutcome {
	var out RouterOutcome
	byWorkspace := make(map[string][]conversation.Inbound)
	for _, item := range items {
		in, err := pipeline.DecodeItem[conversation.Inbound](item)
		if err != nil {
			out.Failed = append(out.Failed, pipeline.FailedItem{Item: item, Err: err})
			continue
		}
		byWorkspace[in.WorkspaceID] = append(byWorkspace[in.WorkspaceID], in)
	}

	for workspaceID, inbounds := range byWorkspace {
		ws, ok := b.workspaces.ByID(workspaceID)
		if !ok {
			logutil.Debug("工作空间已不存在，跳过这一批", "workspace", workspaceID)
			continue
		}
		cfg := ws.Snapshot()()
		for _, synced := range ws.PrepareBatch(ctx, inbounds) {
			out.Picks = append(out.Picks, b.route(ws, cfg, synced))
		}
	}
	return out
}

// handleCommand 是指令域，也是聊天工作流的闸门：执行指令，然后如实交回"还要不要往下走"。
//
// 三种结局：
//
//	不是指令        → command_pass，交给打标签与生成
//	终止型指令      → command_done，到此为止（#帮助 / #切换人格 / #关闭 …）
//	门控指令 #启动  → 执行完打上 CommandRan，交 command_pass 继续往下
//
// 交回执但不重试：指令副作用不幂等，重试等于执行两次（#添加人格 会生成两个人格）。
// 失败只能在 handler 内部回一句错误，这条消息不再进重试队列。
func (b *Bot) handleCommand(ctx context.Context, _ string, items []pipeline.Item) Outcome {
	var out Outcome
	for _, item := range items {
		synced, err := pipeline.DecodeItem[conversation.Synced](item)
		if err != nil {
			logutil.Warn("指令域载荷解码失败，已丢弃", "item", item.ID, "err", err)
			continue
		}
		key := conversation.ChatKey(synced.WorkspaceID, synced.ChatID)
		out.Signals = append(out.Signals, b.gate(ctx, key, synced))
	}
	return out
}

// gate 处理一条消息的闸门部分，交回"这一条该发的那个事件"。
//
// 没有指令、或指令已失效时一律交给 command_pass：消息已经入库，
// 让它照常走一次聊天（不回复、也不丢）比卡在这里好。
func (b *Bot) gate(ctx context.Context, key string, synced conversation.Synced) Signal {
	pass := Signal{Event: EventCommandPass, Key: key, MsgID: synced.Message.MessageID, Payload: synced}
	done := Signal{Event: EventCommandDone, Key: key, MsgID: synced.Message.MessageID, Payload: synced}

	ws, ok := b.workspaces.ByID(synced.WorkspaceID)
	if !ok || ws.Router == nil {
		return pass
	}
	cfg := ws.Snapshot()()
	// 备用号只记录：账号级策略盖过会话级，指令一条都不执行（保持改造前的语义）。
	if ws.RecordOnly() {
		return pass
	}

	keyword, continues, matched := ws.Router.MatchInternalCommand(
		synced.Event, synced.Message.Content, b.allowNicknameFallback(ws, synced.ChatID, cfg.BotNickname))
	if !matched {
		// 普通消息：只有该群开启 chat_enabled=1 才继续推给打标签与 Agent；
		// 未开启的新群（默认 0/0）只留档，不推给任何 Agent。
		if ws.Router.AgentEnabled(synced.ChatID) {
			return pass
		}
		return done
	}
	if !ws.Router.RunInternalCommand(ctx, synced.Event, synced.ChatID,
		synced.Message.Content, b.allowNicknameFallback(ws, synced.ChatID, cfg.BotNickname)) {
		// 分流后路由表被别的指令改掉（关键字被删了）：丢弃即可，
		// 消息正文在 sync 已经入库。
		logutil.Warn("指令在分流后已匹配不上，已丢弃",
			"workspace", ws.ID, "chat", synced.ChatID,
			"message", synced.Message.MessageID, "content", synced.Message.Content)
		return pass
	}
	if !continues {
		return done
	}
	// 门控指令已经执行完了：下游不能再把它当指令匹配一次，
	// 否则会执行两遍、且这句话一句也回不出来（见 speech.ReplyAddressedNow）。
	synced.CommandRan = keyword
	pass.Payload = synced
	return pass
}

// handleAssets 是打标签域：给一批消息打资产标签、写欠条，然后回执给编排层。
//
// 会话开关关着时跳过打标签（图只给模型看，不回复就不用看），
// 但仍然交回 EventTagged：下游自己会判断要不要干活，这里不替它决定。
func (b *Bot) handleAssets(ctx context.Context, _ string, items []pipeline.Item) Outcome {
	var out Outcome
	tagger := b.workspaces.Tagger()
	for _, item := range items {
		synced, err := pipeline.DecodeItem[conversation.Synced](item)
		if err != nil {
			out.Failed = append(out.Failed, pipeline.FailedItem{Item: item, Err: err})
			continue
		}
		if ws, ok := b.workspaces.ByID(synced.WorkspaceID); ok {
			// 普通聊天或任务任一开启时都照常打图片标签（任务子代理也要看图）。
			if tagger != nil && len(synced.Message.Images) > 0 &&
				(ws.Router.AgentEnabled(synced.ChatID) || ws.Router.TaskEnabled(synced.ChatID)) {
				result := tagger.TagURLs(ctx, synced.Message.Images)
				synced.Message.ImageIDs = result.ImageIDs
				synced.Message.ImageNotes = result.ImageNotes
				synced.Assets = result.Assets
				synced.AssetStatus = result.Status
				if len(result.ImageIDs) > 0 && ws.State != nil {
					if err := ws.State.UpdateMessageImages(synced.ChatID, synced.Message.MessageID, result.ImageIDs); err != nil {
						logutil.Warn("回写消息图片标识失败", "err", err)
					}
				}
				b.persistDeferred(synced, result)
			}
		}
		// 回执交给编排层：它知道“打完标签”该由谁接手。
		out.Signals = append(out.Signals, Signal{
			Event:   EventTagged,
			Key:     conversation.ChatKey(synced.WorkspaceID, synced.ChatID),
			MsgID:   synced.Message.MessageID,
			Payload: synced,
		})
	}
	return out
}

// persistDeferred 把没打完标签的资产写成欠条，只记原始地址。
// 原图不另存副本：后台补标签时直接按这个地址再看一眼。
func (b *Bot) persistDeferred(synced conversation.Synced, result assets.TagResult) {
	store := b.workspaces.StateStore()
	if store == nil || len(result.Deferred) == 0 {
		return
	}
	now := time.Now().Unix()
	for _, deferred := range result.Deferred {
		job := state.AssetTagJob{
			WorkspaceID: synced.WorkspaceID, GroupID: synced.ChatID,
			MessageID: synced.Message.MessageID, AssetIndex: deferred.Index,
			Kind: deferred.Kind, URL: deferred.URL, Status: "pending",
			LastError: deferred.Error, CreatedAt: now,
		}
		if deferred.Index < len(result.Assets) && result.Assets[deferred.Index].Status == conversation.StatusFailed {
			job.Status = "failed"
		}
		if deferred.Index < len(result.ImageNotes) {
			job.Attempts = result.ImageNotes[deferred.Index].Attempts
		}
		if err := store.SaveAssetTagJob(job); err != nil {
			logutil.Warn("写入资产欠条失败", "err", err)
		}
	}
}

// handleAgent 是生成域：提交缓存、冻结快照，然后整批交给发言域处理。
//
// 每条经手的消息都交一条 EventReplied 事件，包括"判定不该回"的那些——
// 域只汇报这一条处理完了；之后还有没有事，由链的拓扑决定。
//
// 两道闸门先于一切回复动作：
//  1. record-only 账号：只记录，被点名时回一句固定话术；
//  2. 会话开关关着（#关闭 过）：同样只记录，但连那句话也不回。
func (b *Bot) handleAgent(ctx context.Context, key string, items []pipeline.Item) Outcome {
	var out Outcome
	type chatBatch struct {
		ws     *workspace.Workspace
		chatID string
		units  []speech.AgentUnit
	}
	var batches []*chatBatch
	byChat := make(map[string]*chatBatch)

	for _, item := range items {
		synced, err := pipeline.DecodeItem[conversation.Synced](item)
		if err != nil {
			out.Failed = append(out.Failed, pipeline.FailedItem{Item: item, Err: err})
			continue
		}
		// 后面每个分支都是终结分支（回、不回、放弃），所以先把事件记上。
		// 真正投递发生在 handler 返回之后，不影响执行顺序。
		out.Signals = append(out.Signals, Signal{
			Event:   EventReplied,
			Key:     key,
			MsgID:   synced.Message.MessageID,
			Payload: synced,
		})
		ws, ok := b.workspaces.ByID(synced.WorkspaceID)
		if !ok {
			continue
		}
		cfg := ws.Snapshot()()
		gc := ws.Cache.GetGroupCache(synced.ChatID, cfg.MaxCacheMsg)
		gc.Add(synced.Message)
		telemetry.CacheMessages.WithLabelValues(ws.ID, synced.ChatID).Set(float64(gc.Len()))
		if !synced.Private {
			// openid 是账号级的，私聊与群聊给的是同一个值；这里跟着群聊学，
			// 学到一次就对所有会话都算数。
			ws.LearnIdentity(synced.Event.Self.UserID)
			ws.SyncSelfName(synced.Event.BotID(), synced.ChatID)
		}

		// 只记录不回复：入库、打标签、进缓存上面都已做完，这里只处理"被点名"。
		// 不走 FindMsgIndex 之后的任何一步，所以裁判和生成都不会跑。
		if ws.RecordOnly() {
			if b.addressed(ws, cfg, synced) {
				b.answerRecordOnly(ws, synced)
			}
			continue
		}

		// 会话被 #关闭 过：连固定话术也不回。群已经要求它闭嘴，
		// 再回一句"我关了"正是它该停的那种噪音。
		if !ws.Router.AgentEnabled(synced.ChatID) {
			continue
		}

		msgs := gc.GetAll()
		index := conversation.FindMsgIndex(msgs, synced.Message.MessageID)
		if index < 0 {
			b.recordAging(ws.ID, synced, msgs)
			continue
		}
		snapshot := msgs[:index+1]

		batch := byChat[key]
		if batch == nil {
			batch = &chatBatch{ws: ws, chatID: synced.ChatID}
			byChat[key] = batch
			batches = append(batches, batch)
		}
		// 门控指令（#启动）已经执行完了：这句 @ 要回，但不能再当指令匹配一遍。
		commandRan := synced.CommandRan != ""
		batch.units = append(batch.units, speech.AgentUnit{
			Event:      synced.Event,
			Content:    synced.Message.Content,
			MessageID:  synced.Message.MessageID,
			RowID:      synced.Message.RowID,
			Addressed:  commandRan || b.addressed(ws, cfg, synced),
			CommandRan: commandRan,
			Snapshot:   snapshot,
			BotName:    synced.BotName,
			BotShortID: synced.BotShortID,
		})
	}
	for _, batch := range batches {
		if len(batch.units) == 0 {
			continue
		}
		batch.ws.Router.RunAgentBatch(ctx, batch.chatID, batch.units)
	}
	return out
}

// addressed 判断这条消息是不是冲着机器人来的。
// 判定本身在 speech.IsAddressed：同一个问题（这条是不是冲我来的）只该有一份实现，
// 这里只负责给出"昵称兜底能不能用"这个跟部署形态有关的输入。
func (b *Bot) addressed(ws *workspace.Workspace, cfg *config.Config, synced conversation.Synced) bool {
	return speech.IsAddressed(synced.Event, synced.Message.Content, cfg,
		b.allowNicknameFallback(ws, synced.ChatID, cfg.BotNickname))
}

// answerRecordOnly 备用号被点名时回一句固定话术，不调大模型、不占被动回复额度之外的东西。
func (b *Bot) answerRecordOnly(ws *workspace.Workspace, synced conversation.Synced) {
	if err := ws.Router.SayFixed(synced.Event, synced.ChatID, speech.RecordOnlyReply); err != nil {
		logutil.Warn("备用号提示发送失败", "workspace", ws.ID, "chat", synced.ChatID, "err", err)
		return
	}
	logutil.Debug("备用号已提示不负责回答", "workspace", ws.ID, "chat", synced.ChatID)
}

// recordAging 记录“触发消息已不在窗口里”：放弃这条回复任务，但保存完整现场。
func (b *Bot) recordAging(workspaceID string, synced conversation.Synced, msgs []conversation.Message) {
	first, last := "", ""
	if len(msgs) > 0 {
		first = msgs[0].MessageID
		last = msgs[len(msgs)-1].MessageID
	}
	detail := map[string]any{
		"reason":         "触发消息已不在窗口缓存里，放弃本次回复",
		"hint":           "窗口小了，要调大 llm_send_count / max_cache_msg",
		"workspace_id":   workspaceID,
		"chat_id":        synced.ChatID,
		"message_id":     synced.Message.MessageID,
		"window_first":   first,
		"window_last":    last,
		"window_count":   len(msgs),
		"llm_send_count": b.cfg().LLMSendCount,
		"max_cache_msg":  b.cfg().MaxCacheMsg,
		"event":          synced.Event,
	}
	payload, _ := json.Marshal(detail)
	logutil.Error("窗口太小：触发消息已被淘汰，放弃回复任务",
		"workspace", workspaceID, "chat", synced.ChatID, "message", synced.Message.MessageID)
	if store := b.workspaces.StateStore(); store != nil {
		store.SaveAlert(state.Alert{WorkspaceID: workspaceID, Kind: "window_too_small", Detail: string(payload)})
	}
}

// deadLetter 把一个重试超限的条目记成报警。
//
// Item 里只有 node / key / id，没有账号。账号从分区键里拆：
// key 是 conversation.ChatKey 拼的「workspaceID|chatID」，
// 不拆的话报警在面板上只能显示「全局」，看不出是哪个账号出的问题。
func (b *Bot) deadLetter(item pipeline.Item, err error) {
	workspaceID, chatID := item.Key, ""
	if left, right, found := strings.Cut(item.Key, "|"); found {
		workspaceID, chatID = left, right
	}
	detail, _ := json.Marshal(map[string]any{
		"node": item.Node, "key": item.Key, "chat": chatID, "item_id": item.ID,
		"attempts": item.Attempts, "error": err.Error(), "body": json.RawMessage(item.Body),
	})
	logutil.Error("节点处理超过重试上限，已隔离",
		"workspace", workspaceID, "chat", chatID, "node", item.Node, "item", item.ID, "err", err)
	if store := b.workspaces.StateStore(); store != nil {
		store.SaveAlert(state.Alert{
			WorkspaceID: workspaceID,
			Kind:        "dead_letter_" + item.Node,
			Detail:      string(detail),
		})
	}
}

// enter / advance / send 与 closeBuffers 都不在这个文件里了：域只管处理，
// 投递与起停在 orchestrator 与 ingest.go（Run/drain/closeBuffers）。
