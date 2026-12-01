package speech

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"good-review-master/config"
	"good-review-master/conversation"
	"good-review-master/llm"
	"good-review-master/logutil"
	"good-review-master/telemetry"
)

// 批量生成：一次请求里输出 replies 列表，每条 {id, content}。
// 没有 MCP 工具时直接用 ChatStructured；有工具时先跑工具循环拿草稿，
// 再单独做一次结构化归属，把草稿拆回各个 id（工具与严格 JSON 不能同轮混用）。

// batchRepliesSchema 批量生成输出的 JSON Schema。
func batchRepliesSchema() json.RawMessage {
	return json.RawMessage(`{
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
}`)
}

// generateBatch 生成并排版整批回复。窗口由调用方选好，裁判与生成看同一份；
// chatLog 也由调用方算好（短号映射同一批只查一次），images/imageOwners 是裁判阶段
// 已经下载好的附图，这里复用同一份像素。
func (r *Router) generateBatch(ctx context.Context, groupID string, cfg *config.Config, systemPrompt, keywordPrompt, chatLog string, window []conversation.Message, images []llm.Image, imageOwners []int64, targets []genTarget) (*BatchReply, error) {
	if len(targets) == 0 {
		return nil, nil
	}
	userMsg := BuildUserMsg(chatLog, keywordPrompt) + r.batchCandidatesBlock(targets) + imageOwnersBlock(imageOwners)

	genStart := time.Now()
	replies, err := r.batchReplyList(ctx, cfg, systemPrompt, userMsg, images, targets)
	if err != nil {
		telemetry.SpeechBatchGenerateDurationSeconds.WithLabelValues(r.workspace).Observe(time.Since(genStart).Seconds())
		return nil, err
	}
	got := make(map[int64]string, len(replies))
	for _, item := range replies {
		if len(targets) == 1 && item.ID == 0 {
			item.ID = targets[0].Unit.RowID
		}
		if content := strings.TrimSpace(item.Content); content != "" {
			got[item.ID] = content
		}
	}
	// 缺 id 时补一轮：只把缺的那几条再要一次，避免整批重跑。
	var missing []genTarget
	for _, target := range targets {
		if got[target.Unit.RowID] == "" {
			missing = append(missing, target)
		}
	}
	if len(missing) > 0 {
		retryMsg := BuildUserMsg(chatLog, keywordPrompt) + r.batchCandidatesBlock(missing) +
			"\n上一轮漏掉了上面这些 id，请只补这些消息的回复。"
		if more, retryErr := r.batchReplyList(ctx, cfg, systemPrompt, retryMsg, images, missing); retryErr == nil {
			for _, item := range more {
				if content := strings.TrimSpace(item.Content); content != "" && got[item.ID] == "" {
					got[item.ID] = content
				}
			}
		}
	}
	telemetry.SpeechBatchGenerateDurationSeconds.WithLabelValues(r.workspace).Observe(time.Since(genStart).Seconds())

	drafts := make([]ReplyItem, 0, len(targets))
	for _, target := range targets {
		content := got[target.Unit.RowID]
		if content == "" {
			if !target.Addressed {
				logutil.Warn("批量生成缺少主动目标，跳过", "group", groupID, "message", target.Unit.MessageID)
				continue
			}
			content = "大师今天罢工了，稍后再试~"
		}
		drafts = append(drafts, ReplyItem{ID: target.Unit.RowID, Content: content})
	}
	if len(drafts) == 0 {
		return nil, nil
	}

	units := make([]AgentUnit, 0, len(targets))
	for _, target := range targets {
		units = append(units, target.Unit)
	}
	id := r.batchIdentity(groupID, units, cfg)
	longForm := make(map[int64]bool, len(targets))
	for _, target := range targets {
		longForm[target.Unit.RowID] = target.LongForm
	}

	// long_form 目标跳过排版：那类问题需要完整展开，不能被拆句/压缩。
	formatItems := make([]ReplyItem, 0, len(drafts))
	formatted := make(map[int64][]string, len(drafts))
	for _, draft := range drafts {
		if longForm[draft.ID] {
			formatted[draft.ID] = []string{draft.Content}
			continue
		}
		formatItems = append(formatItems, draft)
	}
	formatStart := time.Now()
	if len(formatItems) > 0 {
		for itemID, sentences := range r.rewriteReplies(ctx, cfg, formatItems, chatLog, id.Name, id.ShortID) {
			formatted[itemID] = sentences
		}
	}
	telemetry.SpeechBatchFormatDurationSeconds.WithLabelValues(r.workspace).Observe(time.Since(formatStart).Seconds())

	batch := &BatchReply{ChatID: groupID}
	for _, draft := range drafts {
		unit := targetUnitByRowID(targets, draft.ID)
		if unit == nil {
			continue
		}
		parts := formatted[draft.ID]
		if len(parts) == 0 {
			parts = []string{draft.Content}
		}
		batch.Parts = append(batch.Parts, BatchReplyPart{
			Event:     unit.Event,
			Sentences: parts,
			LongForm:  longForm[draft.ID],
			Proactive: !unit.Addressed && !unit.CommandRan,
		})
	}
	if len(window) > 0 {
		batch.Anchor = &conversation.LLMAnchor{
			Start:    window[0].MessageID,
			LastSent: window[len(window)-1].MessageID,
			At:       time.Now(),
		}
	}
	return batch, nil
}

func targetUnitByRowID(targets []genTarget, id int64) *AgentUnit {
	for i := range targets {
		if targets[i].Unit.RowID == id {
			return &targets[i].Unit
		}
	}
	return nil
}

// batchReplyList 调一次批量生成，返回 id→content 列表。
func (r *Router) batchReplyList(ctx context.Context, cfg *config.Config, systemPrompt, userMsg string, images []llm.Image, targets []genTarget) ([]ReplyItem, error) {
	schema := batchRepliesSchema()
	dataURLs := make([]string, 0, len(images))
	for _, img := range images {
		dataURLs = append(dataURLs, llm.DataURL(img.MIMEType, img.Data))
	}
	var content string

	if r.mcp != nil && len(r.mcp.Tools()) > 0 {
		// 工具阶段保持原生 function calling；JSON 归属留到下一阶段。
		genCtx, cancel := context.WithTimeout(ctx, cfg.LLMTimeout)
		draftText, err := r.runChatWithTools(genCtx, systemPrompt, userMsg, images)
		cancel()
		if err != nil {
			return nil, err
		}
		userMsg = userMsg + "\n\n【工具循环得到的草稿】\n" + draftText +
			"\n\n请把上面的草稿按候选消息拆分成 {id, content} 列表；id 原样复制，不要合并、不要遗漏。"
		genCtx, cancel = context.WithTimeout(ctx, cfg.LLMTimeout)
		defer cancel()
		resp, err := r.llmClient.ChatStructured(genCtx, []llm.Message{
			{Role: llm.RoleSystem, Content: systemPrompt},
			{Role: llm.RoleUser, Content: userMsg},
		}, schema)
		if err != nil {
			return nil, err
		}
		content = resp.Content
	} else {
		genCtx, cancel := context.WithTimeout(ctx, cfg.LLMTimeout)
		defer cancel()
		resp, err := r.llmClient.ChatStructured(genCtx, []llm.Message{
			{Role: llm.RoleSystem, Content: systemPrompt},
			{Role: llm.RoleUser, Content: userMsg, ImageDataURLs: dataURLs},
		}, schema)
		if err != nil {
			return nil, err
		}
		content = resp.Content
	}

	items, err := parseBatchReplies(content)
	if err != nil {
		if len(targets) == 1 && strings.TrimSpace(content) != "" && !looksLikeToolCall(content) {
			return []ReplyItem{{ID: targets[0].Unit.RowID, Content: strings.TrimSpace(content)}}, nil
		}
		return nil, err
	}
	return items, nil
}

// imageOwnersBlock 告诉模型每张附图属于哪条候选消息；图片本身随请求的
// ImageDataURLs 按同一顺序送达。没有图时返回空串。
func imageOwnersBlock(owners []int64) string {
	if len(owners) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n【附带图片】按顺序：")
	for i, id := range owners {
		fmt.Fprintf(&b, "第%d张属于 id=%d；", i+1, id)
	}
	b.WriteString("回复对应消息时结合图片内容。\n")
	return b.String()
}

// batchCandidatesBlock 拼“需要回复的消息”列表，放到 user 消息末尾（动态内容，system 保持稳定）。
func (r *Router) batchCandidatesBlock(targets []genTarget) string {
	var b strings.Builder
	b.WriteString("\n【需要回复的消息】\n")
	for _, target := range targets {
		kind := "主动接话"
		if target.Addressed {
			kind = "被点名"
		}
		fmt.Fprintf(&b, "id=%d %s long_form=%t 原因：%s\n",
			target.Unit.RowID, kind, target.LongForm, target.Reason)
	}
	b.WriteString("请为每一条输出一个 {id, content}：id 原样复制；不要合并、不要遗漏；不在列表里的消息不要输出。\n")
	return b.String()
}

// parseBatchReplies 解析批量生成输出。容忍代码围栏、前后散文，以及单条旧形状。
func parseBatchReplies(raw string) ([]ReplyItem, error) {
	text := stripJSONFences(raw)
	start := strings.Index(text, "{")
	end := strings.LastIndex(text, "}")
	if start < 0 || end <= start {
		return nil, fmt.Errorf("批量生成输出不是 JSON：%s", truncateJudgeLog(raw))
	}
	body := text[start : end+1]

	var payload struct {
		Replies []ReplyItem `json:"replies"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err == nil && len(payload.Replies) > 0 {
		return payload.Replies, nil
	}

	// 顶层直接是数组
	arrStart := strings.Index(text, "[")
	arrEnd := strings.LastIndex(text, "]")
	if arrStart >= 0 && arrEnd > arrStart {
		var arr []ReplyItem
		if err := json.Unmarshal([]byte(text[arrStart:arrEnd+1]), &arr); err == nil && len(arr) > 0 {
			return arr, nil
		}
	}

	// 单条旧形状：{"content": "..."} / {"reply": "..."}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &fields); err == nil {
		for _, key := range []string{"content", "reply", "text"} {
			if rawValue, ok := fields[key]; ok {
				var content string
				if err := json.Unmarshal(rawValue, &content); err == nil && strings.TrimSpace(content) != "" {
					return []ReplyItem{{ID: 0, Content: content}}, nil
				}
			}
		}
	}
	return nil, fmt.Errorf("批量生成结果里没有 replies：%s", truncateJudgeLog(raw))
}
