package speech

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"good-review-master/config"
	"good-review-master/llm"
	"good-review-master/logutil"
)

// 排版：模型先正常生成回复，再把它作为输入发回去，用 JSON schema
// 强制拆成"最多 N 句短句"。设计上的三个点：
//
//  1. 独立调用、不带工具：带工具的轮次里锁 JSON 会破坏 tool_calls（Qwen 的工具
//     调用走模板文本），所以排版一定发生在工具循环结束、拿到最终稿之后。
//  2. 失败一律退回原文：排版只是让回复更像真人，绝不能因为它把有效回复丢掉。
//  3. 句数上限随配置（llm.reply_max_sentences）动态生成 schema；system prompt
//     保持稳定，数字放在 user 消息里，保住前缀缓存。
//  4. 排版走 ChatStructured（= ChatJSON 同一实现），因此**关闭思考模式**
//     （enable_thinking=false）：这一步只是格式转换，不需要推理，也不该为它多花 token。
//  5. 短回复（不足 llm.reply_rewrite_min_runes 字，默认 150）不排版：本来就没多少可拆的，省一次调用。
//  6. 群聊记录随 user 消息一并附上：只给一段回复，排版器不知道"他/这个"指谁、也不清楚
//     该保留哪些信息，改写容易跑偏；记录之后才是要改写的那条回复。

// sentenceReplySchema 单条排版输出的 JSON Schema（保留给单条调用与测试）。
func sentenceReplySchema(max int) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{
  "type": "object",
  "properties": {
    "sentences": {
      "type": "array",
      "minItems": 1,
      "maxItems": %d,
      "items": {"type": "string"}
    }
  },
  "required": ["sentences"],
  "additionalProperties": false
}`, max))
}

// batchSentenceSchema 批量排版输出的 JSON Schema：每个 id 一组短句。
func batchSentenceSchema(max int) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{
  "type": "object",
  "properties": {
    "replies": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "id": {"type": "integer"},
          "sentences": {
            "type": "array",
            "minItems": 1,
            "maxItems": %d,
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
}`, max))
}

// rewriteReply 单条排版：内部走批量入口，只是列表长度为 1。
func (r *Router) rewriteReply(ctx context.Context, cfg *config.Config, draft, chatLog, botName, botID string) []string {
	out := r.rewriteReplies(ctx, cfg, []ReplyItem{{ID: 0, Content: draft}}, chatLog, botName, botID)
	if sentences := out[0]; len(sentences) > 0 {
		return sentences
	}
	return []string{draft}
}

// rewriteReplies 批量排版：一次调用把多条草稿各自拆成短句。
// long_form 的目标由调用方提前标记并跳过；这里只按长度与开关决定发不发排版请求。
func (r *Router) rewriteReplies(ctx context.Context, cfg *config.Config, items []ReplyItem, chatLog, botName, botID string) map[int64][]string {
	out := make(map[int64][]string, len(items))
	maxSentences := cfg.LLMConfig.ReplyMaxSentences
	if maxSentences <= 0 {
		for _, item := range items {
			out[item.ID] = []string{item.Content}
		}
		return out
	}

	minRunes := cfg.LLMConfig.ReplyRewriteMinRunes
	var pending []ReplyItem
	for _, item := range items {
		if strings.TrimSpace(item.Content) == "" {
			out[item.ID] = []string{item.Content}
			continue
		}
		if minRunes > 0 && len([]rune(item.Content)) < minRunes {
			out[item.ID] = []string{item.Content}
			continue
		}
		pending = append(pending, item)
	}
	if len(pending) == 0 {
		return out
	}

	var b strings.Builder
	if line := identityLine(botName, botID); line != "" {
		b.WriteString(line + "\n")
	}
	b.WriteString(fmt.Sprintf(
		"【上限】每条最多 %d 句。句数按内容长短定：短就 1~2 句，长才多拆几句；不要为了凑句数硬拆，能短则短。\n", maxSentences))
	if chatLog = strings.TrimSpace(chatLog); chatLog != "" {
		b.WriteString("【群聊记录】\n" + chatLog + "\n")
	}
	b.WriteString("【待改写回复】下面是机器人刚生成的多条回复，逐条改写，id 原样保留：\n")
	for _, item := range pending {
		fmt.Fprintf(&b, "id=%d\n草稿：%s\n---\n", item.ID, item.Content)
	}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: r.promptCfg.ReplyRewritePrompt()},
		{Role: llm.RoleUser, Content: b.String()},
	}

	ctx, cancel := context.WithTimeout(ctx, cfg.LLMTimeout)
	defer cancel()
	resp, err := r.llmClient.ChatStructured(ctx, messages, batchSentenceSchema(maxSentences))
	if err != nil {
		logutil.Warn("批量排版失败，使用原文", "err", err, "条数", len(pending))
		for _, item := range pending {
			out[item.ID] = []string{item.Content}
		}
		return out
	}
	parsed, err := parseSentenceItems(resp.Content)
	if err != nil {
		if len(pending) == 1 {
			if sentences, singleErr := parseSentenceReply(resp.Content); singleErr == nil {
				out[pending[0].ID] = limitSentences(sentences, maxSentences)
				return out
			}
		}
		logutil.Warn("批量排版结果无法解析，使用原文", "err", err, "原始", truncateJudgeLog(resp.Content))
		for _, item := range pending {
			out[item.ID] = []string{item.Content}
		}
		return out
	}
	byID := make(map[int64][]string, len(parsed))
	for _, item := range parsed {
		byID[item.ID] = item.Sentences
	}
	if len(pending) == 1 && len(byID) == 1 && byID[pending[0].ID] == nil {
		for _, sentences := range byID {
			byID[pending[0].ID] = sentences
		}
	}
	for _, item := range pending {
		sentences := cleanSentences(byID[item.ID])
		if len(sentences) == 0 {
			sentences = []string{item.Content}
		}
		out[item.ID] = limitSentences(sentences, maxSentences)
	}
	logutil.Debug("批量回复已排版", "条数", len(pending))
	return out
}

// limitSentences 把超出的句子合并进最后一句，保证最终仍不超过上限。
func limitSentences(sentences []string, max int) []string {
	if max <= 0 || len(sentences) <= max {
		return sentences
	}
	tail := strings.Join(sentences[max-1:], "")
	return append(sentences[:max-1], tail)
}

// parseSentenceItems 解析批量排版输出。
func parseSentenceItems(raw string) ([]SentenceItem, error) {
	text := stripJSONFences(raw)
	start := strings.Index(text, "{")
	end := strings.LastIndex(text, "}")
	if start < 0 || end <= start {
		return nil, fmt.Errorf("排版结果不是 JSON：%s", truncateJudgeLog(raw))
	}
	var payload struct {
		Replies []SentenceItem `json:"replies"`
	}
	if err := json.Unmarshal([]byte(text[start:end+1]), &payload); err == nil && len(payload.Replies) > 0 {
		return payload.Replies, nil
	}
	return nil, fmt.Errorf("排版结果里没有 replies：%s", truncateJudgeLog(raw))
}

// parseSentenceReply 从排版结果里取句子。容忍代码围栏、前后散文、以及
// 后端不认 response_format 时模型自己换的键名（实测有模型回 {"reply":"一句\n二句"}）。
//
// 取法按顺序试，任一命中就返回：
//  1. {"sentences": [...]} —— schema 生效时的标准形状；
//  2. 常见单键 {"reply"/"text"/"content"/"rewritten"/"result": "一句\n二句"} —— 字符串按换行拆句；
//  3. 顶层直接是 ["第一句","第二句"]；
//  4. 对象里只有一个字符串字段 —— 键名未知也收（比如 {"note":"..."}）。
//
// 宁可多试几种形状，也别把有效回复直接丢掉：一次排版调用已经花出去了。
// 但只认上面这些形状，"sentences 为空 + reason 之类的说明字段"不算正文。
func parseSentenceReply(raw string) ([]string, error) {
	text := stripJSONFences(raw)
	start := strings.Index(text, "{")
	end := strings.LastIndex(text, "}")

	// 1) schema 生效时的标准形状
	if start >= 0 && end > start {
		body := text[start : end+1]
		var payload struct {
			Sentences []string `json:"sentences"`
		}
		if err := json.Unmarshal([]byte(body), &payload); err == nil {
			if out := cleanSentences(payload.Sentences); len(out) > 0 {
				return out, nil
			}
		}
		// 2) 模型自己起的键名
		if out := sentencesFromObject(body); len(out) > 0 {
			return out, nil
		}
	}

	// 3) 顶层就是字符串数组
	arrStart := strings.Index(text, "[")
	arrEnd := strings.LastIndex(text, "]")
	if arrStart >= 0 && arrEnd > arrStart {
		var arr []string
		if err := json.Unmarshal([]byte(text[arrStart:arrEnd+1]), &arr); err == nil {
			if out := cleanSentences(arr); len(out) > 0 {
				return out, nil
			}
		}
	}
	return nil, fmt.Errorf("排版结果里没有句子：%s", truncateJudgeLog(raw))
}

// looseSentenceKeys 模型自己起的键名候选，按顺序试。
// 只列"正文"语义的键：reason/note 这类说明字段不在里面，不能被当成回复发出去。
var looseSentenceKeys = []string{"reply", "text", "content", "rewritten", "result"}

// sentencesFromObject 从对象里取正文句子：先按 looseSentenceKeys 顺序找，
// 都不在时，只有对象仅含一个字符串字段的情况下才收它（键名未知也认）。
func sentencesFromObject(body string) []string {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		return nil
	}
	for _, key := range looseSentenceKeys {
		if raw, ok := fields[key]; ok {
			if out := sentencesFromValue(raw); len(out) > 0 {
				return out
			}
		}
	}
	if len(fields) != 1 {
		return nil
	}
	for _, raw := range fields {
		return sentencesFromValue(raw)
	}
	return nil
}

// sentencesFromValue 一个 JSON 值里的句子：字符串按换行拆，字符串数组逐个取，其它类型忽略。
func sentencesFromValue(raw json.RawMessage) []string {
	var one string
	if err := json.Unmarshal(raw, &one); err == nil {
		return cleanSentences(strings.Split(one, "\n"))
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err == nil {
		return cleanSentences(many)
	}
	return nil
}

// cleanSentences 去空白、把句内换行压成空格、丢掉空句：
// 每句必须真的占一行，不能被内嵌换行打乱排版。
func cleanSentences(in []string) []string {
	out := make([]string, 0, len(in))
	for _, sentence := range in {
		sentence = strings.TrimSpace(strings.ReplaceAll(sentence, "\n", " "))
		if sentence != "" {
			out = append(out, sentence)
		}
	}
	return out
}
